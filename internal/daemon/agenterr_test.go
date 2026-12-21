package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/metrics"
	"github.com/worksonmyai/kontora/internal/process"
)

const claudeDroppedStreamReason = "API Error: Connection lost mid-response. The response above may be incomplete."

// The synthetic assistant entry from issue #239.
func claudeDroppedStream(at time.Time) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"model":"<synthetic>","content":[{"type":"text","text":%q}]},"apiError":"connection_failed","error":"server_error","truncatedAfterOutput":true,"isApiErrorMessage":true,"streamCutCause":"stale_connection","apiErrorParams":{"connection":"network"},"failedResponseHadNoToolCall":true}`+"\n", at.UTC().Format(time.RFC3339Nano), claudeDroppedStreamReason)
}

func writeDaemonClaudeSession(t *testing.T, p RunnerParams, transcript string) {
	t.Helper()
	path := filepath.Join(p.Env["CLAUDE_CONFIG_DIR"], "projects", "repo", p.SessionID+".jsonl")
	require.NotEmpty(t, p.Env["CLAUDE_CONFIG_DIR"])
	require.NotEmpty(t, p.SessionID)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(transcript), 0o600))
}

func TestScanClaudeSessionError(t *testing.T) {
	// A normal assistant turn followed by trailing bookkeeping lines.
	okSession := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}
{"type":"system","subtype":"init"}
`
	startedAt := time.Date(2026, 12, 20, 18, 24, 0, 0, time.UTC)
	dropped := claudeDroppedStream(time.Date(2026, 12, 20, 18, 25, 16, 299_000_000, time.UTC))
	without := func(content, fields string) string { return strings.Replace(content, fields, "", 1) }
	ambiguous := without(dropped, `"streamCutCause":"stale_connection","apiErrorParams":{"connection":"network"},`)
	tests := []struct {
		name       string
		content    string
		wantReason string
		wantFound  bool
		wantPolicy bool
	}{
		{name: "issue trace", content: dropped, wantReason: claudeDroppedStreamReason, wantFound: true, wantPolicy: true},
		{name: "network parameter alone", content: without(dropped, `"streamCutCause":"stale_connection",`), wantReason: claudeDroppedStreamReason, wantFound: true, wantPolicy: true},
		{name: "cut cause with malformed params", content: strings.Replace(dropped, `{"connection":"network"}`, `[]`, 1), wantReason: claudeDroppedStreamReason, wantFound: true, wantPolicy: true},
		{name: "malformed cut cause with network parameter", content: strings.Replace(dropped, `"stale_connection"`, `[]`, 1), wantReason: claudeDroppedStreamReason, wantFound: true, wantPolicy: true},
		{name: "no network evidence", content: ambiguous, wantReason: claudeDroppedStreamReason, wantFound: true},
		{name: "malformed api error", content: strings.Replace(dropped, `"connection_failed"`, `{}`, 1), wantReason: claudeDroppedStreamReason, wantFound: true},
		{name: "network evidence with different api error", content: strings.Replace(dropped, "connection_failed", "rate_limit", 1), wantReason: claudeDroppedStreamReason, wantFound: true},
		{name: "no api error flag", content: without(dropped, `"isApiErrorMessage":true,`)},
		{name: "earlier invocation", content: claudeDroppedStream(startedAt.Add(-time.Second))},
		{name: "undated evidence", content: without(dropped, `"timestamp":"2026-12-20T18:25:16.299Z",`), wantReason: claudeDroppedStreamReason, wantFound: true},
		{name: "malformed timestamp", content: strings.Replace(dropped, `"2026-12-20T18:25:16.299Z"`, `42`, 1), wantReason: claudeDroppedStreamReason, wantFound: true},
		{name: "turn recovers", content: dropped + okSession},
		{name: "malformed reply timestamp does not clear error", content: dropped + `{"type":"assistant","timestamp":"bad","message":{}}` + "\n", wantReason: claudeDroppedStreamReason, wantFound: true, wantPolicy: true},
		{name: "later ambiguous error wins", content: dropped + ambiguous, wantReason: claudeDroppedStreamReason, wantFound: true},
		{
			name:      "clean session",
			content:   okSession,
			wantFound: false,
		},
		{
			name:       "quota limit",
			content:    `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","content":[{"type":"text","text":"You've hit your limit · resets 5pm (Europe/Amsterdam)"}]}}` + "\n",
			wantReason: "You've hit your limit · resets 5pm (Europe/Amsterdam)",
			wantFound:  true,
		},
		{
			name:       "api error not on last line",
			content:    `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: Repeated 529 Overloaded errors"}]}}` + "\n" + `{"type":"progress"}` + "\n" + `{"type":"last-prompt"}` + "\n",
			wantReason: "API Error: Repeated 529 Overloaded errors",
			wantFound:  true,
		},
		{
			name: "last error wins over earlier one",
			content: `{"type":"assistant","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"API Error: 500"}]}}` + "\n" +
				`{"type":"assistant","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"Not logged in · Please run /login"}]}}` + "\n",
			wantReason: "Not logged in · Please run /login",
			wantFound:  true,
		},
		{
			name:       "flag set but content is a bare string",
			content:    `{"type":"assistant","isApiErrorMessage":true,"message":{"content":"Prompt is too long"}}` + "\n",
			wantReason: "Prompt is too long",
			wantFound:  true,
		},
		{
			name:       "flag set but no extractable text",
			content:    `{"type":"assistant","isApiErrorMessage":true,"message":{"content":[]}}` + "\n",
			wantReason: "agent reported an API error",
			wantFound:  true,
		},
		{
			name:      "malformed lines are skipped",
			content:   "not json\n{}\n" + `{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}` + "\n",
			wantFound: false,
		},
		{
			// A giant tool-result line must not abort the scan and hide a later
			// error entry (would be a false negative — the bug this guards).
			name: "error entry after an oversized line",
			content: `{"type":"user","message":{"content":[{"type":"tool_result","content":"` + strings.Repeat("x", 2<<20) + `"}]}}` + "\n" +
				`{"type":"assistant","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"API Error: 500"}]}}` + "\n",
			wantReason: "API Error: 500",
			wantFound:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0o644))

			reason, disposition := scanClaudeSessionError(path, startedAt)
			assert.Equal(t, tt.wantFound, disposition != agentErrorNone)
			assert.Equal(t, tt.wantPolicy, disposition == agentErrorStageFailure)
			assert.Equal(t, tt.wantReason, reason)
		})
	}
}

func TestScanClaudeSessionErrorMissingFile(t *testing.T) {
	reason, disposition := scanClaudeSessionError(filepath.Join(t.TempDir(), "nope.jsonl"), time.Time{})
	assert.Equal(t, agentErrorNone, disposition)
	assert.Empty(t, reason)
}

func TestBugHuntClaudeInvocationErrorsAndSummary(t *testing.T) {
	const old = `{"type":"assistant","timestamp":"2026-12-06T10:00:00Z","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"API Error: old limit"}]}}`
	const recent = `{"type":"assistant","timestamp":"2026-12-06T12:05:00Z","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"API Error: current limit"}]}}`
	const success = `{"type":"assistant","timestamp":"2026-12-06T12:10:00Z","message":{"content":[{"type":"text","text":"Done"}]}}`
	startedAt := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, lines, wantError, final string
	}{
		{name: "no current assistant reply", lines: old},
		{name: "current error", lines: old + "\n" + recent, wantError: "API Error: current limit", final: "API Error: current limit"},
		{name: "recovered in the same invocation", lines: old + "\n" + recent + "\n" + success, final: "Done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "projects", "repo", "sess.jsonl")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(tc.lines), 0o644))
			params := RunnerParams{SessionID: "sess", Env: map[string]string{"CLAUDE_CONFIG_DIR": dir}}
			agent := config.Agent{FailurePatterns: config.DefaultFailurePatterns}
			reason, kind, disposition := (&Daemon{}).detectAgentError(agent, params, 0, startedAt, process.Result{}, false)
			assert.Equal(t, tc.wantError != "", disposition != agentErrorNone)
			assert.Equal(t, tc.wantError, reason)
			if tc.wantError != "" {
				assert.Equal(t, metrics.ErrorKindSessionAPI, kind)
			}
			assert.Equal(t, tc.final, finalAssistantMessage(testLogger(t), params, startedAt))
		})
	}
}

const piLimitReason = "Pi reached the output limit without text or a tool call"

func piLimit(at time.Time, content string) string {
	return fmt.Sprintf(`{"type":"message","timestamp":%q,"message":{"role":"assistant","stopReason":"length","content":%s}}`+"\n", at.UTC().Format(time.RFC3339Nano), content)
}

func TestScanPiSessionError(t *testing.T) {
	startedAt := time.Date(2026, time.August, 11, 2, 7, 40, 0, time.UTC)
	tests := []struct {
		name        string
		content     string
		wantReason  string
		wantFound   bool
		wantFailure bool
	}{
		{name: "empty", content: piLimit(startedAt, `[]`), wantReason: piLimitReason, wantFailure: true},
		{name: "thinking", content: piLimit(startedAt, `[{"type":"thinking","thinking":"plan"}]`), wantReason: piLimitReason, wantFailure: true},
		{name: "whitespace", content: piLimit(startedAt, `[{"type":"text","text":" \n\t"}]`), wantReason: piLimitReason, wantFailure: true},
		{name: "empty thinking", content: piLimit(startedAt, `[{"type":"thinking","thinking":""}]`), wantReason: piLimitReason, wantFailure: true},
		{name: "missing thinking", content: piLimit(startedAt, `[{"type":"thinking"}]`)},
		{name: "null thinking", content: piLimit(startedAt, `[{"type":"thinking","thinking":null}]`)},
		{name: "non-string thinking", content: piLimit(startedAt, `[{"type":"thinking","thinking":42}]`)},
		{name: "partial", content: piLimit(startedAt, `[{"type":"thinking","thinking":"plan"},{"type":"text","text":"start"}]`)},
		{name: "tool", content: piLimit(startedAt, `[{"type":"toolCall","name":"bash"}]`)},
		{name: "tool with malformed stop reason", content: piLimit(startedAt, `[]`) + `{"timestamp":"2026-08-11T02:07:45Z","message":{"role":"assistant","stopReason":42,"content":[{"type":"toolCall"}]}}`},
		{name: "tool with malformed error message", content: piLimit(startedAt, `[]`) + `{"timestamp":"2026-08-11T02:07:45Z","message":{"role":"assistant","stopReason":"toolUse","errorMessage":{},"content":[{"type":"toolCall"}]}}`},
		{name: "stale", content: piLimit(startedAt.Add(-time.Second), `[]`)},
		{name: "recovery", content: piLimit(startedAt, `[]`) + `{"timestamp":"2026-08-11T02:07:45Z","message":{"role":"assistant","stopReason":"stop"}}`},
		{name: "missing timestamp", content: `{"message":{"role":"assistant","stopReason":"length","content":[]}}`},
		{name: "bad timestamp", content: strings.Replace(piLimit(startedAt, `[]`), startedAt.Format(time.RFC3339), "bad", 1)},
		{name: "missing content", content: strings.Replace(piLimit(startedAt, `[]`), `,"content":[]`, "", 1)},
		{name: "null", content: piLimit(startedAt, `null`)},
		{name: "not array", content: piLimit(startedAt, `""`)},
		{name: "bad block", content: piLimit(startedAt, `[null]`)},
		{name: "missing text", content: piLimit(startedAt, `[{"type":"text"}]`)},
		{
			name:       "usage limit",
			content:    `{"type":"message","timestamp":"2026-08-11T02:07:44.744Z","message":{"role":"assistant","stopReason":"error","errorMessage":"Codex error: The usage limit has been reached","diagnostic":{"stack":"private details"}}}`,
			wantReason: "Codex error: The usage limit has been reached",
			wantFound:  true,
		},
		{
			name:       "expired token",
			content:    `{"type":"message","timestamp":"2026-08-11T02:07:44.744Z","message":{"role":"assistant","stopReason":"error","errorMessage":"Provided authentication token is expired."}}`,
			wantReason: "Provided authentication token is expired.",
			wantFound:  true,
		},
		{
			name:       "aborted with error message",
			content:    `{"type":"message","timestamp":"2026-08-11T02:07:44.744Z","message":{"role":"assistant","stopReason":"aborted","errorMessage":"request cancelled upstream"}}`,
			wantReason: "request cancelled upstream",
			wantFound:  true,
		},
		{
			name:       "aborted without error message",
			content:    `{"type":"message","timestamp":"2026-08-11T02:07:44.744Z","message":{"role":"assistant","stopReason":"aborted"}}`,
			wantReason: "the turn stopped: aborted",
			wantFound:  true,
		},
		{
			name: "later clean assistant message wins",
			content: `{"type":"message","timestamp":"2026-08-11T02:07:44.744Z","message":{"role":"assistant","stopReason":"error","errorMessage":"temporary error"}}` + "\n" +
				`{"type":"message","timestamp":"2026-08-11T02:07:45.744Z","message":{"role":"assistant","stopReason":"stop"}}`,
			wantFound: false,
		},
		{
			name: "old invocation error is ignored",
			content: `{"type":"message","timestamp":"2026-08-11T02:07:39.999Z","message":{"role":"assistant","stopReason":"error","errorMessage":"old error"}}` + "\n" +
				`{"type":"message","timestamp":"2026-08-11T02:07:44.744Z","message":{"role":"assistant","stopReason":"stop"}}`,
			wantFound: false,
		},
		{
			name:      "old invocation error without a current message is ignored",
			content:   `{"type":"message","timestamp":"2026-08-11T02:07:39.999Z","message":{"role":"assistant","stopReason":"error","errorMessage":"old error"}}`,
			wantFound: false,
		},
		{
			name: "missing assistant messages",
			content: `{"type":"session","timestamp":"2026-08-11T02:07:44.000Z"}` + "\n" +
				`{"type":"message","timestamp":"2026-08-11T02:07:44.744Z","message":{"role":"user"}}`,
			wantFound: false,
		},
		{
			name:      "malformed input",
			content:   "not json\n{\"type\":\"message\"",
			wantFound: false,
		},
		{
			name: "malformed and oversized lines before an error",
			content: "not json\n" +
				`{"type":"message","timestamp":"2026-08-11T02:07:43.000Z","message":{"role":"toolResult","content":"` + strings.Repeat("x", 2<<20) + `"}}` + "\n" +
				`{"type":"message","timestamp":"2026-08-11T02:07:44.744Z","message":{"role":"assistant","stopReason":"error","errorMessage":"Request timed out."}}`,
			wantReason: "Request timed out.",
			wantFound:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0o644))

			reason, disposition := scanPiSessionError(path, startedAt)
			assert.Equal(t, tt.wantFound, disposition == agentErrorPause)
			assert.Equal(t, tt.wantFailure, disposition == agentErrorStageFailure)
			assert.Equal(t, tt.wantReason, reason)
		})
	}
}

func TestScanPiSessionErrorMissingFile(t *testing.T) {
	reason, disposition := scanPiSessionError(filepath.Join(t.TempDir(), "nope.jsonl"), time.Now())
	assert.Equal(t, agentErrorNone, disposition)
	assert.Empty(t, reason)
}

const piLoginToolResult = `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"call-1","name":"bash","arguments":{"command":"kontora config"}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"call-1","toolName":"bash","isError":false,"content":[{"type":"text","text":"(?i)Please run /login"}]}}`

const piLoginAssistantText = `{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Please run /login"}]}}`

func TestDetectAgentError(t *testing.T) {
	startedAt := time.Now()
	staleTime := startedAt.Add(-time.Minute)
	dropped := claudeDroppedStream(startedAt.Add(time.Second))

	tests := []struct {
		name          string
		log           string
		priorLog      string
		session       string
		patterns      []string
		raw           bool
		claude        bool
		pipelineStage bool
		result        process.Result
		wantReason    string
		wantKind      string
		wantFound     bool
		wantPolicy    bool
	}{
		{name: "Pi outside pipeline", session: piLimit(startedAt, `[]`)},
		{name: "Pi nonzero", pipelineStage: true, session: piLimit(startedAt, `[]`), result: process.Result{ExitCode: 1}},
		{
			name: "Pi pipeline limit", pipelineStage: true, session: piLimit(startedAt, `[]`),
			wantReason: piLimitReason, wantKind: metrics.ErrorKindSessionAPI, wantFound: true, wantPolicy: true,
		},
		{
			name: "Pi pattern takes precedence", pipelineStage: true, session: piLoginAssistantText + "\n" + piLimit(startedAt, `[]`),
			patterns: []string{"Please run /login"}, wantReason: `output matched failure pattern "Please run /login"`,
			wantKind: metrics.ErrorKindFailurePattern, wantFound: true,
		},
		{
			name:     "old session is ignored",
			log:      "all good\n",
			patterns: []string{"(?i)Please run /login"},
		},
		{
			name:       "streamed pattern outside capped output",
			log:        "all good\n",
			raw:        true,
			patterns:   []string{"quota exceeded"},
			result:     process.Result{FailurePattern: new("quota exceeded")},
			wantReason: `output matched failure pattern "quota exceeded"`,
			wantKind:   metrics.ErrorKindFailurePattern,
			wantFound:  true,
		},
		{
			name:     "raw fallback ignores earlier attempts",
			priorLog: "Error: quota exceeded\n",
			log:      "all good\n",
			raw:      true,
			patterns: []string{"quota exceeded"},
		},
		{
			name:       "raw fallback still matches current attempt",
			priorLog:   "all good\n",
			log:        "Error: quota exceeded\n",
			raw:        true,
			patterns:   []string{"quota exceeded"},
			wantReason: `output matched failure pattern "quota exceeded"`,
			wantKind:   metrics.ErrorKindFailurePattern,
			wantFound:  true,
		},
		{
			name:     "structured session retains its own error policy",
			log:      "all good\n",
			patterns: []string{"quota exceeded"},
			result:   process.Result{FailurePattern: new("quota exceeded")},
		},
		{
			name:     "no current session does not fall back to raw output",
			log:      "Error: quota exceeded\n",
			patterns: []string{"quota exceeded"},
		},
		{
			name:     "tool result is ignored",
			session:  piLoginToolResult,
			patterns: []string{"(?i)Please run /login"},
		},
		{
			name:       "assistant text matches",
			session:    piLoginAssistantText,
			patterns:   []string{"(?i)Please run /login"},
			wantReason: `output matched failure pattern "(?i)Please run /login"`,
			wantKind:   metrics.ErrorKindFailurePattern,
			wantFound:  true,
		},
		{
			name:       "Claude network failure does not match patterns in synthetic text",
			session:    dropped,
			claude:     true,
			patterns:   []string{"Connection lost mid-response"},
			wantReason: claudeDroppedStreamReason,
			wantKind:   metrics.ErrorKindSessionAPI,
			wantFound:  true,
			wantPolicy: true,
		},
		{
			name:       "separate Claude assistant text prevents routing a network failure",
			session:    `{"type":"assistant","message":{"content":[{"type":"text","text":"Please run /login"}]}}` + "\n" + dropped,
			claude:     true,
			patterns:   []string{"Please run /login"},
			wantReason: claudeDroppedStreamReason,
			wantKind:   metrics.ErrorKindSessionAPI,
			wantFound:  true,
		},
		{
			name: "Claude tool result is ignored",
			session: `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"call-1","name":"Bash","input":{"command":"kontora config"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call-1","content":"(?i)Please run /login"}]}}`,
			claude:   true,
			patterns: []string{"(?i)Please run /login"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			logFile := filepath.Join(dir, "run.log")
			require.NoError(t, os.WriteFile(logFile, []byte(tt.priorLog+tt.log), 0o644))
			d := &Daemon{}
			params := RunnerParams{LogFile: logFile}
			binary := "some-agent"
			if !tt.raw {
				binary = "pi"
				params.SessionDir = filepath.Join(dir, "sessions")
				sessionPath := filepath.Join(params.SessionDir, "session.jsonl")
				if tt.claude {
					binary = "claude"
					params.SessionDir = ""
					params.SessionID = resumeTestSessionID
					params.Env = map[string]string{"CLAUDE_CONFIG_DIR": dir}
					sessionPath = filepath.Join(dir, "projects", "repo", params.SessionID+".jsonl")
				}
				require.NoError(t, os.MkdirAll(filepath.Dir(sessionPath), 0o755))
				if tt.session == "" {
					require.NoError(t, os.WriteFile(sessionPath, []byte(piLoginAssistantText), 0o644))
					require.NoError(t, os.Chtimes(sessionPath, staleTime, staleTime))
				} else {
					require.NoError(t, os.WriteFile(sessionPath, []byte(tt.session), 0o644))
					require.NoError(t, materializeSessionLog(sessionPath, !tt.claude, logFile))
					data, err := os.ReadFile(logFile)
					require.NoError(t, err)
					if strings.Contains(tt.session, "Please run /login") {
						require.Contains(t, string(data), "Please run /login")
					}
				}
			}
			reason, kind, disposition := d.detectAgentError(
				config.Agent{Binary: binary, FailurePatterns: tt.patterns},
				params,
				int64(len(tt.priorLog)),
				startedAt,
				tt.result,
				tt.pipelineStage,
			)
			assert.Equal(t, tt.wantFound, disposition != agentErrorNone)
			assert.Equal(t, tt.wantPolicy, disposition == agentErrorStageFailure)
			assert.Equal(t, tt.wantReason, reason)
			assert.Equal(t, tt.wantKind, kind)
		})
	}
}

func TestDetectSessionFailurePatterns(t *testing.T) {
	agents := []struct {
		binary, assistant, call, result string
	}{
		{
			binary:    "claude",
			assistant: `{"type":"assistant","message":{"content":[%s]}}`,
			call:      `{"type":"tool_use","id":"call-%d","name":"Bash","input":{"command":"quota exceeded"}}`,
			result:    `{"type":"user","message":{"content":[{"type":"tool_result","content":%q}]}}`,
		},
		{
			binary:    "pi",
			assistant: `{"type":"message","message":{"role":"assistant","content":[%s]}}`,
			call:      `{"type":"toolCall","id":"call-%d","name":"bash","arguments":{"command":"quota exceeded"}}`,
			result:    `{"type":"message","message":{"role":"toolResult","content":[{"type":"text","text":%q}]}}`,
		},
	}
	for _, agent := range agents {
		t.Run(agent.binary, func(t *testing.T) {
			text := func(s string) string { return fmt.Sprintf(`{"type":"text","text":%q}`, s) }
			assistant := func(blocks ...string) string {
				return fmt.Sprintf(agent.assistant, strings.Join(blocks, ",")) + "\n"
			}
			call := fmt.Sprintf(agent.call, 0)
			result := fmt.Sprintf(agent.result, "quota exceeded") + "\n"
			largeResult := fmt.Sprintf(agent.result, strings.Repeat("x", 2<<20)) + "\n"
			failure := assistant(text("quota exceeded"))
			var tools strings.Builder
			for i := range logfmt.MaxTapeEvents + 1 {
				tools.WriteString(assistant(fmt.Sprintf(agent.call, i)))
			}
			const multi = `^quota\nexceeded$`
			tests := []struct {
				name, jsonl string
				patterns    []string
				want        string
			}{
				{name: "after the display cap", jsonl: tools.String() + failure, patterns: []string{"quota exceeded"}, want: "quota exceeded"},
				{name: "before a large tool result", jsonl: failure + largeResult, patterns: []string{"quota exceeded"}, want: "quota exceeded"},
				{name: "after a large tool result", jsonl: largeResult + "bad json\n" + strings.TrimSuffix(failure, "\n"), patterns: []string{"quota exceeded"}, want: "quota exceeded"},
				{name: "tool arguments and results are ignored", jsonl: assistant(call) + result, patterns: []string{"quota exceeded"}},
				{name: "separate messages never join", jsonl: assistant(text("quota")) + assistant(text("exceeded")), patterns: []string{`quota\nexceeded`}},
				{name: "tool round trip separates messages", jsonl: assistant(text("quota"), call) + result + assistant(text("exceeded")), patterns: []string{`quota\nexceeded`}},
				{name: "tool call separates blocks", jsonl: assistant(text("quota"), call, text("exceeded")), patterns: []string{`quota\nexceeded`}},
				{name: "adjacent blocks join inside a message", jsonl: assistant(text("quota"), text("exceeded")), patterns: []string{multi}, want: multi},
				{name: "newline inside one block matches", jsonl: assistant(text("quota\nexceeded")), patterns: []string{multi}, want: multi},
				{name: "configured order wins", jsonl: assistant(text("other failure")) + failure, patterns: []string{"[invalid", "quota exceeded", "other failure"}, want: "quota exceeded"},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					startedAt := time.Now()
					dir := t.TempDir()
					params := RunnerParams{SessionDir: dir}
					path := filepath.Join(dir, "session.jsonl")
					if agent.binary == "claude" {
						params.SessionDir = ""
						params.SessionID = resumeTestSessionID
						params.Env = map[string]string{"CLAUDE_CONFIG_DIR": dir}
						path = filepath.Join(dir, "projects", "repo", params.SessionID+".jsonl")
						require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
					}
					require.NoError(t, os.WriteFile(path, []byte(tt.jsonl), 0o644))
					d := &Daemon{}
					reason, kind, disposition := d.detectAgentError(config.Agent{Binary: agent.binary, FailurePatterns: tt.patterns}, params, 0, startedAt, process.Result{}, false)
					if tt.want == "" {
						assert.Equal(t, agentErrorNone, disposition)
						assert.Empty(t, reason)
						assert.Empty(t, kind)
						return
					}
					assert.Equal(t, agentErrorPause, disposition)
					assert.Equal(t, metrics.ErrorKindFailurePattern, kind)
					assert.Equal(t, fmt.Sprintf("output matched failure pattern %q", tt.want), reason)
				})
			}
		})
	}
}

func TestDefaultFailurePatternsMatchRealErrors(t *testing.T) {
	positives := []string{
		"API Error: Repeated 529 Overloaded errors",
		`API Error: 500 {"type":"error"}`,
		"You've hit your limit · resets 5pm (Europe/Amsterdam)",
		"Claude AI usage limit reached",
		"Not logged in · Please run /login",
		"Invalid API key · Please run /login",
		"Prompt is too long",
		"openai: insufficient_quota: You exceeded your current quota",
		"Rate limit reached for gpt-4 in organization org-abc",
	}
	// Benign agent prose / source code that mentions the same domain words must
	// NOT trip detection — e.g. a ticket that implements rate limiting.
	negatives := []string{
		"I'll implement rate limiting for the querier module",
		"Added RateLimitIngestBytesBurst and a rate.Limiter",
		"the rate limit exceeded case returns HTTP 429",
		"func TestRateLimit(t *testing.T) {",
		"updated the quota accounting in overrides.go",
	}
	for _, s := range positives {
		_, ok := matchFailurePatterns(s, config.DefaultFailurePatterns)
		assert.Truef(t, ok, "expected default patterns to match %q", s)
	}
	for _, s := range negatives {
		_, ok := matchFailurePatterns(s, config.DefaultFailurePatterns)
		assert.Falsef(t, ok, "expected default patterns NOT to match %q", s)
	}
}

func TestMatchFailurePatterns(t *testing.T) {
	tests := []struct {
		name      string
		content   string
		patterns  []string
		wantFound bool
	}{
		{
			name:      "no patterns",
			content:   "anything",
			patterns:  nil,
			wantFound: false,
		},
		{
			name:      "match",
			content:   "some log\nusage limit reached\nmore",
			patterns:  []string{"usage limit reached"},
			wantFound: true,
		},
		{
			name:      "no match",
			content:   "all good here",
			patterns:  []string{"usage limit reached", "^API Error:"},
			wantFound: false,
		},
		{
			name:      "second pattern matches",
			content:   "API Error: 500 internal",
			patterns:  []string{"quota exceeded", "^API Error:"},
			wantFound: true,
		},
		{
			name:      "invalid regex is skipped, valid one still matches",
			content:   "boom",
			patterns:  []string{"[unterminated", "boom"},
			wantFound: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reason, found := matchFailurePatterns(tt.content, tt.patterns)
			assert.Equal(t, tt.wantFound, found)
			if tt.wantFound {
				assert.NotEmpty(t, reason)
			}
		})
	}
}
