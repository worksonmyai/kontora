package logfmt

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"
)

// TapeVersion is the schema version of a Tape. Bump it when a field changes
// meaning; readers of an older sidecar can then refuse it.
const TapeVersion = 1

// ClaudeUsageRevision separates corrected totals from older Claude tapes
// without changing the sidecar schema or expiring Pi's measured usage.
const ClaudeUsageRevision = 1

const (
	// MaxResultBytes bounds one stored tool result.
	MaxResultBytes = 16 << 10
	MaxInputBytes  = 4 << 10
	// MaxTapeEvents bounds a whole tape.
	MaxTapeEvents = 5000
)

// Partial dimension names. A tape lists the dimensions it could not fill, and
// the UI hides the corresponding affordance rather than showing a zero or a
// wrong colour.
const (
	PartialTime    = "time"
	PartialUsage   = "usage"
	PartialIsError = "is_error"
)

// UsageComplete reports whether a tape's partial list leaves its token counts
// trustworthy. A tape that could not fill usage still writes a total, but one
// missing whatever the unreadable records spent, so a reader must not present
// it as what the run cost.
func UsageComplete(partial []string) bool {
	return !slices.Contains(partial, PartialUsage)
}

// Usage is the token count of a run, summed over the four categories a Claude
// session record reports. There is no monetary figure: the session record
// carries no pricing.
type Usage struct {
	Input       int `json:"input"`
	Output      int `json:"output"`
	CacheCreate int `json:"cache_create"`
	CacheRead   int `json:"cache_read"`
}

func (u *Usage) add(o Usage) {
	u.Input += o.Input
	u.Output += o.Output
	u.CacheCreate += o.CacheCreate
	u.CacheRead += o.CacheRead
}

// Result states describe recorded outcomes; the empty string means no explicit
// state, unlike ResultUnknown, which means a result was recorded.
const (
	ResultOK      = "ok"
	ResultError   = "error"
	ResultUnknown = "unknown"
)

// Event is one row of a transcript. Kind is "model", "text", or "tool".
type Event struct {
	Time  *time.Time `json:"time,omitempty"`
	Kind  string     `json:"kind"`
	Model string     `json:"model,omitempty"`
	Text  string     `json:"text,omitempty"`
	// Subagent text is visible in the tape but is not a reply to the chat.
	Subagent bool `json:"-"`
	// ID is the agent's tool-use ID. Pi can reuse it across replies.
	ID   string `json:"id,omitempty"`
	Tool string `json:"tool,omitempty"`
	// Arg and Summary use the legacy formatters. Pi tape summaries use the originating call's tool name.
	Arg            string `json:"arg,omitempty"`
	Summary        string `json:"summary,omitempty"`
	Input          string `json:"input,omitempty"`
	InputTruncated bool   `json:"input_truncated,omitempty"`
	Result         string `json:"result,omitempty"`
	ResultState    string `json:"result_state,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
	IsError        bool   `json:"is_error,omitempty"`
	Usage          *Usage `json:"usage,omitempty"`
}

// Tape is the structured form of one agent run.
type Tape struct {
	Version       int              `json:"version"`
	Agent         string           `json:"agent"`
	Model         string           `json:"model,omitempty"`
	Totals        Usage            `json:"totals"`
	ModelUsage    map[string]Usage `json:"model_usage,omitempty"` // empty key: model not recorded
	UsageRevision int              `json:"usage_revision,omitempty"`
	// Partial names the dimensions this run's session file left unfilled. An
	// empty list means every dimension is trustworthy.
	Partial   []string `json:"partial,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	Events    []Event  `json:"events"`

	// A later split message record can correct an earlier row's usage. Also,
	// appending to the main transcript shifts the appended subagent section.
	unstableRow *int
}

func (t *Tape) markUnstable(i int) {
	if t.unstableRow == nil || i < *t.unstableRow {
		t.unstableRow = new(i)
	}
}

// PrependEvents adds a completed session before the current tape.
func (t *Tape) PrependEvents(events []Event) {
	if len(events) == 0 {
		return
	}
	t.Events = slices.Concat(events, t.Events)
	if t.unstableRow != nil {
		t.unstableRow = new(*t.unstableRow + len(events))
	}
}

// StableCount is the number of leading events that can no longer change. A tool
// event's result is written onto the event when the tool returns, so everything
// from the earliest tool still awaiting its result onward may still be
// rewritten. A reader that has consumed the whole tape can freeze at this index
// and ask only for what follows.
//
// Indices never shift: append drops new events once the tape is full and keeps
// the ones already there.
func (t Tape) StableCount() int {
	for i, e := range t.Events {
		if (t.unstableRow != nil && i >= *t.unstableRow) ||
			(e.Kind == "tool" && e.ResultState == "" && e.Summary == "" && e.Result == "") {
			return i
		}
	}
	return len(t.Events)
}

// SliceAt drops the leading events a reader already holds and returns the index
// of the first one kept. A cursor past StableCount() is pulled back to it, so
// the caller never skips over a tool row whose result has still to be written
// onto it.
func (t *Tape) SliceAt(after int) int {
	off := max(0, min(after, t.StableCount()))
	t.Events = t.Events[off:]
	if t.unstableRow != nil {
		t.unstableRow = new(*t.unstableRow - off)
	}
	return off
}

// Events reads Claude stream-json or session JSONL from r and returns it as a
// Tape. It walks the same shapes as Fmt and reuses formatToolArg and
// formatToolResultSummary, so Arg and Summary match the plaintext byte for
// byte. Keep Fmt's plaintext transcript format stable for existing log readers.
func Events(r io.Reader) (Tape, error) {
	c := NewClaudeTape()
	err := c.Read(r, "")
	return c.Tape(), err
}

// ClaudeTape reads the main transcript and then each delegated transcript into
// a single bounded tape. Message IDs identify provider responses even when
// their records are split across separate lines.
type ClaudeTape struct {
	builder  tapeBuilder
	messages map[string]*claudeUsage
}

type claudeUsage struct {
	model string
	usage *Usage
	row   int
}

func NewClaudeTape() *ClaudeTape {
	return &ClaudeTape{
		builder:  tapeBuilder{tape: &Tape{Version: TapeVersion, Agent: "claude", UsageRevision: ClaudeUsageRevision, Events: []Event{}}},
		messages: make(map[string]*claudeUsage),
	}
}

// Tape snapshots the last reported count in each usage category for each message.
func (c *ClaudeTape) Tape() Tape {
	tape := *c.builder.tape
	tape.ModelUsage = maps.Clone(tape.ModelUsage)
	missingUsage := false
	for _, m := range c.messages {
		if m.usage == nil {
			missingUsage = true
			continue
		}
		tape.addUsage(m.model, *m.usage)
	}
	if missingUsage {
		tape.Partial = append(slices.Clone(tape.Partial), PartialUsage)
	}
	return tape
}

func (c *ClaudeTape) Read(r io.Reader, subagent string) error {
	b := &c.builder
	tape := b.tape
	if subagent != "" {
		mainModel := tape.Model
		defer func() { tape.Model = mainModel }()
		tape.Model = ""
		// The previous response's parent/child boundary can be earlier than
		// this one after a parent append. Without that old boundary a cursor
		// at the new split could retain child rows where parent rows now belong.
		tape.markUnstable(0)
		b.append(Event{Kind: "text", Text: fmt.Sprintf("[Subagent %s]", subagent), Subagent: true})
	}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, maxScanBuf), maxScanBuf)

	var lastToolID string
	byToolID := make(map[string]int) // tool_use_id → index into tape.Events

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
				b.model(ev.Model, ev.Timestamp)
			}
		case "assistant":
			// Session JSONL carries no system/init entry, so the model is only
			// visible on the assistant message itself.
			b.model(ev.Message.Model, ev.Timestamp)
			model := tape.Model
			var pending *Usage
			var message *claudeUsage
			if id := ev.Message.ID; id != "" && ev.Message.Model != "<synthetic>" {
				message = c.messages[id]
				if message == nil {
					message = &claudeUsage{model: model, row: -1}
					c.messages[id] = message
				} else if ev.Message.Model != "" {
					message.model = model
				}
				message.usage = ev.Message.Usage.apply(message.usage)
			} else if ev.Message.Model != "<synthetic>" {
				pending = ev.Message.Usage.apply(nil)
				if pending != nil {
					tape.addUsage(model, *pending)
				}
			}
			first := len(tape.Events)
			for _, block := range ev.Message.Content {
				switch block.Type {
				case "text":
					b.append(Event{Kind: "text", Time: ev.Timestamp, Text: block.Text, Usage: takeUsage(&pending), Subagent: subagent != ""})
				case "tool_use":
					if block.ID == lastToolID {
						continue
					}
					lastToolID = block.ID
					idx := b.tool(block.ID, block.Name, block.Input, ev.Timestamp, takeUsage(&pending))
					if idx >= 0 && block.ID != "" {
						byToolID[block.ID] = idx
					}
				}
			}
			if message != nil {
				if message.row < 0 && len(tape.Events) > first {
					message.row = first
					tape.markUnstable(first)
				}
				if message.row >= 0 {
					tape.Events[message.row].Usage = message.usage
				}
			}
		case "user":
			if ev.ToolName != "" {
				// Stream-json: tool_name and tool_result at the top level, with
				// no id to match on, so the newest unanswered call is the one.
				b.result(b.lastUnanswered(), ev.ToolName, ev.ToolResult, false)
				continue
			}
			for _, block := range ev.Message.Content {
				if block.Type != "tool_result" {
					continue
				}
				idx, ok := byToolID[block.ToolUseID]
				if !ok {
					idx = -1
				}
				b.result(idx, toolNameAt(tape, idx), extractToolResultText(block.Content), block.IsError)
			}
		}
	}
	return scanner.Err()
}

func (t *Tape) addUsage(model string, u Usage) {
	t.Totals.add(u)
	if u == (Usage{}) {
		return
	}
	if t.ModelUsage == nil {
		t.ModelUsage = make(map[string]Usage)
	}
	prior := t.ModelUsage[model]
	prior.add(u)
	t.ModelUsage[model] = prior
}

// EventsPi reads Pi session JSONL from r and returns it as a Tape. It counts
// usage from assistant messages, compaction, branch summaries and standalone
// usage entries. Missing or unreadable timestamps, usage and tool error flags
// mark the corresponding dimension partial for the whole tape.
//
// Nested LLM work reported under a tool result's own usage (a subagent, or an
// extension tool that calls a model) is not read and not flagged, so a tape
// holding one under-reports its totals while still declaring them complete.
func EventsPi(r io.Reader) (Tape, error) {
	var tape Tape
	var state PiState
	err := state.Read(r, &tape)
	return tape, err
}

// PiState keeps the information that the tape alone cannot recover, including
// whether a pending call omitted its ID or supplied an unreadable one.
type PiState struct {
	sawLine, decoded   bool
	noUsage, noIsError bool
	pendingByID        map[string]int // IDs can be reused after a result settles a call
	pending            map[int]bool   // true if the call omitted its ID
	dropped            bool
}

// Clone lets a reader extend a copy of the tape without changing the original.
func (s PiState) Clone() PiState {
	s.pendingByID = maps.Clone(s.pendingByID)
	s.pending = maps.Clone(s.pending)
	return s
}

// PendingBytes counts map entries. The tape already accounts for the ID strings.
func (s PiState) PendingBytes() int {
	return len(s.pendingByID)*int(unsafe.Sizeof("")+unsafe.Sizeof(0)) + len(s.pending)*int(unsafe.Sizeof(0)+unsafe.Sizeof(false))
}

// Read starts a tape on the first call. Subsequent calls extend that same
// unsliced tape and must start on a new line. Discard the state on error.
func (s *PiState) Read(r io.Reader, tape *Tape) error {
	if s.pending == nil {
		*tape = Tape{Version: TapeVersion, Agent: "pi", Events: []Event{}}
		s.pendingByID = make(map[string]int)
		s.pending = make(map[int]bool)
	}
	b := tapeBuilder{tape: tape}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), maxScanBuf)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		s.sawLine = true

		var ev piEntry
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		s.decoded = true
		ts := piTime(ev.Timestamp)

		switch ev.Type {
		case "model_change":
			b.model(ev.ModelID, ts)
		case "usage", "compaction", "branch_summary":
			// These calls spend tokens without adding transcript rows.
			usage := piUsageOf(ev.Usage)
			s.noUsage = s.noUsage || usage == nil
			model := ev.ModelID
			if ev.Type == "usage" {
				model = ev.Model
			}
			tape.addUsage(model, usage.total())
		case "message":
			switch ev.Message.Role {
			case "assistant":
				b.model(ev.Message.Model, ts)
				// A record with no readable usage leaves pending nil rather than
				// a zero count, so the event carries no figure at all.
				var pending *Usage
				if u := piUsageOf(ev.Message.Usage); u == nil {
					s.noUsage = true
				} else {
					usage := u.total()
					tape.addUsage(tape.Model, usage)
					pending = &usage
				}

				for _, block := range ev.Message.Content {
					switch block.Type {
					case "text":
						if block.Text == "" {
							continue
						}
						b.append(Event{Kind: "text", Time: ts, Text: block.Text, Usage: takeUsage(&pending)})
					case "toolCall":
						s.call(&b, block, ts, &pending)
					}
				}
			case "toolResult":
				isError := piBool(ev.Message.IsError)
				s.noIsError = s.noIsError || isError == nil
				s.result(&b, ev.Message.ToolCallID, ev.Message.ToolName, ev.Message.Content, isError)
			}
		}
	}

	// The time dimension is just "no event in this tape lacks a time", so it is
	// read off the events rather than tracked as they are appended.
	noTime := slices.ContainsFunc(tape.Events, func(e Event) bool { return e.Time == nil })
	noUsage, noIsError := s.noUsage, s.noIsError
	if s.sawLine && !s.decoded {
		// A file whose every line failed to decode is not a run that spent
		// nothing: it is a file this decoder cannot read at all.
		noTime, noUsage, noIsError = true, true, true
	}
	var partial []string
	if noTime {
		partial = append(partial, PartialTime)
	}
	if noUsage {
		partial = append(partial, PartialUsage)
	}
	if noIsError {
		partial = append(partial, PartialIsError)
	}
	tape.Partial = partial
	return scanner.Err()
}

func (s *PiState) call(b *tapeBuilder, block piContentBlock, ts *time.Time, usage **Usage) {
	id := piToolID(block.ID)
	if _, duplicate := s.pendingByID[id]; duplicate {
		return
	}
	idx := b.tool(id, block.Name, block.Arguments, ts, takeUsage(usage))
	if idx < 0 {
		s.dropped = true
		return
	}
	s.pending[idx] = len(block.ID) == 0
	if id != "" {
		s.pendingByID[id] = idx
	}
}

func (s *PiState) result(b *tapeBuilder, id json.RawMessage, name string, content []piContentBlock, isError *bool) {
	events := b.tape.Events
	callID := piToolID(id)
	idx, matched := s.pendingByID[callID]
	if len(id) == 0 && !s.dropped && len(s.pending) == 1 {
		for call, legacy := range s.pending {
			idx = call
			matched = legacy && strings.EqualFold(events[call].Tool, name)
		}
	}
	if !matched {
		return
	}
	delete(s.pendingByID, callID)
	delete(s.pending, idx)
	failed := isError != nil && *isError
	b.result(idx, events[idx].Tool, piTextBlocks(content), failed)
	if events[idx].Truncated {
		// Both fields can point into the full decoded tool output.
		events[idx].Result = strings.Clone(events[idx].Result)
		events[idx].Summary = strings.Clone(events[idx].Summary)
	}
	switch {
	case isError == nil:
		events[idx].ResultState = ResultUnknown
	case failed:
		events[idx].ResultState = ResultError
	default:
		events[idx].ResultState = ResultOK
	}
}

// tapeBuilder appends events under the whole-tape cap.
type tapeBuilder struct{ tape *Tape }

func (b *tapeBuilder) tool(id, name string, args map[string]any, ts *time.Time, usage *Usage) int {
	var input string
	switch strings.ToLower(name) {
	case "read", "write", "edit":
		input, _ = args["path"].(string)
		if input == "" {
			input, _ = args["file_path"].(string)
		}
	case "bash":
		input, _ = args["command"].(string)
	}
	input, truncated := truncateUTF8(input, MaxInputBytes)
	if truncated {
		input = strings.Clone(input) // Don't retain the full decoded input through the prefix.
	}
	return b.append(Event{
		Kind: "tool", Time: ts, ID: id, Tool: name, Usage: usage,
		Arg: formatToolArg(name, args), Input: input, InputTruncated: truncated,
	})
}

// append adds e and returns its index, or -1 when the tape is already full.
func (b *tapeBuilder) append(e Event) int {
	if len(b.tape.Events) >= MaxTapeEvents {
		b.tape.Truncated = true
		return -1
	}
	b.tape.Events = append(b.tape.Events, e)
	return len(b.tape.Events) - 1
}

// model records the run's model and emits a banner whenever it changes,
// mirroring the "[model]" lines Fmt writes.
func (b *tapeBuilder) model(name string, ts *time.Time) {
	if name == "" || name == "<synthetic>" || name == b.tape.Model {
		return
	}
	b.tape.Model = name
	b.append(Event{Kind: "model", Time: ts, Model: name})
}

// lastUnanswered returns the index of the newest tool event still without a
// result, or -1 when there is none. Formats without a tool-use id on the
// result attach to it.
func (b *tapeBuilder) lastUnanswered() int {
	for i, e := range slices.Backward(b.tape.Events) {
		if e.Kind != "tool" {
			continue
		}
		if e.Summary == "" && e.Result == "" {
			return i
		}
		return -1
	}
	return -1
}

// result attaches a tool result to the event at idx. A result whose call was
// dropped by the tape cap, or whose id never appeared, is discarded: the
// plaintext log still carries it.
func (b *tapeBuilder) result(idx int, toolName, text string, isError bool) {
	if idx < 0 || idx >= len(b.tape.Events) {
		return
	}
	e := &b.tape.Events[idx]
	e.Summary = formatToolResultSummary(toolName, text)
	e.Result, e.Truncated = truncateUTF8(text, MaxResultBytes)
	e.IsError = isError
}

func toolNameAt(t *Tape, idx int) string {
	if idx < 0 || idx >= len(t.Events) {
		return ""
	}
	return t.Events[idx].Tool
}

// takeUsage hands the entry's usage to the first event it produces, so a
// reader can attribute tokens to a turn rather than only to the run total.
func takeUsage(pending **Usage) *Usage {
	u := *pending
	*pending = nil
	return u
}

// truncateUTF8 cuts s to at most limit bytes without splitting a rune.
func truncateUTF8(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}
