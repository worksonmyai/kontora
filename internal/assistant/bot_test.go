package assistant

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestBotThreadIdentityIsImmutable(t *testing.T) {
	store := NewStore(t.TempDir())
	thread := Thread{ID: BotChatID("scout"), Purpose: PurposeBot, BotID: "scout", RuntimeKey: "launcher", Agent: "scout-agent", Model: "sonnet"}
	require.NoError(t, store.Save(thread))
	loaded, err := store.Load(thread.ID)
	require.NoError(t, err)
	require.Equal(t, thread, loaded)
	for _, change := range []func(*Thread){
		func(t *Thread) { t.BotID = "other" },
		func(t *Thread) { t.Purpose = PurposeCompanion },
		func(t *Thread) { t.Agent = "new-agent" },
		func(t *Thread) { t.RuntimeKey = "new-launcher" },
		func(t *Thread) { t.Model = "opus" },
		func(t *Thread) { t.Cwd = "/another-dir" },
	} {
		changed := thread
		change(&changed)
		require.ErrorIs(t, store.Save(changed), ErrThreadPurpose)
	}
	thread.SessionID = "first-session"
	require.NoError(t, store.Save(thread))
	thread.SessionID = "other-session"
	require.ErrorIs(t, store.Save(thread), ErrThreadPurpose)
	thread.ID = NewID()
	require.ErrorIs(t, store.Save(thread), ErrThreadPurpose)
}

func TestBuildBotArgs(t *testing.T) {
	for _, tc := range []struct {
		name     string
		agent    config.Agent
		prompt   string
		wantArgs []string
	}{
		{
			name: "Claude",
			agent: config.Agent{Binary: "claude", Args: []string{
				"--dangerously-skip-permissions", "--allowedTools", "Bash", "--settings", "ordinary.json", "--model", "initial",
			}},
			prompt: "--permission-mode bypassPermissions and @/tmp/private-file",
			wantArgs: []string{"--model", "pinned", "--tools", "", "--allowedTools", BotMCPTool,
				"--restricted", "--setting-sources", "", "--disable-slash-commands", "--no-chrome",
				"--permission-mode", "dontAsk", "--permission-prompts", "none", "--strict-mcp-config", "--mcp-config", "bot.json",
				"--system-prompt-snapshot", "off", "--system-prompt-file", "private-prompt.txt", "--print", "--output-format", "stream-json", "--verbose",
				"--include-partial-messages", "-r", "sid", "--", "--permission-mode bypassPermissions and ＠/tmp/private-file"},
		},
		{
			name: "Pi launcher and provider",
			agent: config.Agent{Binary: "/bin/op", Args: []string{
				"run", "--", "/bin/pi", "--provider=openai", "--tools", "bash", "-e", "ordinary.js", "--", "foo",
			}},
			prompt: "@/tmp/private-file",
			wantArgs: []string{"run", "--", "/bin/pi", "--provider", "openai", "--model", "pinned", "--no-tools", "--tools", BotTool,
				"--no-extensions", "--no-mcp", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files", "--no-approve", "--offline",
				"-e", "bot.json", "--system-prompt", "bot brief", "--print", "--session-id", "sid", "--session-dir", "sessions",
				"--mode", "json", "--", " @/tmp/private-file"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := TurnSpec{BotToolFile: "bot.json", BotPromptFile: "private-prompt.txt", SessionID: "sid", SessionDir: "sessions", SystemPrompt: "bot brief", Resume: true, Stream: true, Prompt: tc.prompt}
			args, err := BuildArgs(tc.agent, "pinned", "", spec)
			require.NoError(t, err)
			require.Equal(t, tc.wantArgs, args)
			spec.GateFile = "ordinary.json"
			_, err = BuildArgs(tc.agent, "pinned", "", spec)
			require.Error(t, err)
		})
	}
}
