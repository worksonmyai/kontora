package assistant

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
)

// StreamFlag is what claude calls the partial-message stream. pi has no flag of
// its own: its json mode is what turns the deltas on.
const (
	StreamFlag   = "--include-partial-messages"
	piStreamFlag = "--mode"

	BotTool      = "kontora_action"
	BotMCPServer = "kontora"
	BotMCPTool   = "mcp__" + BotMCPServer + "__" + BotTool
)

// StreamFlagFor names the flag that asks kind for the message as it is written.
// A build that predates it fails the turn at argument parsing, so the daemon
// matches on the name to retry without it.
func StreamFlagFor(kind string) string {
	switch kind {
	case config.AgentKindClaude:
		return StreamFlag
	case config.AgentKindPi:
		return piStreamFlag
	}
	return ""
}

// TurnSpec describes one headless assistant turn. It is a sibling of the
// daemon's buildAgentArgs rather than an overload of it: that one is
// ticket-shaped, with a tmux wait channel, a compaction channel and a resume
// record, none of which a turn has.
type TurnSpec struct {
	// Prompt is the user's message. It goes last, as the positional argument.
	Prompt string
	// SystemPrompt is appended for assistant chats and replaces it for bots.
	SystemPrompt string
	// SessionID is the session this turn runs against. Resume decides whether
	// it opens that session or continues it.
	SessionID string
	Resume    bool
	// SessionDir is where pi keeps the thread's session JSONL. Unused by claude,
	// which keys its own files by working directory.
	SessionDir string
	// GateFile is the per-turn settings JSON (claude) or extension (pi) that
	// routes every tool call through the gate.
	GateFile string
	// BotToolFile selects the restricted bot adapter instead of the assistant
	// gate. It names a Claude MCP config or a Pi extension.
	BotToolFile string
	// BotPromptFile is Claude's private per-turn prompt file. Keep live bot
	// context out of argv and below OS argument limits.
	BotPromptFile string
	// AddDirs are the directories claude may reach outside its cwd. A thread
	// runs in the tickets dir, so run logs and worktrees need naming.
	AddDirs []string
	// Stream asks for the message as it is written, so the pane renders prose
	// before it completes.
	Stream bool
}

// BuildArgs returns the argument list for one turn. A model or effort the agent
// cannot run together is rejected here as well as in config validation, because
// the assistant's model and effort are only paired with the agent at spawn time.
func BuildArgs(agentCfg config.Agent, model, effort string, spec TurnSpec) ([]string, error) {
	bot := spec.BotToolFile != ""
	if bot {
		if spec.GateFile != "" || len(spec.AddDirs) != 0 {
			return nil, fmt.Errorf("bot tools cannot be combined with assistant hooks or extra workspace access")
		}
		agentCfg = BotLauncher(agentCfg)
	}
	if err := agentCfg.CheckEffort(model, effort); err != nil {
		return nil, err
	}
	args := agentCfg.ArgsWith(model, effort)

	switch agentCfg.Kind() {
	case config.AgentKindClaude:
		if bot {
			args = append(args, "--tools", "", "--allowedTools", BotMCPTool,
				"--restricted", "--setting-sources", "", "--disable-slash-commands", "--no-chrome",
				"--permission-mode", "dontAsk", "--permission-prompts", "none",
				"--strict-mcp-config", "--mcp-config", spec.BotToolFile,
				"--system-prompt-snapshot", "off")
		}
		if spec.GateFile != "" {
			args = append(args, "--settings", spec.GateFile)
		}
		if len(spec.AddDirs) > 0 {
			// --add-dir is variadic, so it has to be followed by another flag
			// rather than by the positional prompt.
			args = append(args, "--add-dir")
			args = append(args, spec.AddDirs...)
		}
		if bot && spec.BotPromptFile != "" {
			args = append(args, "--system-prompt-file", spec.BotPromptFile)
		} else if spec.SystemPrompt != "" {
			flag := "--append-system-prompt"
			if bot {
				flag = "--system-prompt"
			}
			args = append(args, flag, spec.SystemPrompt)
		}
		args = append(args, "--print", "--output-format", "stream-json", "--verbose")
		if spec.Stream {
			args = append(args, StreamFlag)
		}
		if spec.Resume {
			args = append(args, "-r", spec.SessionID)
		} else {
			args = append(args, "--session-id", spec.SessionID)
		}
	case config.AgentKindPi:
		if bot {
			args = append(args, "--no-tools", "--tools", BotTool, "--no-extensions", "--no-mcp", "--no-skills",
				"--no-prompt-templates", "--no-themes", "--no-context-files", "--no-approve", "--offline",
				"-e", spec.BotToolFile)
		}
		if spec.GateFile != "" {
			args = append(args, "-e", spec.GateFile)
		}
		if spec.SystemPrompt != "" {
			flag := "--append-system-prompt"
			if bot {
				flag = "--system-prompt"
			}
			args = append(args, flag, spec.SystemPrompt)
		}
		// pi resumes by naming the same session id every turn, so there is no
		// separate resume flag. The transcript is read from --session-dir, not
		// from stdout: --mode json emits wire events, which is a different
		// shape from the session records logfmt.EventsPi parses.
		args = append(args, "--print", "--session-id", spec.SessionID, "--session-dir", spec.SessionDir)
		if spec.Stream {
			args = append(args, piStreamFlag, "json")
		}
	default:
		return nil, fmt.Errorf("agent %s: the assistant only supports claude and pi", agentCfg.Binary)
	}

	if spec.Prompt != "" {
		prompt := spec.Prompt
		if bot {
			args = append(args, "--")
			switch {
			case agentCfg.IsClaude():
				// Claude expands @mentions anywhere in the prompt using an
				// internal Read tool, even with --tools ''. Disable that route.
				prompt = strings.ReplaceAll(prompt, "@", "＠")
			case strings.HasPrefix(prompt, "@"):
				// Pi treats a positional @file as an attachment even after --.
				prompt = " " + prompt
			}
		}
		args = append(args, prompt)
	}
	return args, nil
}

// BotLauncher retains the launcher and Pi provider selection but does not
// carry over ordinary agent arguments: they can enable code execution, load
// settings or extensions, or even terminate option parsing. Model and effort
// are resolved separately and pinned when a bot thread is created.
func BotLauncher(agentCfg config.Agent) config.Agent {
	launch := config.Agent{Binary: agentCfg.Binary}
	args := agentCfg.Args
	switch filepath.Base(agentCfg.Binary) {
	case "op", "nono":
		for i, arg := range args {
			if arg == "--" && i+1 < len(args) {
				launch.Args = append(launch.Args, args[:i+2]...)
				args = args[i+2:]
				break
			}
		}
	}
	if agentCfg.IsPi() {
		for i := 0; i < len(args); i++ {
			arg := args[i]
			if arg == "--" {
				break
			}
			if val, ok := strings.CutPrefix(arg, "--provider="); ok && val != "" && !strings.HasPrefix(val, "-") {
				launch.Args = append(launch.Args, "--provider", val)
			} else if arg == "--provider" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				launch.Args = append(launch.Args, arg, args[i])
			}
		}
	}
	return launch
}
