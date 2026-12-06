package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"time"
)

// Skip records that cannot be Claude assistant turns before decoding their JSON.
var claudeAssistantMarker = []byte(`"assistant"`)

// scanClaudeSessionError scans a Claude session JSONL file for a synthetic
// API-error message. Claude Code writes these entries (isApiErrorMessage=true,
// model="<synthetic>") when it gives up on a turn: usage/quota limits, API
// errors (429/500/529), auth failures ("Not logged in", "Invalid API key"),
// "Prompt is too long", and connection drops. In interactive mode this still
// fires the Stop hook, so kontora sees a clean exit and would otherwise treat
// the failed run as success.
//
// The last assistant message of this invocation decides, not a stale error
// that a continuation has since recovered from.
func scanClaudeSessionError(path string, startedAt time.Time) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()

	// Read line by line without a size cap: a single oversized line (e.g. a
	// large tool result) must not abort the scan and hide a later error entry.
	reader := bufio.NewReader(f)
	var reason string
	var found bool
	for {
		line, readErr := reader.ReadBytes('\n')
		if bytes.Contains(line, claudeAssistantMarker) {
			var ev sessionErrEntry
			if json.Unmarshal(line, &ev) == nil && ev.Type == "assistant" &&
				(ev.Timestamp.IsZero() || !ev.Timestamp.Before(startedAt)) {
				found, reason = ev.IsAPIErrorMessage, ""
				if found {
					reason = errMessageText(ev.Message)
					if reason == "" {
						reason = "agent reported an API error"
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	return reason, found
}

type sessionErrEntry struct {
	Type              string          `json:"type"`
	Timestamp         time.Time       `json:"timestamp"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	Message           json.RawMessage `json:"message"`
}

// The final assistant message since startedAt decides, matching Pi's text mode.
func scanPiSessionError(path string, startedAt time.Time) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()

	reader := bufio.NewReader(f)
	var reason string
	var found bool
	for {
		line, readErr := reader.ReadBytes('\n')
		var ev struct {
			Timestamp time.Time `json:"timestamp"`
			Message   struct {
				Role         string `json:"role"`
				StopReason   string `json:"stopReason"`
				ErrorMessage string `json:"errorMessage"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &ev) == nil &&
			ev.Message.Role == "assistant" &&
			(startedAt.IsZero() || !ev.Timestamp.Before(startedAt)) {
			switch ev.Message.StopReason {
			case "error", "aborted":
				found = true
				reason = ev.Message.ErrorMessage
				if reason == "" {
					reason = fmt.Sprintf("the turn stopped: %s", ev.Message.StopReason)
				}
			default:
				found = false
				reason = ""
			}
		}
		if readErr != nil {
			break
		}
	}
	return reason, found
}

// errMessageText pulls the first text block out of a session message, tolerating
// both the array-of-blocks content shape and a bare string.
func errMessageText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &m) != nil || len(m.Content) == 0 {
		return ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(m.Content, &blocks) == nil {
		for _, b := range blocks {
			if b.Text != "" {
				return b.Text
			}
		}
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s
	}
	return ""
}

// matchFailurePatterns reports the first configured pattern that matches the
// agent output. Patterns are validated at config load, so a compile error here
// is treated as a non-match rather than a hard failure.
func matchFailurePatterns(content string, patterns []string) (string, bool) {
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			continue
		}
		if re.MatchString(content) {
			return fmt.Sprintf("output matched failure pattern %q", p), true
		}
	}
	return "", false
}
