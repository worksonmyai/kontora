package logfmt

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
	"time"
)

// ScanAssistantText visits contiguous runs of assistant text in Claude or Pi
// JSONL. Newlines join adjacent text blocks, but each record and each non-text
// block is a boundary. A visitor returning false stops the scan.
// Dated records before since are skipped; undated records remain readable.
// Claude API error records are handled structurally, not as pattern text.
func ScanAssistantText(r io.Reader, isPi bool, since time.Time, visit func(string) bool) error {
	// Use a record reader rather than the display scanner: a large tool result
	// must not prevent later records from reaching the visitor.
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadBytes('\n')
		if content := assistantContent(line, isPi, since); len(content) > 0 && !visitTextRuns(content, visit) {
			return nil
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func assistantContent(line []byte, isPi bool, since time.Time) json.RawMessage {
	// Read only the envelope first. Decoding the content of a user or tool
	// result would make a second copy of text the matcher will never use.
	var entry struct {
		Type              string          `json:"type"`
		Timestamp         json.RawMessage `json:"timestamp"`
		IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
		Message           struct {
			Role      string          `json:"role"`
			Timestamp json.RawMessage `json:"timestamp"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &entry) != nil {
		return nil
	}
	if isPi {
		// The message envelope is shared by Pi's v1, v2 and v3 sessions.
		if entry.Type != "message" || entry.Message.Role != "assistant" {
			return nil
		}
	} else if entry.Type != "assistant" || entry.IsAPIErrorMessage || (entry.Message.Role != "" && entry.Message.Role != "assistant") {
		return nil
	}
	if !since.IsZero() {
		stamp := assistantTimestamp(entry.Timestamp)
		if stamp.IsZero() && isPi {
			stamp = assistantTimestamp(entry.Message.Timestamp)
		}
		if !stamp.IsZero() && stamp.Before(since) {
			return nil
		}
	}
	var text struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &text) != nil {
		return nil
	}
	return text.Message.Content
}

func assistantTimestamp(raw json.RawMessage) time.Time {
	if stamp := piTime(raw); stamp != nil {
		return *stamp
	}
	// Pi's nested message timestamp is milliseconds since the epoch.
	var millis *int64
	if len(raw) != 0 && json.Unmarshal(raw, &millis) == nil && millis != nil {
		return time.UnixMilli(*millis)
	}
	return time.Time{}
}

func visitTextRuns(content json.RawMessage, visit func(string) bool) bool {
	if content[0] == '"' {
		var text string
		return json.Unmarshal(content, &text) != nil || text == "" || visit(text)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return true
	}
	var parts []string
	for _, block := range blocks {
		if block.Type == "text" {
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
			continue
		}
		if len(parts) != 0 && !visit(strings.Join(parts, "\n")) {
			return false
		}
		parts = parts[:0]
	}
	return len(parts) == 0 || visit(strings.Join(parts, "\n"))
}
