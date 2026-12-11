package logfmt

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

const maxScanBuf = 1 << 20 // 1 MB

// Fmt reads Claude stream-json or session JSONL from r and writes
// human-readable formatted output to w. It processes every line until
// EOF to avoid sending SIGPIPE to the upstream process.
//
// Session JSONL differs from stream-json in tool result entries: session
// format stores tool results as message.content[] with tool_result blocks
// (containing tool_use_id + content) instead of top-level tool_name/tool_result.
func Fmt(r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, maxScanBuf), maxScanBuf)

	var lastToolID string
	toolNames := make(map[string]string) // tool_use_id → tool_name

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var ev streamEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}

		switch ev.Type {
		case "system":
			if ev.Subtype == "init" && ev.Model != "" {
				fmt.Fprintf(w, "[%s]\n", ev.Model)
			}
		case "assistant":
			for _, block := range ev.Message.Content {
				switch block.Type {
				case "text":
					fmt.Fprintf(w, "%s\n", block.Text)
				case "tool_use":
					if block.ID != "" {
						toolNames[block.ID] = block.Name
					}
					if block.ID != lastToolID {
						lastToolID = block.ID
						arg := formatToolArg(block.Name, block.Input)
						fmt.Fprintf(w, "> %s%s\n", block.Name, arg)
					}
				}
			}
		case "user":
			if ev.ToolName != "" {
				// Stream-json format: tool_name and tool_result at top level.
				if summary := formatToolResultSummary(ev.ToolName, ev.ToolResult); summary != "" {
					fmt.Fprintf(w, "  ⎿  %s\n", summary)
				}
			} else {
				// Session JSONL format: tool results in message.content[].
				for _, block := range ev.Message.Content {
					if block.Type != "tool_result" {
						continue
					}
					toolName := toolNames[block.ToolUseID]
					resultText := extractToolResultText(block.Content)
					if summary := formatToolResultSummary(toolName, resultText); summary != "" {
						fmt.Fprintf(w, "  ⎿  %s\n", summary)
					}
				}
			}
		}
	}
	return scanner.Err()
}

// LastAssistantText reads Claude session JSONL from r and returns the joined
// text blocks of the last assistant message that carries text. Messages whose
// content is tool calls only are skipped. Returns "" when no assistant message
// has text.
func LastAssistantText(r io.Reader) (string, error) {
	return LastAssistantTextSince(r, time.Time{})
}

// LastAssistantTextSince skips dated replies from before the invocation.
func LastAssistantTextSince(r io.Reader, since time.Time) (string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, maxScanBuf), maxScanBuf)

	var last string
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var ev streamEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		if ev.Type != "assistant" || (ev.Timestamp != nil && ev.Timestamp.Before(since)) {
			continue
		}
		if text := joinTextBlocks(ev.Message.Content); text != "" {
			last = text
		}
	}
	return last, scanner.Err()
}

func joinTextBlocks(blocks []contentBlock) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

type streamEvent struct {
	Type       string     `json:"type"`
	Subtype    string     `json:"subtype"`
	Model      string     `json:"model"`
	Timestamp  *time.Time `json:"timestamp,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
	ToolResult string     `json:"tool_result,omitempty"`
	Message    struct {
		ID      string         `json:"id,omitempty"`
		Model   string         `json:"model,omitempty"`
		Usage   *usageBlock    `json:"usage,omitempty"`
		Content []contentBlock `json:"content"`
	} `json:"message"`
}

// usageBlock is a cumulative usage sample. A later split record can omit a
// category; absence must not replace an earlier reported value with zero.
type usageBlock struct {
	Input       *int `json:"input_tokens"`
	Output      *int `json:"output_tokens"`
	CacheCreate *int `json:"cache_creation_input_tokens"`
	CacheRead   *int `json:"cache_read_input_tokens"`
}

func (u *usageBlock) apply(prior *Usage) *Usage {
	if u == nil || *u == (usageBlock{}) {
		return prior
	}
	var usage Usage
	if prior != nil {
		usage = *prior
	}
	if u.Input != nil {
		usage.Input = *u.Input
	}
	if u.Output != nil {
		usage.Output = *u.Output
	}
	if u.CacheCreate != nil {
		usage.CacheCreate = *u.CacheCreate
	}
	if u.CacheRead != nil {
		usage.CacheRead = *u.CacheRead
	}
	return &usage
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     map[string]any  `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"` // session JSONL: tool_result blocks
	Content   json.RawMessage `json:"content,omitempty"`     // session JSONL: tool result content (string or array)
	IsError   bool            `json:"is_error,omitempty"`    // session JSONL: tool_result blocks
}

// extractToolResultText extracts the result text from a tool_result content
// field. The content can be a plain string or an array of content blocks
// like [{"type":"text","text":"..."}].
func extractToolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	// Try string first.
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	// Try array of content blocks.
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func formatToolArg(toolName string, input map[string]any) string {
	if input == nil {
		return ""
	}
	switch strings.ToLower(toolName) {
	case "read", "write", "edit":
		if path, ok := input["file_path"].(string); ok {
			return " " + path
		}
	case "bash":
		if cmd, ok := input["command"].(string); ok {
			if prefix, clipped := truncateUTF8(cmd, 80); clipped {
				cmd = prefix + "..."
			}
			return " " + cmd
		}
	case "glob":
		if pattern, ok := input["pattern"].(string); ok {
			return " " + pattern
		}
	case "grep":
		if pattern, ok := input["pattern"].(string); ok {
			return " " + pattern
		}
	case "ticket":
		if desc, ok := input["description"].(string); ok {
			return " " + desc
		}
	}
	return ""
}

// FmtPi reads pi session JSONL from r and writes human-readable formatted
// output to w. Pi's format uses tree-structured entries with roles (user,
// assistant, toolResult) rather than Claude's stream-json type field.
func FmtPi(r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, maxScanBuf), maxScanBuf)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var ev piEntry
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}

		switch ev.Type {
		case "model_change":
			if ev.ModelID != "" {
				fmt.Fprintf(w, "[%s]\n", ev.ModelID)
			}
		case "message":
			switch ev.Message.Role {
			case "assistant":
				for _, block := range ev.Message.Content {
					switch block.Type {
					case "text":
						if block.Text != "" {
							fmt.Fprintf(w, "%s\n", block.Text)
						}
					case "toolCall":
						arg := formatToolArg(block.Name, block.Arguments)
						fmt.Fprintf(w, "> %s%s\n", block.Name, arg)
					}
				}
			case "toolResult":
				resultText := piTextBlocks(ev.Message.Content)
				if summary := formatToolResultSummary(ev.Message.ToolName, resultText); summary != "" {
					fmt.Fprintf(w, "  ⎿  %s\n", summary)
				}
			}
		}
	}
	return scanner.Err()
}

// LastAssistantTextPi reads pi session JSONL from r and returns the joined
// text blocks of the last assistant message that carries text. Messages whose
// content is tool calls or thinking only are skipped. Returns "" when no
// assistant message has text.
func LastAssistantTextPi(r io.Reader) (string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, maxScanBuf), maxScanBuf)

	var last string
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var ev piEntry
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		if ev.Type != "message" || ev.Message.Role != "assistant" {
			continue
		}
		if text := piTextBlocks(ev.Message.Content); text != "" {
			last = text
		}
	}
	return last, scanner.Err()
}

// piEntry is one line of a pi session file. The measurement fields are held as
// raw JSON and parsed one at a time, because json.Unmarshal fails a record as a
// unit: a pi version that re-types a timestamp or a token count would otherwise
// void the whole entry, and with it the plaintext log FmtPi writes, the final
// message LastAssistantTextPi reads, and the transcript EventsPi builds. Parsed
// by hand, a value in an unexpected shape degrades its own dimension and leaves
// the rest of the record readable.
type piEntry struct {
	Type      string          `json:"type"`
	ModelID   string          `json:"modelId,omitempty"`
	Model     string          `json:"model,omitempty"` // Model attributed to a usage entry.
	Timestamp json.RawMessage `json:"timestamp,omitempty"`
	// Usage on a standalone usage entry, compaction, or branch summary.
	// A message reports its own under message.usage.
	Usage   json.RawMessage `json:"usage,omitempty"`
	Message struct {
		Role       string           `json:"role"`
		Model      string           `json:"model,omitempty"`
		ToolName   string           `json:"toolName,omitempty"`
		ToolCallID json.RawMessage  `json:"toolCallId,omitempty"`
		IsError    json.RawMessage  `json:"isError,omitempty"`
		Usage      json.RawMessage  `json:"usage,omitempty"`
		Content    []piContentBlock `json:"content"`
	} `json:"message"`
}

// piTime parses an entry's timestamp. An absent, null or non-string value gives
// nil, which the caller reports as the time dimension being partial.
func piTime(raw json.RawMessage) *time.Time {
	if len(raw) == 0 {
		return nil
	}
	var t *time.Time
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil
	}
	return t
}

// piBool parses a pi flag. It returns nil for an absent, null or non-boolean
// value, so a file written before pi carried the key is told apart from a flag
// that is really false.
func piBool(raw json.RawMessage) *bool {
	if len(raw) == 0 {
		return nil
	}
	var b *bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil
	}
	return b
}

// piUsage is pi's per-call token accounting. cacheWrite1h is a subset of
// cacheWrite and reasoning a subset of output, so neither is read: adding them
// would count the same tokens twice. The cost object is not read either,
// because Usage carries no monetary figure.
type piUsage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheWrite int `json:"cacheWrite"`
	CacheRead  int `json:"cacheRead"`
	// TotalTokens is pi's own sum of the four categories above, and is read as
	// a checksum on the four key names rather than as a figure of its own.
	TotalTokens int `json:"totalTokens"`
}

// piUsageOf parses an entry's usage object. It returns nil when the key is
// absent, when the value is in an unexpected shape, and when pi's own
// totalTokens disagrees with the four categories summed. That last case is what
// catches a renamed inner key: the four names are read one by one, so a rename
// would otherwise decode as a silent zero and still report a measured count.
func piUsageOf(raw json.RawMessage) *piUsage {
	if len(raw) == 0 {
		return nil
	}
	var u *piUsage
	if err := json.Unmarshal(raw, &u); err != nil || u == nil {
		return nil
	}
	if u.TotalTokens != 0 && u.TotalTokens != u.Input+u.Output+u.CacheWrite+u.CacheRead {
		return nil
	}
	return u
}

// total maps pi's four categories onto Usage. A nil receiver returns the zero
// value, so a caller that has already flagged the missing usage does not have
// to guard the call.
func (u *piUsage) total() Usage {
	if u == nil {
		return Usage{}
	}
	return Usage{
		Input:       u.Input,
		Output:      u.Output,
		CacheCreate: u.CacheWrite,
		CacheRead:   u.CacheRead,
	}
}

func piToolID(raw json.RawMessage) string {
	var id string
	if len(raw) != 0 && json.Unmarshal(raw, &id) == nil {
		return id
	}
	return ""
}

type piContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        json.RawMessage `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments map[string]any  `json:"arguments,omitempty"`
}

// piTextBlocks joins the text blocks of a pi message's content. Pi stores
// text as [{"type":"text","text":"..."}] arrays in both toolResult and
// assistant messages.
func piTextBlocks(blocks []piContentBlock) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func formatToolResultSummary(toolName, result string) string {
	if result == "" {
		return ""
	}

	lines := strings.Split(result, "\n")
	lineCount := len(lines)
	if lineCount > 0 && lines[lineCount-1] == "" {
		lineCount--
	}

	switch strings.ToLower(toolName) {
	case "read":
		return fmt.Sprintf("Read %d lines", lineCount)
	case "glob":
		fileCount := 0
		for _, line := range lines {
			if strings.TrimSpace(line) != "" {
				fileCount++
			}
		}
		if fileCount == 0 {
			return "No files found"
		}
		return fmt.Sprintf("Found %d files", fileCount)
	case "grep":
		matchCount := 0
		for _, line := range lines {
			if strings.TrimSpace(line) != "" {
				matchCount++
			}
		}
		if matchCount == 0 {
			return "No matches found"
		}
		return fmt.Sprintf("Found %d matches", matchCount)
	case "bash":
		firstLine := strings.TrimSpace(lines[0])
		if len(firstLine) > 60 {
			prefix, _ := truncateUTF8(firstLine, 57)
			firstLine = prefix + "..."
		}
		if lineCount == 1 {
			return firstLine
		}
		return fmt.Sprintf("%s (+%d more lines)", firstLine, lineCount-1)
	case "write":
		return "File written"
	case "edit":
		return "File updated"
	default:
		if lineCount <= 1 {
			return strings.TrimSpace(result)
		}
		return fmt.Sprintf("%d lines", lineCount)
	}
}
