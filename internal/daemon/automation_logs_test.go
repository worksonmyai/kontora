package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/stats"
)

func TestAutomationArtifactRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lifecycle.jsonl")
	for _, text := range []string{"first\n", "second\n"} {
		f, err := openAutomationArtifact(path)
		require.NoError(t, err)
		_, err = f.WriteString(text)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err := readAutomationArtifact(path)
	require.NoError(t, err)
	assert.Equal(t, "first\nsecond\n", string(data))
}

func TestAutomationArtifactSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	require.NoError(t, os.WriteFile(target, []byte("unchanged"), 0o600))
	path := filepath.Join(dir, "artifact")
	require.NoError(t, os.Symlink(target, path))
	f, err := openAutomationArtifact(path)
	if f != nil {
		require.NoError(t, f.Close())
	}
	require.Error(t, err)
	_, err = readAutomationArtifact(path)
	require.Error(t, err)
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "unchanged", string(data))
	info, err := os.Lstat(path)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink)
}

func TestAutomationArtifactNonregular(t *testing.T) {
	for _, path := range []string{t.TempDir(), os.DevNull} {
		t.Run(filepath.Base(path), func(t *testing.T) {
			f, err := openAutomationArtifact(path)
			if f != nil {
				require.NoError(t, f.Close())
			}
			require.Error(t, err)
			_, err = readAutomationArtifact(path)
			require.ErrorContains(t, err, "not a regular file")
		})
	}
}

func TestReadAutomationArtifactSizeLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capture.log")
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(maxAutomationLogBytes+1))
	require.NoError(t, f.Close())
	_, err = readAutomationArtifact(path)
	require.ErrorIs(t, err, errAutomationArtifactTooLarge)
	require.ErrorContains(t, err, "exceeds 16 MiB")
	require.NoError(t, os.Truncate(path, maxAutomationLogBytes))
	data, err := readAutomationArtifact(path)
	require.NoError(t, err)
	assert.Len(t, data, maxAutomationLogBytes)
	_, err = readAutomationArtifact(path + ".missing")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestAutomationLogLargeSessionSidecar(t *testing.T) {
	_, d, def, cfg := frozenAutomationFixture(t, "repo")
	run := freezeTestAutomation(t, d, def, cfg, "large-log")
	path := filepath.Dir(run.ResultPath)
	sessionDir := filepath.Join(path, "pi-sessions")
	require.NoError(t, os.Mkdir(sessionDir, 0o700))
	session, err := os.Create(filepath.Join(sessionDir, "session.jsonl"))
	require.NoError(t, err)
	defer session.Close()
	const calls = 1000
	command := strings.Repeat("x", logfmt.MaxInputBytes)
	result := strings.Repeat("y", 14<<10)
	for i := range calls {
		_, err := fmt.Fprintf(session, `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"%d","name":"bash","arguments":{"command":"%s"}}]}}`+"\n", i, command)
		require.NoError(t, err)
		_, err = fmt.Fprintf(session, `{"type":"message","message":{"role":"toolResult","toolCallId":"%d","toolName":"bash","isError":false,"content":[{"type":"text","text":"result-%d %s"}]}}`+"\n", i, i, result)
		require.NoError(t, err)
	}
	require.NoError(t, session.Close())
	require.NoError(t, d.automationEvent(run, "lifecycle", "started"))
	eventsPath := filepath.Join(path, "events.json")
	d.materializeAutomationAgentLogs(RunnerParams{SessionDir: sessionDir, LogFile: filepath.Join(path, "agent.log")}, eventsPath, time.Time{})
	info, err := os.Stat(eventsPath)
	require.NoError(t, err)
	require.Greater(t, info.Size(), int64(maxAutomationLogBytes))
	require.LessOrEqual(t, info.Size(), int64(maxAutomationTapeBytes))

	lines, raw, err := d.AutomationLog(def.ID, run.N)
	require.NoError(t, err)
	require.Len(t, lines, 2*calls+1)
	assert.Equal(t, "started", lines[0].Text)
	assert.Equal(t, "result-999 "+result, lines[len(lines)-1].Text)
	assert.True(t, strings.HasSuffix(raw, "agent   result-999 "+result+"\n"))
}

func TestAutomationLogSidecarCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sidecar  string
		oversize bool
		want     []automation.LogLine
	}{
		{
			name:    "legacy v1 sidecar",
			sidecar: `{"version":1,"agent":"pi","events":[{"kind":"tool","tool":"bash","arg":" test","result":"failed","is_error":true}]}`,
			want:    []automation.LogLine{{Source: "agent", Kind: "tool_call", Text: "bash  test"}, {Source: "agent", Kind: "error", Text: "failed"}},
		},
		{
			name:    "truncated sidecar still displays its prefix",
			sidecar: `{"version":1,"events":[{"kind":"text","text":"retained"}],"truncated":true}`,
			want:    []automation.LogLine{{Source: "agent", Kind: "text", Text: "retained"}, {Source: "kontora", Kind: "warning", Text: "Activity log is incomplete; inspect the original session on the daemon host."}},
		},
		{
			name:     "oversized legacy sidecar falls back to terminal capture",
			oversize: true,
			want:     []automation.LogLine{{Source: "agent", Kind: "text", Text: "captured"}, {Source: "kontora", Kind: "warning", Text: "Activity sidecar exceeds the display limit; showing terminal capture if available. Inspect the sidecar on the daemon host."}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d, def, cfg := frozenAutomationFixture(t, "repo")
			run := freezeTestAutomation(t, d, def, cfg, "existing-log")
			dir := filepath.Dir(run.ResultPath)
			path := filepath.Join(dir, "events.json")
			require.NoError(t, os.WriteFile(path, []byte(tc.sidecar), 0o600))
			if tc.oversize {
				require.NoError(t, os.Truncate(path, maxAutomationTapeBytes+1))
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, "capture.log"), []byte("captured\n"), 0o600))
			lines, raw, err := d.AutomationLog(def.ID, run.N)
			require.NoError(t, err)
			assert.Equal(t, tc.want, lines)
			for _, line := range tc.want {
				assert.Contains(t, raw, line.Text+"\n")
			}
		})
	}
}

func TestMarshalAutomationTapeBudgetsEncodedBytes(t *testing.T) {
	tape := logfmt.Tape{Version: logfmt.TapeVersion, Agent: "pi", Model: "m", Totals: logfmt.Usage{Input: 42}, Events: []logfmt.Event{
		{Kind: "text", Text: "kept"}, {Kind: "tool", Input: strings.Repeat("<\x00", 64)}, {Kind: "text", Text: "tail"},
	}}
	full, err := json.Marshal(tape)
	require.NoError(t, err)
	got, err := marshalAutomationTape(tape, len(full))
	require.NoError(t, err)
	assert.JSONEq(t, string(full), string(got))

	// The second event fits on the basis of its decoded text, but not after
	// JSON escaping. Leave the whole prefix readable and keep usage complete.
	limit := len(full) - 5*len(tape.Events[1].Input)
	got, err = marshalAutomationTape(tape, limit)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(got), limit)
	want := tape
	want.Events = want.Events[:1]
	want.Truncated = true
	var decoded logfmt.Tape
	require.NoError(t, json.Unmarshal(got, &decoded))
	assert.Equal(t, want, decoded)
	path := filepath.Join(t.TempDir(), "events.json")
	require.NoError(t, os.WriteFile(path, got, 0o600))
	metadata, err := stats.ReadSidecarMetadata(path)
	require.NoError(t, err)
	assert.Equal(t, stats.SidecarMetadata{Model: "m", Usage: &stats.SidecarUsage{Input: 42}}, metadata)
}

func TestAutomationDisplayTapeLimitsEventCount(t *testing.T) {
	prefix := `{"events":[` + strings.Repeat(`{},`, logfmt.MaxTapeEvents-1) + `{}`
	var tape automationDisplayTape
	require.NoError(t, json.Unmarshal([]byte(prefix+` ]}`), &tape))
	require.Len(t, tape.Events, logfmt.MaxTapeEvents)
	require.ErrorContains(t, json.Unmarshal([]byte(prefix+`,{}]}`), &tape), "tape exceeds 5000 events")
	require.NoError(t, json.Unmarshal([]byte(`{"events":null}`), &tape))
	assert.Empty(t, tape.Events)
}

func TestAutomationArtifactFIFO(t *testing.T) {
	for _, mode := range []string{"read", "write", "write_with_reader"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "artifact")
			require.NoError(t, syscall.Mkfifo(path, 0o600))
			if mode == "write_with_reader" {
				peer, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
				require.NoError(t, err)
				defer peer.Close()
			}
			// A subprocess bounds the test even if opening the FIFO blocks before stat.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAutomationArtifactFIFOHelper$", "-test.timeout=3s")
			cmd.Env = append(os.Environ(), "KONTORA_TEST_ARTIFACT_FIFO="+path, "KONTORA_TEST_ARTIFACT_MODE="+mode)
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "FIFO %s: %s", mode, output)
		})
	}
}

func TestAutomationArtifactFIFOHelper(t *testing.T) {
	path := os.Getenv("KONTORA_TEST_ARTIFACT_FIFO")
	if path == "" {
		t.Skip("subprocess only")
	}
	if os.Getenv("KONTORA_TEST_ARTIFACT_MODE") == "read" {
		_, err := readAutomationArtifact(path)
		require.ErrorContains(t, err, "not a regular file")
		return
	}
	f, err := openAutomationArtifact(path)
	if f != nil {
		require.NoError(t, f.Close())
	}
	require.Error(t, err)
	if os.Getenv("KONTORA_TEST_ARTIFACT_MODE") == "write_with_reader" {
		require.ErrorContains(t, err, "not a regular file")
	}
}

type automationEventTestFile struct {
	bytes.Buffer
	writeErr, syncErr, closeErr error
	calls                       []string
}

func (f *automationEventTestFile) Write(p []byte) (int, error) {
	f.calls = append(f.calls, "write")
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.Buffer.Write(p)
}

func (f *automationEventTestFile) Sync() error {
	f.calls = append(f.calls, "sync")
	return f.syncErr
}

func (f *automationEventTestFile) Close() error {
	f.calls = append(f.calls, "close")
	return f.closeErr
}

func TestWriteAutomationEvent(t *testing.T) {
	writeErr := errors.New("write failed")
	syncErr := errors.New("sync failed")
	closeErr := errors.New("close failed")
	for _, tc := range []struct {
		name                        string
		writeErr, syncErr, closeErr error
	}{
		{name: "success"},
		{name: "write", writeErr: writeErr},
		{name: "sync", syncErr: syncErr},
		{name: "close", closeErr: closeErr},
		{name: "write and close", writeErr: writeErr, closeErr: closeErr},
		{name: "sync and close", syncErr: syncErr, closeErr: closeErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &automationEventTestFile{writeErr: tc.writeErr, syncErr: tc.syncErr, closeErr: tc.closeErr}
			line := automation.LogLine{At: time.Now().UTC(), Source: "kontora", Kind: "lifecycle", Text: "started"}
			err := writeAutomationEvent(f, line)
			for _, want := range []error{tc.writeErr, tc.syncErr, tc.closeErr} {
				if want != nil {
					assert.ErrorIs(t, err, want)
				}
			}
			if tc.writeErr == nil && tc.syncErr == nil && tc.closeErr == nil {
				require.NoError(t, err)
			}
			if tc.writeErr != nil {
				assert.Equal(t, []string{"write", "close"}, f.calls)
			} else {
				assert.Equal(t, []string{"write", "sync", "close"}, f.calls)
				var got automation.LogLine
				require.NoError(t, json.Unmarshal(f.Bytes(), &got))
				assert.Equal(t, line, got)
				assert.True(t, bytes.HasSuffix(f.Bytes(), []byte("\n")))
			}
		})
	}
}
