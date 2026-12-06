package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/pricing"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestBugHuntClaudeSubagentsAffectCostLogsAndLiveVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "projects", "repo", "sess.jsonl")
	child := filepath.Join(filepath.Dir(path), "sess", "subagents", "agent-01.jsonl")
	const opus = `{"type":"assistant","message":{"id":"a","model":"claude-opus-4-6","usage":{"output_tokens":5000},"content":[{"type":"text","text":"parent"}]}}` + "\n"
	const haiku = `{"type":"assistant","message":{"id":"b","model":"claude-haiku-4-5-20251001","usage":{"output_tokens":10},"content":[{"type":"text","text":"delegated"}]}}` + "\n"
	appendFile(t, path, opus)
	cache := transcriptCache{}
	main, version, err := cache.read(path, false)
	require.NoError(t, err)
	require.NotEmpty(t, version)
	assert.Equal(t, 5000, main.Totals.Output)

	appendFile(t, child, haiku)
	appendFile(t, filepath.Join(filepath.Dir(child), "agent-01.meta.json"), haiku)
	appendFile(t, filepath.Join(filepath.Dir(path), "other", "subagents", "agent-02.jsonl"), haiku)
	withChild, childVersion, err := cache.read(path, false)
	require.NoError(t, err)
	assert.NotEqual(t, version, childVersion)
	assert.Equal(t, 5010, withChild.Totals.Output)
	assert.Equal(t, "claude-opus-4-6", withChild.Model, "the parent still names the run")

	// A second block in the same child response revises usage, not the turn count.
	const childTail = `{"type":"assistant","message":{"id":"b","model":"claude-haiku-4-5-20251001","usage":{"output_tokens":20},"content":[{"type":"text","text":"delegated follow-up"}]}}` + "\n"
	appendFile(t, child, childTail)
	withChild, newVersion, err := cache.readConditional(path, false, func(s string) bool { return s == childVersion })
	require.NoError(t, err)
	assert.NotEqual(t, childVersion, newVersion)
	assert.Equal(t, 5020, withChild.Totals.Output)
	assert.Equal(t, logfmt.Usage{Output: 20}, withChild.ModelUsage["claude-haiku-4-5-20251001"])
	withChild.ModelUsage["claude-opus-4-6"] = logfmt.Usage{}
	detached, _, err := cache.read(path, false)
	require.NoError(t, err)
	assert.Equal(t, logfmt.Usage{Output: 5000}, detached.ModelUsage["claude-opus-4-6"])

	now := time.Now()
	tk := &ticket.Ticket{ID: "kon-huntusage", Pipeline: "pipe", History: []ticket.HistoryEntry{{Stage: "code", CompletedAt: &now}}}
	logs := t.TempDir()
	d := costTestDaemon(t, logs, tk)
	params := RunnerParams{SessionID: "sess", Env: map[string]string{"CLAUDE_CONFIG_DIR": dir}, LogFile: filepath.Join(logs, tk.ID, "code.log")}
	sidecar := statsSidecarPath(logs, tk.ID, "code", 0)
	usage, complete := d.materializeAgentLogs(testLogger(t), params, sidecar, runScope{})
	require.True(t, complete)
	assert.Equal(t, detached.Totals, usage)
	text, err := os.ReadFile(params.LogFile)
	require.NoError(t, err)
	assert.Contains(t, string(text), "[Subagent agent-01]\ndelegated\ndelegated follow-up")
	cost, err := d.GetTicketCost(tk.ID)
	require.NoError(t, err)
	require.NotNil(t, cost.CostUSD)
	assert.Equal(t, "0.125100", *cost.CostUSD)

	automationSidecar := filepath.Join(t.TempDir(), "events.json")
	require.NoError(t, writeAutomationTape(path, false, automationSidecar))
	assert.Equal(t, cost.CostUSD, automationRunCost(automationSidecar, "claude-sonnet-4-6"), "automations use the same mixed-model rates as tickets")

	prior, models := sessionUsageTotals(params, "")
	const newTurn = `{"type":"assistant","message":{"id":"c","model":"claude-haiku-4-5-20251001","usage":{"output_tokens":40},"content":[{"type":"text","text":"a new invocation"}]}}` + "\n"
	appendFile(t, path, newTurn)
	annotation := statsSidecarPath(logs, tk.ID, "code", 1)
	usage, complete = d.materializeAgentLogs(testLogger(t), params, annotation, runScope{prior: prior, priorModels: models})
	require.True(t, complete)
	assert.Equal(t, logfmt.Usage{Output: 40}, usage)
	metadata, err := readTapeMetadata(annotation)
	require.NoError(t, err)
	assert.Equal(t, map[string]logfmt.Usage{"claude-haiku-4-5-20251001": {Output: 40}}, metadata.ModelUsage)
}

func TestBugHuntGracefulResumeCountsTokensOnce(t *testing.T) {
	h := newHarness(t)
	claudeDir := t.TempDir()
	cfg := h.defaultConfig("claude", "claude")
	cfg.Environment = map[string]string{"CLAUDE_CONFIG_DIR": claudeDir}
	const id = "tst-hm3"
	h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
	started := make(chan string, 1)
	firstRunner := func(ctx context.Context, p RunnerParams) (process.Result, error) {
		now := time.Now()
		appendFile(t, filepath.Join(claudeDir, "projects", "repo", p.SessionID+".jsonl"), claudeAssistantLine(100, 20, 0, 0))
		started <- p.SessionID
		<-ctx.Done()
		return process.Result{ExitCode: -1, StartedAt: now, ExitedAt: time.Now()}, ctx.Err()
	}
	first, collectFirst := h.newMetricsDaemon(cfg, WithRunner(firstRunner))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- first.Run(ctx) }()
	var idBefore string
	select {
	case idBefore = <-started:
	case <-ctx.Done():
		t.Fatal("resumable agent did not start")
	}
	cancel()
	require.NoError(t, <-errCh)
	require.FileExists(t, resumeRecordPath(cfg, id, "step1"))
	assert.NotContains(t, collectFirst(), "kontora.agent.tokens", "the interrupted spend is deferred to recovery")

	resumed := make(chan string, 2)
	secondRunner := func(_ context.Context, p RunnerParams) (process.Result, error) {
		now := time.Now()
		appendFile(t, filepath.Join(claudeDir, "projects", "repo", p.SessionID+".jsonl"), claudeAssistantLine(40, 7, 0, 0))
		resumed <- p.SessionID
		return process.Result{ExitCode: 0, StartedAt: now, ExitedAt: time.Now()}, nil
	}
	second, collectSecond := h.newMetricsDaemon(cfg, WithRunner(secondRunner))
	ctx2, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	go func() { errCh <- second.Run(ctx2) }()
	h.waitForStatus(id+".md", ticket.StatusDone, 10*time.Second)
	stop()
	require.NoError(t, <-errCh)
	require.Len(t, resumed, 1)
	require.Equal(t, idBefore, <-resumed)
	tokens, ok := collectSecond()["kontora.agent.tokens"]
	require.True(t, ok)
	assert.Equal(t, map[string]int64{"input": 140, "output": 27, "cache_create": 0, "cache_read": 0}, sumByAttr(t, tokens, "kind"))
	finished, err := ticket.ParseFile(filepath.Join(h.tasksDir, id+".md"))
	require.NoError(t, err)
	require.Len(t, finished.History, 1, "shutdown and recovery represent one history run")
	metadata, err := readTapeMetadata(stageEventsPath(cfg, id, "step1", finished.History[0].Run))
	require.NoError(t, err)
	assert.Equal(t, &logfmt.Usage{Input: 140, Output: 27}, metadata.Usage)
}

func TestBugHuntCostMigrationAndUnknownBuckets(t *testing.T) {
	for _, tc := range []struct {
		name, agent      string
		revision         int
		usage            map[string]logfmt.Usage
		measured, priced bool
	}{
		{name: "old Claude counts withheld", agent: "claude"},
		{name: "old Pi remains priced", agent: "pi", measured: true, priced: true},
		{name: "unrecognized model makes mixed run unpriced", agent: "claude", revision: logfmt.ClaudeUsageRevision, measured: true, usage: map[string]logfmt.Usage{"claude-haiku-4-5": {Output: 18}, "unknown/model": {Output: 2}}},
		{name: "missing bucket cannot understate the cost", agent: "pi", measured: true, usage: map[string]logfmt.Usage{"claude-haiku-4-5": {Output: 18}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.json")
			data, err := json.Marshal(logfmt.Tape{Version: logfmt.TapeVersion, Agent: tc.agent, UsageRevision: tc.revision, Model: "claude-haiku-4-5", Totals: logfmt.Usage{Output: 20}, ModelUsage: tc.usage})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, data, 0o644))
			metadata, ok := (&statsCache{sidecars: make(map[string]statsSidecar)}).sidecarMetadata(path, true)
			require.True(t, ok)
			assert.Equal(t, tc.measured, metadata.Usage != nil)
			_, _, priced := calculateMetadataCost(metadata.Model, metadata, pricing.Resolve)
			assert.Equal(t, tc.priced, priced)
			assert.Equal(t, tc.priced, automationRunCost(path, "claude-haiku-4-5") != nil)
		})
	}
}
