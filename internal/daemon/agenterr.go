package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// Skip records that cannot be Claude assistant turns before decoding their JSON.
var claudeAssistantMarker = []byte(`"assistant"`)

type agentErrorDisposition uint8

const (
	agentErrorNone agentErrorDisposition = iota
	agentErrorPause
	agentErrorStageFailure
)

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
func scanClaudeSessionError(path string, startedAt time.Time) (string, agentErrorDisposition) {
	f, err := os.Open(path)
	if err != nil {
		return "", agentErrorNone
	}
	defer f.Close()

	// Read line by line without a size cap: a single oversized line (e.g. a
	// large tool result) must not abort the scan and hide a later error entry.
	reader := bufio.NewReader(f)
	var reason string
	var disposition agentErrorDisposition
	for {
		line, readErr := reader.ReadBytes('\n')
		if bytes.Contains(line, claudeAssistantMarker) {
			var ev sessionErrEntry
			if json.Unmarshal(line, &ev) == nil && ev.Type == "assistant" {
				var timestamp time.Time
				undated := len(ev.Timestamp) == 0
				dated := !undated && json.Unmarshal(ev.Timestamp, &timestamp) == nil && !timestamp.IsZero()
				if (dated && !timestamp.Before(startedAt)) || (!dated && (undated || ev.IsAPIErrorMessage)) {
					reason, disposition = "", agentErrorNone
					if ev.IsAPIErrorMessage {
						reason = errMessageText(ev.Message)
						if reason == "" {
							reason = "agent reported an API error"
						}
						disposition = agentErrorPause
						if dated && ev.droppedStream() {
							disposition = agentErrorStageFailure
						}
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	return reason, disposition
}

type sessionErrEntry struct {
	Type              string          `json:"type"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	Message           json.RawMessage `json:"message"`
	Timestamp         json.RawMessage `json:"timestamp"`
	APIError          json.RawMessage `json:"apiError"`
	APIErrorParams    json.RawMessage `json:"apiErrorParams"`
	StreamCutCause    json.RawMessage `json:"streamCutCause"`
}

func (ev sessionErrEntry) droppedStream() bool {
	var apiError, cutCause string
	if json.Unmarshal(ev.APIError, &apiError) != nil || apiError != "connection_failed" {
		return false
	}
	if json.Unmarshal(ev.StreamCutCause, &cutCause) == nil && cutCause == "stale_connection" {
		return true
	}
	var params struct {
		Connection string `json:"connection"`
	}
	return json.Unmarshal(ev.APIErrorParams, &params) == nil && params.Connection == "network"
}

// The final assistant message since startedAt decides, matching Pi's text mode.
func scanPiSessionError(path string, startedAt time.Time) (string, agentErrorDisposition) {
	f, err := os.Open(path)
	if err != nil {
		return "", agentErrorNone
	}
	defer f.Close()

	reader := bufio.NewReader(f)
	var reason string
	var disposition agentErrorDisposition
	for {
		line, readErr := reader.ReadBytes('\n')
		var ev struct {
			Timestamp json.RawMessage `json:"timestamp"`
			Message   struct {
				Role         string          `json:"role"`
				StopReason   json.RawMessage `json:"stopReason"`
				ErrorMessage json.RawMessage `json:"errorMessage"`
				Content      json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &ev) == nil && ev.Message.Role == "assistant" {
			var at time.Time
			valid := json.Unmarshal(ev.Timestamp, &at) == nil && !at.IsZero()
			var stop, message string
			switch {
			case valid && at.Before(startedAt):
			case !valid || (ev.Message.StopReason != nil && json.Unmarshal(ev.Message.StopReason, &stop) != nil) ||
				(ev.Message.ErrorMessage != nil && json.Unmarshal(ev.Message.ErrorMessage, &message) != nil):
				if disposition == agentErrorStageFailure {
					reason, disposition = "", agentErrorNone
				}
			case stop == "error" || stop == "aborted":
				disposition = agentErrorPause
				reason = message
				if reason == "" {
					reason = fmt.Sprintf("the turn stopped: %s", stop)
				}
			case stop == "length" && emptyPiContent(ev.Message.Content):
				reason, disposition = "Pi reached the output limit without text or a tool call", agentErrorStageFailure
			default:
				reason, disposition = "", agentErrorNone
			}
		}
		if readErr != nil {
			break
		}
	}
	return reason, disposition
}

func emptyPiContent(raw json.RawMessage) bool {
	var blocks []struct {
		Type     string  `json:"type"`
		Text     *string `json:"text"`
		Thinking *string `json:"thinking"`
	}
	if json.Unmarshal(raw, &blocks) != nil || blocks == nil {
		return false
	}
	for _, block := range blocks {
		switch block.Type {
		case "thinking":
			if block.Thinking == nil {
				return false
			}
		case "text":
			if block.Text == nil || strings.TrimSpace(*block.Text) != "" {
				return false
			}
		default:
			return false
		}
	}
	return true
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
