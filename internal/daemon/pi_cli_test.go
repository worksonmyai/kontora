package daemon

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/headless"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestPiTmuxArgs(t *testing.T) {
	for _, tc := range []struct {
		name, binary string
		args, want   []string
	}{
		{"default", "pi", []string{"-e", "extension.js", "prompt"}, []string{"--tui-mode", "regular", "-e", "extension.js", "prompt"}},
		{"wrapper", "/bin/nono", []string{"run", "-p", "profile", "--", "/opt/bin/pi", "@prompt.txt"}, []string{"run", "-p", "profile", "--", "/opt/bin/pi", "--tui-mode", "regular", "@prompt.txt"}},
		{"explicit fullscreen", "op", []string{"run", "--", "pi", "--tui-mode", "fullscreen"}, []string{"run", "--", "pi", "--tui-mode", "fullscreen"}},
		{"positional flags", "pi", []string{"--", "--print"}, []string{"--tui-mode", "regular", "--", "--print"}},
		{"text with TTY", "pi", []string{"--mode", "text"}, []string{"--tui-mode", "regular", "--mode", "text"}},
		{"print", "pi", []string{"-p", "prompt"}, []string{"-p", "prompt"}},
		{"JSON", "pi", []string{"--mode", "json"}, []string{"--mode", "json"}},
		{"RPC", "pi", []string{"--mode", "rpc"}, []string{"--mode", "rpc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.args)
			assert.Equal(t, tc.want, piTmuxArgs(tc.binary, tc.args))
			assert.Equal(t, before, tc.args)
		})
	}
}

// KONTORA_PI_TEST_BIN points to node_modules/.bin/pi under a temporary npm prefix.
// The only provider is a local extension that returns scripted responses in-process.
func piCLIFixture(t *testing.T) (agent config.Agent, dir string, env map[string]string) {
	t.Helper()
	bin := os.Getenv("KONTORA_PI_TEST_BIN")
	if bin == "" {
		t.Skip("set KONTORA_PI_TEST_BIN to an isolated Pi CLI installation")
	}
	require.Equal(t, "pi", filepath.Base(bin))
	require.True(t, filepath.IsAbs(bin))
	node, err := exec.LookPath("node")
	require.NoError(t, err)
	dir = t.TempDir()
	home := t.TempDir()
	piHome := filepath.Join(home, "pi-agent")
	require.NoError(t, os.Mkdir(piHome, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(piHome, "settings.json"), []byte(`{"retry":{"enabled":false}}`), 0o600))
	return config.Agent{Binary: bin, Args: []string{"--offline", "--no-extensions", "--no-approve", "-e", offlinePiProvider(t)}}, dir, map[string]string{
		"HOME": home, "TMPDIR": home, "PATH": filepath.Dir(node) + ":/usr/bin:/bin",
		"PI_CODING_AGENT_DIR": piHome, "PI_OFFLINE": "1", "PI_SKIP_VERSION_CHECK": "1", "PI_TELEMETRY": "0",
	}
}

func offlinePiProvider(t *testing.T) string {
	t.Helper()
	provider, err := filepath.Abs("testdata/pi_offline_provider.mjs")
	require.NoError(t, err)
	return provider
}

const piFixtureModel = "kontora-fixture/offline"
const piFixtureReply = "Offline reply with Unicode: 雪\u2028next line."

func TestPiInstalledCLI(t *testing.T) {
	t.Run("assistant gate and session resume", func(t *testing.T) {
		agent, dir, env := piCLIFixture(t)
		agent.Args = append(agent.Args, "--tools", "read")
		version := piCLIVersion(t, agent.Binary, dir, env)
		t.Logf("Pi %s", version)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "fixture.txt"), []byte("offline input\n"), 0o600))
		gateEnv := map[string]string{assistantURLEnv: "https://kontora.invalid", assistantThreadEnv: "offline-thread"}
		gateFile := filepath.Join(dir, "assistant-gate.mjs")
		require.NoError(t, os.WriteFile(gateFile, []byte(renderAssistantExtension(gateEnv, "offline-nonce")), 0o600))
		sessionDir := filepath.Join(dir, "sessions")
		spec := assistant.TurnSpec{Prompt: "Read the fixture.", SessionID: "offline-thread", SessionDir: sessionDir, GateFile: gateFile, Stream: true}

		env["KONTORA_PI_TEST_CASE"] = "assistant"
		text, tools, failure := runPiFixtureTurn(t, agent, dir, env, spec)
		require.NoError(t, failure)
		assert.Equal(t, piFixtureReply, text)
		assert.Equal(t, []string{"read"}, tools)
		sessionFile, err := assistant.SessionPathStrict(config.AgentKindPi, spec.SessionID, "", sessionDir)
		require.NoError(t, err)
		require.NotEmpty(t, sessionFile)
		first, err := os.ReadFile(sessionFile)
		require.NoError(t, err)
		tape, err := logfmt.EventsPi(bytes.NewReader(first))
		require.NoError(t, err)
		last, err := logfmt.LastAssistantTextPi(bytes.NewReader(first))
		require.NoError(t, err)
		assert.Equal(t, piFixtureReply, last)
		wantCacheRead := 4
		if version == "1.9.1" {
			assert.Contains(t, string(first), `"type":"usage"`)
		}
		if bytes.Contains(first, []byte(`"type":"usage"`)) {
			wantCacheRead += 17
		}
		assert.Equal(t, logfmt.Usage{Input: 40, Output: 20, CacheCreate: 6, CacheRead: wantCacheRead}, tape.Totals)

		env["KONTORA_PI_TEST_CASE"] = "resume"
		spec.Prompt, spec.Resume = "Continue the same session.", true
		text, tools, failure = runPiFixtureTurn(t, agent, dir, env, spec)
		require.NoError(t, failure)
		assert.Equal(t, "Resumed offline reply.", text)
		assert.Empty(t, tools)
		resumed, err := assistant.SessionPathStrict(config.AgentKindPi, spec.SessionID, "", sessionDir)
		require.NoError(t, err)
		assert.Equal(t, sessionFile, resumed)

		env["KONTORA_PI_TEST_CASE"] = "length"
		spec.Prompt = "Return a truncated response."
		text, _, failure = runPiFixtureTurn(t, agent, dir, env, spec)
		require.ErrorContains(t, failure, "the model reached its output token limit")
		assert.Equal(t, piFixtureReply, text)
	})

	t.Run("bot tool and private context", func(t *testing.T) {
		agent, dir, env := piCLIFixture(t)
		if piCLIVersion(t, agent.Binary, dir, env) == "0.84.4" {
			t.Skip("Pi 0.84.4 lacks the bot's context_with_system hook and --no-mcp flag")
		}
		env["KONTORA_PI_TEST_CASE"] = "bot"
		env["KONTORA_BOT_URL"] = "https://kontora.invalid"
		env["KONTORA_BOT_TOKEN"] = "offline-token"
		env["KONTORA_BOT_CONTEXT_FILE"] = filepath.Join(dir, "context.txt")
		const private = "offline private bot context"
		require.NoError(t, os.WriteFile(env["KONTORA_BOT_CONTEXT_FILE"], []byte(private), 0o600))
		toolFile, err := writeBotChatToolFile(config.AgentKindPi, env)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.Remove(toolFile) })
		spec := assistant.TurnSpec{Prompt: "Use the bot tool.", SystemPrompt: "Bot test.", SessionID: "bot-thread",
			SessionDir: filepath.Join(dir, "sessions"), BotToolFile: toolFile, Stream: true}
		text, tools, failure := runPiFixtureTurn(t, agent, dir, env, spec)
		require.NoError(t, failure)
		assert.Equal(t, piFixtureReply, text)
		assert.Equal(t, []string{assistant.BotTool}, tools)
		file, err := assistant.SessionPathStrict(config.AgentKindPi, spec.SessionID, "", spec.SessionDir)
		require.NoError(t, err)
		raw, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.Contains(t, string(raw), "Offline bot result.")
		assert.NotContains(t, string(raw), private)
	})
}

func piCLIVersion(t *testing.T, binary, dir string, env map[string]string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary, "--version")
	cmd.Dir, cmd.Env = dir, envPairs(env)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	return strings.TrimSpace(string(out))
}

func runPiFixtureTurn(t *testing.T, agent config.Agent, dir string, env map[string]string, spec assistant.TurnSpec) (string, []string, error) {
	t.Helper()
	args, err := assistant.BuildArgs(agent, piFixtureModel, "", spec)
	require.NoError(t, err)
	if spec.BotToolFile != "" {
		// The production bot discards configured extensions. Add only the test provider.
		args = append([]string{"-e", offlinePiProvider(t)}, args...)
	}
	var text strings.Builder
	var tools []string
	var stderr bytes.Buffer
	stream := assistant.NewStreamWriter(config.AgentKindPi, nil, assistant.StreamHandler{
		Text: func(delta string) { text.WriteString(delta) },
		Tool: func(name string) { tools = append(tools, name) },
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, agent.Binary, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, envPairs(env), stream, &stderr
	require.NoError(t, cmd.Run(), "%s", stderr.String())
	require.NoError(t, stream.Close())
	return text.String(), tools, stream.Failure()
}

func TestPiInstalledPlanner(t *testing.T) {
	agent, dir, env := piCLIFixture(t)
	if piCLIVersion(t, agent.Binary, dir, env) == "0.84.4" {
		t.Skip("Pi 0.84.4 does not report whether agent_settled was aborted")
	}
	adapter := headless.Adapter{Runner: func(ctx context.Context, in headless.Invocation) (headless.ProcessResult, error) {
		in.Args = append([]string{"-e", offlinePiProvider(t)}, in.Args...)
		in.Env = append(in.Env, "KONTORA_PI_TEST_CASE=planner")
		return headless.DirectRunner(ctx, in)
	}}
	const decision = `{"version":1,"turn_id":"turn-1","snapshot_id":"snapshot-1","actions":[]}`
	result, err := adapter.Run(t.Context(), headless.Profile{Binary: agent.Binary, Model: piFixtureModel,
		Environment: map[string]string{"HOME": env["HOME"], "PATH": env["PATH"]}},
		headless.Turn{Input: []byte(decision), Timeout: 15 * time.Second, Limits: headless.DefaultLimits()})
	require.NoError(t, err)
	assert.JSONEq(t, decision, string(result.Decision))
	require.NotNil(t, result.Usage.CostUSD)
	assert.Equal(t, 0.01, *result.Usage.CostUSD)
}

func TestPiInstalledTodayBriefing(t *testing.T) {
	agent, _, env := piCLIFixture(t)
	d := todayBriefingTestDaemon(t, func(ctx context.Context, in headless.Invocation) (headless.ProcessResult, error) {
		in.Args = append([]string{"-e", offlinePiProvider(t)}, in.Args...)
		in.Env = append(in.Env, "KONTORA_PI_TEST_CASE=today", "PATH="+env["PATH"])
		return headless.DirectRunner(ctx, in)
	})
	d.agentLookup = func(string) (string, error) { return agent.Binary, nil }
	brief, err := d.runTodayBriefing(t.Context(), todayBriefingProfile{Binary: agent.Binary,
		Args: []string{"--model", piFixtureModel}, Timeout: 15 * time.Second}, web.TodayInfo{})
	require.NoError(t, err)
	assert.Equal(t, "Offline briefing", brief.Headline)
}

func TestPiInstalledTmux(t *testing.T) {
	agent, dir, env := piCLIFixture(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux unavailable")
	}
	// Use a short socket path and prevent the test server from inheriting live credentials.
	socketDir, err := os.MkdirTemp("", "kpi")
	require.NoError(t, err)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", socketDir)
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run(); _ = os.RemoveAll(socketDir) })
	start := exec.CommandContext(t.Context(), "tmux", "-f", "/dev/null", "new-session", "-d", "-s", "offline", "--", "/bin/sleep", "60")
	start.Env = append(envPairs(env), "TMUX_TMPDIR="+socketDir, "TERM=xterm-256color", "SHELL=/bin/sh")
	out, err := start.CombinedOutput()
	require.NoError(t, err, "%s", out)

	env["KONTORA_PI_TEST_CASE"] = "tmux"
	sessionDir := filepath.Join(dir, "sessions")
	args := append(agent.ArgsWith(piFixtureModel, ""), "--session-dir", sessionDir, "Show the fixture transcript.")
	p := RunnerParams{Binary: agent.Binary, Args: args, Dir: dir, SessionName: "offline", TicketID: "pi-fixture",
		SessionDir: sessionDir, Env: env, Timeout: 12 * time.Second, RequireTermination: true}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var result process.Result
	var runErr error
	go func() {
		defer close(done)
		result, runErr = tmuxRunner(ctx, p)
	}()
	t.Cleanup(func() { cancel(); <-done })
	target := tmux.WindowTarget(p.SessionName, p.TicketID)
	require.Eventually(t, func() bool {
		capture, err := exec.Command("tmux", "capture-pane", "-p", "-t", target, "-S", "-5000").Output()
		return err == nil && bytes.Contains(capture, []byte("Offline transcript line 1\n")) &&
			bytes.Contains(capture, []byte("Offline transcript line 40\n"))
	}, 8*time.Second, 100*time.Millisecond, "Pi must keep normal scrollback for the full transcript")
	mode, err := exec.Command("tmux", "display-message", "-p", "-t", target, "#{alternate_on}").Output()
	require.NoError(t, err)
	assert.Equal(t, "0", strings.TrimSpace(string(mode)))
	require.NoError(t, exec.Command("tmux", "send-keys", "-t", target, "C-d").Run())
	<-done
	require.NoError(t, runErr)
	assert.Zero(t, result.ExitCode)
}
