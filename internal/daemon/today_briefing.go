package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/headless"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/web"
)

const (
	todayBriefingTimeout      = 2 * time.Minute
	todayBriefingMaxBody      = 8 << 10
	todayBriefingMaxCached    = 64
	todayBriefingSystemPrompt = `Write a short Today briefing for a work dashboard, using only the supplied aggregate counts. Do not invent work details, names, IDs, explanations, priorities, or predictions. Zero counts are valid; when automations_available is false, don't make claims about automation activity. Be concise and use plain text without Markdown or links. Return only one JSON object with exactly three fields: headline (at most 140 characters), lede (at most 400 characters), and sections (exactly five nonempty strings, at most 300 characters each). The sections in order cover shipped work, waiting on you, work in flight, failures that need a look, and the rest of today. Use a short sentence even for an empty section.`
)

var (
	errTodayBriefingOutput     = errors.New("invalid Today briefing output")
	errTodayBriefingRun        = errors.New("briefing runtime failed; check the runtime version and provider credentials")
	errTodayBriefingSuperseded = errors.New("the day or assistant settings changed while the briefing was being written")
	todayBriefingSelection     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,255}$`)
)

type todayBriefingCache struct {
	mu      sync.Mutex
	writing bool // One billable Today turn at a time, even across project filters.
	entries map[string]todayBriefingEntry
	runner  headless.RunnerFunc // Option set before the daemon starts; nil uses the isolated runner.
}

type todayBriefingKey struct {
	start       time.Time
	settings    [sha256.Size]byte
	projectPath string
}

type todayBriefingEntry struct {
	key   todayBriefingKey
	brief web.TodayBriefing
}

// WithTodayBriefingRunner uses the existing replacement-environment headless
// runner seam. Unlike ordinary assistant turns and final summaries, this turn
// must not inherit the daemon's environment or have access to hooks or tools.
func WithTodayBriefingRunner(run headless.RunnerFunc) Option {
	return func(d *Daemon) { d.todayBrief.runner = run }
}

func (c *todayBriefingCache) claim() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.writing {
		return false
	}
	c.writing = true
	return true
}

func (c *todayBriefingCache) release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writing = false
}

// prune removes older days without letting a read which crossed midnight evict
// an entry from the new day. Each project otherwise retains one entry at most.
func (c *todayBriefingCache) prune(start time.Time) {
	for project, entry := range c.entries {
		if entry.key.start.Before(start) {
			delete(c.entries, project)
		}
	}
}

func (c *todayBriefingCache) get(project string, key todayBriefingKey) *web.TodayBriefing {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(key.start)
	entry, ok := c.entries[project]
	if !ok || entry.key != key {
		return nil
	}
	entry.brief.Sections = slices.Clone(entry.brief.Sections)
	return &entry.brief
}

func (c *todayBriefingCache) store(project string, key todayBriefingKey, brief web.TodayBriefing) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(key.start)
	if c.entries == nil {
		c.entries = make(map[string]todayBriefingEntry)
	}
	brief.Sections = slices.Clone(brief.Sections)
	c.entries[project] = todayBriefingEntry{key: key, brief: brief}
	if len(c.entries) > todayBriefingMaxCached {
		oldest := project
		for k, entry := range c.entries {
			if entry.brief.WrittenAt.Before(c.entries[oldest].brief.WrittenAt) {
				oldest = k
			}
		}
		delete(c.entries, oldest)
	}
}

type todayBriefingProfile struct {
	Agent, Binary     string
	Args, Credentials []string
	Timeout           time.Duration
}

func (p todayBriefingProfile) key(cfg *config.Config, project string, start time.Time) todayBriefingKey {
	// Compare effective Today settings, not the general assistant prompt, cwd,
	// or permissions. Do not retain credential values in the cache.
	encoded, _ := json.Marshal(p)
	return todayBriefingKey{start.UTC(), sha256.Sum256(encoded), cfg.Projects[project].Path}
}

func todayProfile(cfg *config.Config) (p todayBriefingProfile, ok bool) {
	assistant := cfg.Assistant
	agent, found := cfg.Agents[assistant.Agent]
	if !assistant.Enabled() || !found || agent.CheckEffort(assistant.Model, assistant.Effort) != nil {
		return p, false
	}
	// Never unwrap a configured launcher (which could bypass its sandbox), or
	// ask one to launch a restricted turn (which could add args or environment).
	kind := filepath.Base(agent.Binary)
	if kind != config.AgentKindClaude && kind != config.AgentKindPi {
		return p, false
	}
	p.Agent, p.Binary = assistant.Agent, agent.Binary
	p.Timeout = assistant.Timeout.Duration
	if p.Timeout <= 0 || p.Timeout > todayBriefingTimeout {
		p.Timeout = todayBriefingTimeout
	}
	model, effort := agent.Effective(assistant.Model, assistant.Effort)
	if model != "" {
		if !todayBriefingSelection.MatchString(model) {
			return p, false
		}
		p.Args = append(p.Args, "--model", model)
	}

	effortFlag := "--effort"
	levels := []string{"low", "medium", "high", "xhigh", "max"}
	keys := []string{"ANTHROPIC_API_KEY"} // Claude bare mode cannot use a subscription login.
	if kind == config.AgentKindPi {
		effortFlag = "--thinking"
		levels = append(levels, "off", "minimal")
		keys = append(keys, "ANTHROPIC_OAUTH_TOKEN", "OPENAI_API_KEY", "GEMINI_API_KEY", "GROQ_API_KEY", "MISTRAL_API_KEY", "OPENROUTER_API_KEY", "XAI_API_KEY")
	}
	if effort != "" {
		if !slices.Contains(levels, effort) {
			return p, false
		}
		p.Args = append(p.Args, effortFlag, effort)
	}
	if kind == config.AgentKindPi {
		// Provider selection can come from the normal Pi arguments, but this
		// turn never forwards an original argv element other than its value.
		for i, arg := range agent.Args {
			flag, value, inline := strings.Cut(arg, "=")
			if flag != "--provider" {
				continue
			}
			if !inline && i+1 < len(agent.Args) {
				value = agent.Args[i+1]
			}
			if !todayBriefingSelection.MatchString(value) {
				return p, false
			}
			p.Args = append(p.Args, "--provider", value)
			break
		}
	}
	for _, key := range keys {
		value := os.Getenv(key)
		if v, set := cfg.Environment[key]; set {
			value = v
		}
		if v, set := agent.Environment[key]; set {
			value = v
		}
		if value != "" && !strings.ContainsAny(value, "\x00\r\n") {
			p.Credentials = append(p.Credentials, key+"="+value)
		}
	}
	return p, len(p.Credentials) != 0
}

// todayBriefing is the entire GET path for assistant content. No model is
// invoked, including on a cache miss, a stale entry, or a new configuration.
func (d *Daemon) todayBriefing(project string, start time.Time) (bool, *web.TodayBriefing) {
	cfg := d.config()
	profile, ok := todayProfile(cfg)
	if !ok {
		return false, nil
	}
	return true, d.todayBrief.get(project, profile.key(cfg, project, start))
}

func (d *Daemon) RewriteToday(ctx context.Context, project string) (web.TodayBriefing, error) {
	var empty web.TodayBriefing
	cfg := d.config()
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if !d.todayBrief.claim() {
		return empty, web.ErrTodayBriefingBusy
	}
	defer d.todayBrief.release()

	info, err := d.GetToday(project)
	if err != nil {
		return empty, err
	}
	if d.config() != cfg {
		return empty, errTodayBriefingSuperseded
	}
	profile, ok := todayProfile(cfg)
	if !ok {
		return empty, web.ErrTodayBriefingUnavailable
	}
	brief, err := d.runTodayBriefing(ctx, profile, info)
	if err != nil {
		return empty, err
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	brief.WrittenAt = time.Now()
	if d.config() != cfg || brief.WrittenAt.Before(info.Start) || !brief.WrittenAt.Before(info.End) {
		return empty, errTodayBriefingSuperseded
	}
	d.todayBrief.store(project, profile.key(cfg, project, info.Start), brief)
	return brief, nil
}

func (d *Daemon) runTodayBriefing(ctx context.Context, profile todayBriefingProfile, info web.TodayInfo) (web.TodayBriefing, error) {
	var empty web.TodayBriefing
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	binary, err := d.agentLookup(profile.Binary)
	if err != nil || binary == "" {
		return empty, web.ErrTodayBriefingUnavailable
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return empty, err
	}
	dir, err := os.MkdirTemp("", "kontora-today-")
	if err != nil {
		return empty, err
	}
	defer os.RemoveAll(dir)

	// Both cwd and HOME are private and disposable. Carry no agent, daemon,
	// auth-helper, proxy, loader, or shell variables from general turns.
	env := append(slices.Clone(profile.Credentials), "HOME="+dir, "TMPDIR="+dir,
		"PATH="+process.PathWith("", process.CommonBinDirs()...))
	args := slices.Clone(profile.Args)
	if filepath.Base(profile.Binary) == config.AgentKindClaude {
		env = append(env, "CLAUDE_CONFIG_DIR="+dir, "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1")
		args = append(args, "--bare", "--print", "--output-format", "text", "--max-turns", "1",
			"--tools", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
			"--setting-sources", "", "--settings", `{"disableAllHooks":true}`,
			"--permission-mode", "dontAsk", "--disable-slash-commands", "--no-chrome", "--no-session-persistence")
	} else {
		env = append(env, "PI_CODING_AGENT_DIR="+dir, "PI_OFFLINE=1", "PI_SKIP_VERSION_CHECK=1", "PI_TELEMETRY=0")
		// --no-extensions also disables built-in MCP on newer Pi versions.
		// Pi 0.84.4 rejects the separate --no-mcp flag.
		args = append(args, "--print", "--mode", "text", "--no-session", "--no-tools",
			"--no-extensions", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files", "--no-approve", "--offline")
	}
	args = append(args, "--system-prompt", todayBriefingSystemPrompt)

	run := d.todayBrief.runner
	if run == nil {
		run = headless.DirectRunner
	}
	ctx, cancel := context.WithTimeout(ctx, profile.Timeout)
	defer cancel()
	stdout := &todayBriefingOutput{cancel: cancel}
	result, err := run(ctx, headless.Invocation{
		Binary: binary, Args: args, Dir: dir, Env: env, Timeout: profile.Timeout,
		Stdin: strings.NewReader(todayBriefingInput(info)), Stdout: stdout, Stderr: io.Discard,
	})
	if stdout.tooLarge {
		return empty, errTodayBriefingOutput
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err != nil || result.ExitCode != 0 {
		return empty, errTodayBriefingRun // Never include model text or runtime stderr in logs/errors.
	}
	return parseTodayBriefing(stdout.body.Bytes())
}

func todayBriefingInput(info web.TodayInfo) string {
	// Only fixed keys and server-computed counts cross the model boundary.
	// In particular: no project labels, IDs, filenames, titles, summaries,
	// failure messages, custom statuses, or user/page/assistant context.
	return fmt.Sprintf(`{"shipped":%d,"unmerged":%d,"questions":%d,"review":%d,"blocked":%d,"running":%d,"slots":%d,"queued":%d,"failed_runs":%d,"failed_automations":%d,"scheduled_tickets":%d,"scheduled_automations":%d,"stage_runs":%d,"automation_runs":%d,"automations_available":%t}`,
		info.Shipped, info.Unmerged, info.Questions, info.Review, info.Blocked,
		info.Running, info.Slots, info.Queued, info.FailedRuns, info.FailedAutomations,
		info.ScheduledTickets, info.ScheduledAutomations, info.StageRuns, info.AutomationRuns, info.AutomationsAvailable)
}

type todayBriefingOutput struct {
	body     bytes.Buffer
	cancel   context.CancelFunc
	tooLarge bool
}

func (b *todayBriefingOutput) Write(p []byte) (int, error) {
	if b.tooLarge || len(p) > todayBriefingMaxBody-b.body.Len() {
		b.tooLarge = true
		b.cancel()
		return 0, errTodayBriefingOutput
	}
	return b.body.Write(p)
}

func parseTodayBriefing(data []byte) (web.TodayBriefing, error) {
	var brief, empty web.TodayBriefing
	if len(data) > todayBriefingMaxBody || !utf8.Valid(data) || !json.Valid(data) {
		return empty, errTodayBriefingOutput
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, _ := dec.Token(); token != json.Delim('{') {
		return empty, errTodayBriefingOutput
	}
	seen := map[string]bool{}
	for dec.More() {
		token, _ := dec.Token() // Valid JSON object keys are strings.
		key, _ := token.(string)
		if seen[key] {
			return empty, errTodayBriefingOutput
		}
		seen[key] = true
		var dest any
		switch key {
		case "headline":
			dest = &brief.Headline
		case "lede":
			dest = &brief.Lede
		case "sections":
			dest = &brief.Sections
		default:
			return empty, errTodayBriefingOutput
		}
		if err := dec.Decode(dest); err != nil {
			return empty, errTodayBriefingOutput
		}
	}
	if !validTodayBriefingText(&brief.Headline, 140) || !validTodayBriefingText(&brief.Lede, 400) || len(brief.Sections) != 5 {
		return empty, errTodayBriefingOutput
	}
	for i := range brief.Sections {
		if !validTodayBriefingText(&brief.Sections[i], 300) {
			return empty, errTodayBriefingOutput
		}
	}
	return brief, nil
}

func validTodayBriefingText(text *string, maxRunes int) bool {
	*text = strings.TrimSpace(*text)
	return *text != "" && utf8.RuneCountInString(*text) <= maxRunes && !strings.ContainsFunc(*text, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	})
}
