package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
)

const (
	maxAutomationLogBytes = 16 << 20 // lifecycle and terminal capture
	// Sidecars also store inputs and JSON escapes. Use the same byte budget
	// to publish and read them so a new sidecar is never too large to serve.
	maxAutomationTapeBytes = 32 << 20
)

var errAutomationArtifactTooLarge = errors.New("run artifact too large")

func (d *Daemon) lockAutomationLogs() error {
	if d.automationLogLock != nil {
		return nil
	}
	if d.config().LogsDir == "" {
		return fmt.Errorf("%w: logs_dir is required", automation.ErrUnavailable)
	}
	root := filepath.Join(config.ExpandTilde(d.config().LogsDir), "automations")
	if err := automationPrivateDir(root); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(root, ".owner.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return fmt.Errorf("%w: automation log namespace is already owned", automation.ErrUnavailable)
	}
	d.automationLogLock = lock
	return nil
}

func openAutomationArtifact(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if !info.Mode().IsRegular() {
		return nil, errors.Join(errors.New("run artifact is not a regular file"), f.Close())
	}
	return f, nil
}

func (d *Daemon) automationEvent(run automation.Run, kind, text string) error {
	path := filepath.Join(automationRunDir(d.config(), run), "lifecycle.jsonl")
	f, err := openAutomationArtifact(path)
	if err != nil {
		return err
	}
	return writeAutomationEvent(f, automation.LogLine{At: time.Now(), Source: "kontora", Kind: kind, Text: text})
}

func writeAutomationEvent(f interface {
	io.WriteCloser
	Sync() error
}, line automation.LogLine) (err error) {
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := json.NewEncoder(f).Encode(line); err != nil {
		return err
	}
	return f.Sync()
}

func (d *Daemon) materializeAutomationAgentLogs(params RunnerParams, eventsPath string, startedAt time.Time) {
	if params.SessionID == "" && params.SessionDir == "" {
		return
	}
	path, isPi := sessionFile(params, startedAt)
	if path == "" {
		d.log.Warn("session JSONL not found", "session_id", params.SessionID, "session_dir", params.SessionDir)
		return
	}
	// Keep the full plaintext for failure-pattern matching and host inspection.
	if err := materializeSessionLog(path, isPi, params.LogFile); err != nil {
		d.log.Warn("session log materialization failed", "session_file", path, "err", err)
		return
	}
	d.log.Info("session log materialized", "session_file", path, "log_file", params.LogFile)
	if err := writeAutomationTape(path, isPi, eventsPath); err != nil {
		d.log.Warn("session events materialization failed", "session_file", path, "events_file", eventsPath, "err", err)
		return
	}
	d.log.Info("session events materialized", "session_file", path, "events_file", eventsPath)
}

func writeAutomationTape(path string, isPi bool, eventsPath string) error {
	tape, err := sessionTape(path, isPi)
	if err != nil {
		return err
	}
	data, err := marshalAutomationTape(tape, maxAutomationTapeBytes)
	if err != nil {
		return err
	}
	return durableConfigWrite(eventsPath, data, 0o600)
}

// marshalAutomationTape keeps the longest event prefix that fits after JSON
// escaping, without encoding the whole tape at once. Keep the metadata first
// and unchanged (including usage for dropped rows) for the cost reader.
func marshalAutomationTape(tape logfmt.Tape, limit int) ([]byte, error) {
	meta := struct {
		logfmt.Tape
		Events []logfmt.Event `json:"events,omitempty"`
	}{Tape: tape}
	meta.Truncated = false
	data, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	data = append(data[:len(data)-1], `,"events":[`...)
	const end, clipped = `]}`, `],"truncated":true}`
	if len(data)+len(end) > limit {
		return nil, fmt.Errorf("tape metadata exceeds %d bytes", limit)
	}
	lastClippable := -1
	if len(data)+len(clipped) <= limit {
		lastClippable = len(data)
	}
	for i, event := range tape.Events {
		encoded, err := json.Marshal(event)
		if err != nil {
			return nil, err
		}
		separator := 0
		if i > 0 {
			separator = 1
		}
		if len(data)+separator+len(encoded)+len(end) > limit {
			tape.Truncated = true
			break
		}
		if separator != 0 {
			data = append(data, ',')
		}
		data = append(data, encoded...)
		if len(data)+len(clipped) <= limit {
			lastClippable = len(data)
		}
	}
	if tape.Truncated {
		if lastClippable < 0 {
			return nil, fmt.Errorf("truncated tape metadata exceeds %d bytes", limit)
		}
		return append(data[:lastClippable], clipped...), nil
	}
	return append(data, end...), nil
}

func (d *Daemon) AutomationLog(id string, n uint64) ([]automation.LogLine, string, error) {
	d.automationMu.Lock()
	if err := d.automationAvailableLocked(); err != nil {
		d.automationMu.Unlock()
		return nil, "", err
	}
	run, err := d.automationStore.GetRun(id, n)
	d.automationMu.Unlock()
	if err != nil {
		return nil, "", err
	}
	dir := automationRunDir(d.config(), run)
	lines := []automation.LogLine{}
	b, err := readAutomationArtifact(filepath.Join(dir, "lifecycle.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	for {
		var line automation.LogLine
		err := dec.Decode(&line)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("reading run lifecycle: %w", err)
		}
		lines = append(lines, line)
	}
	tape, warning, err := readAutomationDisplayTape(filepath.Join(dir, "events.json"))
	if err != nil {
		return nil, "", err
	}
	for _, event := range tape.Events {
		at := time.Time{}
		if event.Time != nil {
			at = *event.Time
		}
		switch event.Kind {
		case "text":
			lines = append(lines, automation.LogLine{At: at, Source: "agent", Kind: "text", Text: event.Text})
		case "tool":
			lines = append(lines, automation.LogLine{At: at, Source: "agent", Kind: "tool_call", Text: event.Tool + " " + event.Arg})
			if event.Result != "" {
				kind := "tool_result"
				if event.IsError {
					kind = "error"
				}
				lines = append(lines, automation.LogLine{At: at, Source: "agent", Kind: kind, Text: event.Result})
			}
		}
	}
	if len(tape.Events) == 0 {
		b, err = readAutomationArtifact(filepath.Join(dir, "capture.log"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, "", err
		}
		scanner := bufio.NewScanner(bytes.NewReader(b))
		scanner.Buffer(make([]byte, 4096), 4<<20)
		for scanner.Scan() {
			lines = append(lines, automation.LogLine{Source: "agent", Kind: "text", Text: scanner.Text()})
		}
		if err := scanner.Err(); err != nil {
			return nil, "", err
		}
	}
	if len(lines) == 0 && run.Outcome == "skipped" {
		lines = append(lines, automation.LogLine{At: run.AcceptedAt, Source: "kontora", Kind: "lifecycle", Text: run.Result})
	}
	sort.SliceStable(lines, func(i, j int) bool {
		if lines[i].At.IsZero() || lines[j].At.IsZero() {
			return !lines[i].At.IsZero() && lines[j].At.IsZero()
		}
		return lines[i].At.Before(lines[j].At)
	})
	if warning != "" {
		lines = append(lines, automation.LogLine{Source: "kontora", Kind: "warning", Text: warning})
	}
	var raw strings.Builder
	for _, line := range lines {
		stamp := ""
		if !line.At.IsZero() {
			stamp = line.At.Format(time.RFC3339) + " "
		}
		fmt.Fprintf(&raw, "%s%-7s %s\n", stamp, line.Source, line.Text)
	}
	return lines, raw.String(), nil
}

func readAutomationDisplayTape(path string) (automationDisplayTape, string, error) {
	var tape automationDisplayTape
	b, err := readAutomationArtifactLimit(path, maxAutomationTapeBytes)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return tape, "", nil
	case errors.Is(err, errAutomationArtifactTooLarge):
		// An older writer could publish a sidecar of any size. Use the
		// terminal capture instead of making both log views fail.
		return tape, "Activity sidecar exceeds the display limit; showing terminal capture if available. Inspect the sidecar on the daemon host.", nil
	case err != nil:
		return tape, "", err
	}
	if err := json.Unmarshal(b, &tape); err != nil {
		return tape, "", err
	}
	if tape.Truncated {
		return tape, "Activity log is incomplete; inspect the original session on the daemon host.", nil
	}
	return tape, "", nil
}

// The automation viewer doesn't consume tool inputs or tape metadata. Don't
// allocate decoded copies of those fields when loading a large sidecar.
type automationDisplayTape struct {
	Truncated bool                    `json:"truncated"`
	Events    automationDisplayEvents `json:"events"`
}

type automationDisplayEvent struct {
	Time    *time.Time `json:"time"`
	Kind    string     `json:"kind"`
	Text    string     `json:"text"`
	Tool    string     `json:"tool"`
	Arg     string     `json:"arg"`
	Result  string     `json:"result"`
	IsError bool       `json:"is_error"`
}

type automationDisplayEvents []automationDisplayEvent

func (events *automationDisplayEvents) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	start, err := dec.Token()
	if err != nil {
		return err
	}
	*events = nil
	if start == nil { // older sidecars can use null for an empty tape
		return nil
	}
	if start != json.Delim('[') {
		return errors.New("tape events must be an array")
	}
	for dec.More() {
		// Tiny records could allocate a large event slice despite the byte limit.
		if len(*events) >= logfmt.MaxTapeEvents {
			return fmt.Errorf("tape exceeds %d events", logfmt.MaxTapeEvents)
		}
		var event automationDisplayEvent
		if err := dec.Decode(&event); err != nil {
			return err
		}
		*events = append(*events, event)
	}
	_, err = dec.Token() // closing bracket
	return err
}

func readAutomationArtifact(path string) ([]byte, error) {
	return readAutomationArtifactLimit(path, maxAutomationLogBytes)
}

func readAutomationArtifactLimit(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("run artifact is not a regular file")
	}
	tooLarge := func() error {
		return fmt.Errorf("%w: exceeds %d MiB; inspect the file on the daemon host", errAutomationArtifactTooLarge, limit>>20)
	}
	if info.Size() > limit {
		return nil, tooLarge()
	}
	// A live artifact can grow after stat; enforce the limit on the read too.
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, tooLarge()
	}
	return data, err
}
