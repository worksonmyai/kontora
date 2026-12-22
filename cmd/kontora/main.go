package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/charmbracelet/lipgloss"
	charmlog "github.com/charmbracelet/log"
	"github.com/mattn/go-isatty"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/cli/tui"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/daemon"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/web"
)

func defaultConfigPath() string {
	return config.DefaultConfigPath()
}

var version = "dev"

// searchDefaultMaxPerFile caps the matching lines one ticket contributes.
// Tickets carry long run summaries, so a broad query against an uncapped search
// buries the ticket list under one ticket's body. 0 lifts the cap.
const searchDefaultMaxPerFile = 5

var (
	helpBold  = lipgloss.NewStyle().Bold(true)
	helpFaint = lipgloss.NewStyle().Faint(true)
	helpCyan  = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
)

func renderUsage() string {
	width := 0
	for _, cmd := range cli.Commands {
		width = max(width, len(cmd.Name))
	}

	var b strings.Builder
	b.WriteString(helpBold.Render("Usage:") + " kontora <command>\n\n")
	for _, group := range cli.CommandGroups {
		b.WriteString(helpBold.Render(group+":") + "\n")
		for _, cmd := range cli.Commands {
			if cmd.Group != group {
				continue
			}
			// Pad before styling: the ANSI codes make the rendered string
			// longer than it looks, so a %-Ns on the styled value aligns
			// nothing.
			name := helpCyan.Render(fmt.Sprintf("%-*s", width, cmd.Name))
			fmt.Fprintf(&b, "  %s %s\n", name, helpFaint.Render(cmd.Desc))
		}
		b.WriteString("\n")
	}
	fmt.Fprintln(&b, "Help for most commands: kontora <command> -h")
	fmt.Fprintln(&b, "Built-in reference: kontora skills list")
	fmt.Fprintln(&b, "Getting started:", cli.GettingStartedURL)
	fmt.Fprintln(&b, "CLI reference:", cli.CLIReferenceURL)
	return b.String()
}

// handlers maps each verb to what runs it. Every key must be a name in
// cli.Commands, which is what generates the usage text and the completions;
// TestDispatchCoversCommandTable holds the two together.
var handlers = map[string]func(){
	"ls":                  cmdLs,
	"search":              cmdSearch,
	"new":                 cmdNew,
	"template":            cmdTemplate,
	"view":                cmdView,
	"edit":                cmdEdit,
	"update":              cmdUpdate,
	"delete":              cmdDelete,
	"init":                cmdInit,
	"run":                 cmdRun,
	"schedule":            cmdSchedule,
	"done":                func() { cmdAction("done") },
	"move":                cmdMove,
	"note":                cmdNote,
	"summary":             cmdSummary,
	"pause":               func() { cmdAction("pause") },
	"retry":               func() { cmdAction("retry") },
	"release":             cmdRelease,
	"workflow-restart":    cmdWorkflowRestart,
	"workflow-simulate":   cmdWorkflowSimulate,
	"skip":                cmdSkip,
	"set-stage":           cmdSetStage,
	"cancel":              func() { cmdAction("cancel") },
	"dep":                 func() { cmdRelation("dep") },
	"undep":               func() { cmdRelation("undep") },
	"link":                func() { cmdRelation("link") },
	"unlink":              func() { cmdRelation("unlink") },
	"archive":             cmdArchive,
	"ticket":              cmdTicket,
	"logs":                cmdLogs,
	"activity":            cmdActivity,
	"sessions":            cmdSessions,
	"changes":             cmdChanges,
	"stats":               cmdStats,
	"estimate-compaction": cmdEstimateCompaction,
	"phase-complete":      cmdPhaseComplete,
	"publish-review":      cmdPublishReview,
	"result":              cmdResult,
	"supervisor":          cmdSupervisor,
	"resource":            cmdResource,
	"wait":                cmdWait,
	"review":              func() { cmdPlannotator("review") },
	"annotate":            func() { cmdPlannotator("annotate") },
	"attach":              cmdAttach,
	"automation":          cmdAutomation,
	"artifact":            cmdArtifact,
	"plugin":              cmdPlugin,
	"start":               cmdStart,
	"setup":               cmdSetup,
	"doctor":              cmdDoctor,
	"config":              cmdConfig,
	"fmt":                 cmdFmt,
	"skills":              cmdSkills,
	"version":             cmdVersion,
	"completion":          cmdCompletion,
}

func main() {
	if version == "dev" {
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
			version = info.Main.Version
		}
	}
	configload.HostVersion = version
	if len(os.Args) < 2 {
		if isatty.IsTerminal(os.Stdout.Fd()) {
			cmdLs()
		} else {
			fmt.Fprint(os.Stderr, renderUsage())
			os.Exit(1)
		}
		return
	}

	switch os.Args[1] {
	case "help":
		args := os.Args[2:]
		if len(args) == 0 || len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
			fmt.Print(renderUsage())
			return
		}
		name := strings.Join(args, " ")
		if !cli.WriteCommandHelp(os.Stdout, name) {
			log.Fatalf("unknown command path %q", name)
		}
		return
	case "__complete-ticket-ids":
		completeTicketIDs(os.Stdin, os.Stdout)
		return
	case "-h", "--help":
		// An explicit request for help is not an error: it goes to stdout so it
		// can be piped, and exits 0 so a script does not read it as a failure.
		fmt.Print(renderUsage())
		return
	case "bot-tool":
		if err := cmdBotTool(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	case "assistant-gate":
		// Dispatched here rather than from the handlers table: the table is
		// what renderUsage and the shell completions are generated from, and a
		// verb only the assistant's own agent ever runs does not belong in
		// either. It is spawned by a claude PreToolUse hook, never typed.
		cmdAssistantGate()
		return
	case "pty-log-sink":
		// Only tmux pipe-pane calls this helper. It needs no config or daemon.
		if len(os.Args) != 3 && len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "usage: kontora pty-log-sink LOG_PATH [SCAN_PATH]")
			os.Exit(2)
		}
		if err := tmux.DrainPaneLog(os.Stdin, os.Args[2], os.Args[3:]...); err != nil {
			fmt.Fprintln(os.Stderr, "raw PTY log:", err)
			os.Exit(1)
		}
		return
	}

	run, ok := handlers[os.Args[1]]
	if !ok {
		fmt.Fprint(os.Stderr, renderUsage())
		os.Exit(1)
	}
	run()
}

// cmdFmt and cmdCompletion read stdin and print text. They touch neither the
// daemon nor a config file, so an exported KONTORA_URL must not stop a shell rc
// from running "kontora completion fish | source".
func cmdFmt() {
	parseArgs(newFlagSet("fmt"), os.Args[2:], 0)
	if err := cli.Fmt(os.Stdin, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

// cmdSkills prints the reference topics embedded in the binary. Like fmt, it
// reads no config and talks to no daemon, so it answers in remote mode and
// before `kontora setup`.
func cmdSkills() {
	if err := cli.Skills(os.Stdout, os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func cmdVersion() {
	parseArgs(newFlagSet("version"), os.Args[2:], 0)
	fmt.Printf("%s %s\n", helpBold.Render("kontora"), version)
}

func cmdStart() {
	fs := newFlagSet("start")
	configPath, ticketsDir := addStoreFlags(fs)
	address := fs.String("address", "", "web server listen address (overrides config)")
	port := fs.Int("port", 0, "web server port (overrides config)")
	pocketIDConfig := fs.String("pocket-id-config", "", cli.PocketIDConfigHelp)
	parseArgs(fs, os.Args[2:], 0)
	rejectInRemoteMode("start")
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "pocket-id-config" && !filepath.IsAbs(*pocketIDConfig) {
			log.Fatal("--pocket-id-config requires an absolute path")
		}
	})

	startup := loadConfigOrSetup(*configPath)
	ticketsDirNote := foldEnvOverConfig(startup.cfg, *configPath)

	// The daemon runs agents against whatever store it resolved, unattended and
	// for as long as it is up, so a stale exported variable pointing somewhere
	// else has to be visible at startup rather than found afterwards.
	if ticketsDirNote != "" && *ticketsDir == "" {
		fmt.Fprintf(os.Stderr, "%s\n", ticketsDirNote)
	}

	// The daemon applies this to the starting config and to every reload. The
	// flags never reach the config file, so a reload that only re-read the file
	// would drop them.
	override := func(c *config.Config) {
		c.SetTicketsDir(*ticketsDir)
		if *address != "" {
			c.Web.Host = *address
			c.Web.ListenHosts = nil
		}
		if *port != 0 {
			c.Web.Port = *port
		}
	}

	if err := runDaemon(startup, strings.TrimSpace(os.Getenv(config.ServerTokenEnvVar)), *pocketIDConfig, override); err != nil {
		log.Fatalf("daemon: %v", err)
	}
}

func runDaemon(startup startupConfig, webTokenOverride, pocketIDConfig string, override func(*config.Config)) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		stop()
	}()

	logger := slog.New(charmlog.NewWithOptions(os.Stderr, charmlog.Options{
		ReportTimestamp: true,
	}))
	d := daemon.New(startup.cfg,
		daemon.WithLogger(logger),
		daemon.WithLockPath(startup.cfg.DaemonLockPath()),
		daemon.WithConfigPath(startup.path),
		daemon.WithStartupConfigHash(startup.hash),
		daemon.WithLoadedPlugins(startup.plugins),
		daemon.WithConfigOverride(override),
		daemon.WithWebTokenOverride(webTokenOverride),
		daemon.WithPocketIDConfig(pocketIDConfig),
		daemon.WithVersion(version),
	)
	return d.Run(ctx)
}

func cmdWorkflowSimulate() {
	fs := newFlagSet("workflow-simulate")
	var opts cli.WorkflowSimulationOptions
	fs.StringVar(&opts.Recipe, "recipe", "", "built-in graph recipe name")
	fs.StringVar(&opts.Config, "config", "", "explicit config file path (requires --pipeline)")
	fs.StringVar(&opts.Pipeline, "pipeline", "", "graph pipeline name in --config")
	fs.StringVar(&opts.Scenario, "scenario", "", cli.WorkflowScenarioHelp)
	fs.StringVar(&opts.Ticket, "ticket", "", cli.WorkflowTicketHelp)
	fs.BoolVar(&opts.Preflight, "preflight", false, cli.WorkflowPreflightHelp)
	_ = fs.Parse(os.Args[2:])
	if fs.NArg() != 0 {
		log.Fatalf("unexpected argument %q: workflow-simulate takes no positional arguments", fs.Arg(0))
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "preflight" && strings.TrimSpace(f.Value.String()) == "" {
			log.Fatalf("--%s requires a value", f.Name)
		}
	})
	if err := cli.WorkflowSimulate(os.Stdout, opts); err != nil {
		log.Fatal(err)
	}
}

func cmdSetup() {
	fs := newFlagSet("setup")
	configPath := fs.String("config", "", "path to config file")
	recipe := fs.String("recipe", "", cli.SetupRecipeHelp)
	// Unlike every other command's --agent, this one is a boolean: setup has no
	// ticket to assign an agent to.
	agentMode := fs.Bool("agent", false, "print setup instructions for a coding agent instead of running the wizard")
	if err := fs.Parse(os.Args[2:]); err != nil {
		log.Fatalf("parsing flags: %v", err)
	}
	rejectInRemoteMode("setup")
	if fs.NArg() > 0 {
		log.Fatalf("unexpected argument %q: setup takes no positional arguments (--agent is a flag, not an agent name)", fs.Arg(0))
	}

	var configSet, agentSet, recipeSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "config":
			configSet = true
		case "agent":
			agentSet = true
		case "recipe":
			recipeSet = true
		}
	})
	if recipeSet {
		if agentSet || configSet {
			log.Fatal("--recipe cannot be combined with --agent or --config")
		}
		if err := cli.WriteSetupRecipe(*recipe, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}

	if !configSet {
		*configPath = defaultConfigPath()
	}
	if *agentMode {
		if err := cli.WriteAgentSetupPrompt(*configPath, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}

	// The wizard reads keys and paints over its output stream, so without a
	// terminal on both ends it does neither usefully. An existing config is
	// reported without the wizard, so the guard only applies when there is
	// nothing on disk yet. A stat error that is not "no such file" says the path
	// itself is unusable; report it instead of walking into the wizard.
	switch _, err := os.Stat(*configPath); {
	case err == nil:
		// RunSetup reports the existing file and returns.
	case errors.Is(err, os.ErrNotExist):
		if !interactiveTerminal() {
			log.Fatalf("kontora setup needs an interactive terminal.\nRun \"kontora setup --agent\" to print setup instructions for a coding agent instead.")
		}
	default:
		log.Fatalf("setup: %v", err)
	}

	if err := cli.InitConfig(*configPath, os.Stdout); err != nil {
		if errors.Is(err, cli.ErrCancelled) {
			return
		}
		log.Fatalf("setup: %v", err)
	}
}

// interactiveTerminal reports whether both ends of the wizard's I/O are a
// terminal.
func interactiveTerminal() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stdout.Fd())
}

func cmdInit() {
	fs := newFlagSet("init")
	configPath, ticketsDir := addStoreFlags(fs)
	pipeline := fs.String("pipeline", "", "pipeline name, or \"none\" for a standalone ticket (required for remote ordinary tickets)")
	repoPath := fs.String("path", "", "repository path (required on the daemon host for all remote tickets)")
	agent := fs.String("agent", "", "agent name, or \"none\" to skip the project default")
	stage := fs.String("stage", "", "starting pipeline stage in local mode (defaults to the pipeline's first stage)")
	status := fs.String("status", "", "initial status, open or todo")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])

	if taskID == "" {
		log.Fatal("ticket ID is required: kontora init TICKET_ID")
	}

	// Remote ordinary tickets need explicit settings because HTTP has no TUI pickers.
	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		if flagProvided(fs, "stage") {
			log.Fatal("remote init does not support --stage")
		}
		id, resolveErr := rc.ResolveID(taskID)
		if *pipeline == "" || *repoPath == "" {
			if resolveErr != nil {
				log.Fatal("remote init requires --pipeline and --path for ordinary tickets")
			}
			t, err := rc.GetTicket(id)
			if err != nil || t.Kind != "epic" {
				log.Fatal("remote init requires --pipeline and --path for ordinary tickets")
			}
		}
		if resolveErr != nil {
			log.Fatal(resolveErr)
		}
		if err := rc.Init(id, web.InitTicketRequest{
			Pipeline: *pipeline,
			Path:     *repoPath,
			Agent:    *agent,
			Status:   *status,
		}); err != nil {
			log.Fatal(err)
		}
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)

	opts := cli.EnableOpts{Pipeline: *pipeline, Path: *repoPath, Agent: *agent, Stage: *stage, Status: *status}
	if err := cli.Enable(cfg, taskID, opts, os.Stdout); err != nil {
		if errors.Is(err, cli.ErrCancelled) {
			return
		}
		log.Fatal(err)
	}
}

func flagProvided(fs *flag.FlagSet, name string) bool {
	provided := false
	fs.Visit(func(f *flag.Flag) {
		provided = provided || f.Name == name
	})
	return provided
}

func cmdLs() {
	var args []string
	if len(os.Args) >= 2 && os.Args[1] == "ls" {
		args = os.Args[2:]
	}

	fs := newFlagSet("ls")
	configPath, ticketsDir := addStoreFlags(fs)
	closed := fs.Bool("closed", false, "show done/cancelled tickets")
	archived := fs.Bool("archived", false, "show archived tickets")
	static := fs.Bool("static", false, "print static table instead of interactive TUI")
	openTUI := fs.Bool("tui", false, "open the interactive board, including in remote mode (requires a terminal and no filters)")
	status := fs.String("status", "", "only show tickets in this status")
	project := fs.String("project", "", "only show tickets for this configured project")
	repoPath := fs.String("path", "", "only show tickets for this repository path")
	ready := fs.Bool("ready", false, "only show todo tickets whose dependencies are all closed")
	blocked := fs.Bool("blocked", false, "only show todo tickets waiting on a dependency")
	attention := fs.Bool("attention", false, "show tickets in human_review or with a live question (requires daemon)")
	limit := fs.Int("limit", 0, "print at most N tickets")
	asJSON := fs.Bool("json", false, "print JSON instead of a table")
	var fields listFieldFlags
	fields.add(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	parseArgs(fs, args, 0)

	opts := cli.ListOpts{
		Status:       *status,
		Project:      *project,
		Path:         *repoPath,
		Ready:        *ready,
		Blocked:      *blocked,
		Attention:    *attention,
		ShowClosed:   *closed,
		ShowArchived: *archived,
		Limit:        *limit,
		JSON:         *asJSON,
	}
	var explicitFlags []string
	fs.Visit(func(f *flag.Flag) { explicitFlags = append(explicitFlags, f.Name) })
	if err := opts.Validate(explicitFlags...); err != nil {
		log.Fatal(err)
	}

	rc := remoteClient(*urlFlag, *tokenFlag)
	withFields := fields.query.Active() || len(fields.values) != 0
	query := *static || *closed || *archived || opts.Filtering() || withFields
	stage := os.Getenv(config.TicketEnvVar) != ""
	if *openTUI {
		switch {
		case query:
			log.Fatal("--tui cannot be combined with --static, --json or list filters")
		case stage || os.Getenv(cli.AssistantThreadEnv) != "":
			log.Fatal("--tui is not available to stage agents or the Assistant")
		case !interactiveTerminal():
			log.Fatal("--tui requires an interactive terminal")
		case rc != nil:
			if err := tui.RunRemote(rc); err != nil {
				log.Fatal(err)
			}
			return
		}
	}
	if withFields {
		rc = fieldClient(rc, *configPath, *ticketsDir)
		var err error
		opts.FieldQuery, err = fields.resolve(rc)
		if err != nil {
			log.Fatal(err)
		}
	}
	if rc == nil && opts.Attention {
		rc = mustLocalClient(mustLoadStoreConfig(*configPath, *ticketsDir))
	}
	if rc != nil {
		if opts.Project != "" {
			cfg, err := rc.Config()
			if err != nil {
				log.Fatal(err)
			}
			if !slices.ContainsFunc(cfg.Projects, func(project web.ProjectInfo) bool { return project.Name == opts.Project }) {
				log.Fatalf("unknown project %q", opts.Project)
			}
		}
		if err := printRemoteList(os.Stdout, rc, opts); err != nil {
			log.Fatal(err)
		}
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)

	if !query && !stage && isatty.IsTerminal(os.Stdout.Fd()) {
		if err := tui.Run(cfg); err != nil {
			log.Fatal(err)
		}
		return
	}

	if err := cli.List(cfg, os.Stdout, opts); err != nil {
		log.Fatal(err)
	}
}

func cmdNew() {
	fs := newFlagSet("new")
	configPath, ticketsDir := addStoreFlags(fs)
	templateID := fs.String("template", "", "create from this template through the daemon; the template renders the title")
	var templateInputs templateInputFlags
	templateInputs.add(fs, "template input as ID=VALUE (repeatable)", "template text input from a local file as ID=PATH (repeatable)")
	repoPath := fs.String("path", "", "repository path (defaults to the parent epic's path, otherwise current git root; required in remote mode)")
	pipeline := fs.String("pipeline", "", "pipeline name, or \"none\" to skip the project default")
	agent := fs.String("agent", "", "agent name, or \"none\" to skip the project default")
	branch := fs.String("branch", "", "work branch name (defaults to <branch_prefix>/<title-slug>-<id>, or <branch_prefix>/<id> when branch_naming.mode is off)")
	baseBranch := fs.String("base-branch", "", "branch the work branch starts from (defaults to the repo default branch)")
	status := fs.String("status", "", "initial status, open or todo")
	kind := fs.String("kind", "", "\"epic\" for a ticket that groups others through their parent")
	parent := fs.String("parent", "", "id of the epic to file this ticket under")
	at := nonEmptyStringFlag(fs, "at", "schedule pickup for an instant, e.g. 2099-09-01T09:00:00+02:00 or \"2099-09-01 09:00\"")
	after := nonEmptyStringFlag(fs, "after", "schedule pickup this long from now, e.g. 90m, 24h, 3d, 2w")
	notify := fs.String("notify", "", "comma-separated notification statuses (omit for project/global defaults; \"\" or \"none\" stores persistent Off as notify: [])")
	notifyChannels := fs.String("notify-channels", "", "comma-separated notification channels, or \"none\" to disable delivery")
	descriptionFile := fs.String("description-file", "", "read the ticket description from a file ('-' for stdin)")
	quiet := fs.Bool("quiet", false, "print only the new ticket ID")
	fields := addFieldValues(fs, false)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	if err := fs.Parse(os.Args[2:]); err != nil {
		log.Fatalf("parsing flags: %v", err)
	}

	var notifyList, notifyChannelList []string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "notify":
			notifyList = cli.ParseNotifyList(*notify)
			if len(notifyList) == 1 && notifyList[0] == "none" {
				notifyList = []string{}
			}
		case "notify-channels":
			notifyChannelList = cli.ParseNotifyList(*notifyChannels)
		}
	})

	if word := flagAfterText(fs, fs.Args()); word != "" {
		log.Fatalf("%s comes after the title: put flags before the title (kontora new [flags] TITLE), or quote a title that contains it", word)
	}
	title := strings.Join(fs.Args(), " ")
	if *templateID != "" {
		validateNewTemplate(fs, title, *status)
		client := remoteClient(*urlFlag, *tokenFlag)
		var patch web.TicketFieldPatch
		if len(fields) != 0 {
			client = fieldClient(client, *configPath, *ticketsDir)
			var err error
			patch, err = fields.patch(client, nil)
			if err != nil {
				log.Fatal(err)
			}
		} else if client == nil {
			client = mustLocalClient(mustLoadStoreConfig(*configPath, *ticketsDir))
		}
		info, err := client.Config()
		if err != nil {
			log.Fatal(err)
		}
		req, files := templateRequest(client, info, remoteModeSelected(*urlFlag), *templateID, *repoPath, *status, *agent, *parent, templateInputs.values)
		req.Fields, req.SchemaRevision = patch.Set, patch.SchemaRevision
		printNewTicket(createFromTemplate(client, req, files, *quiet), *quiet)
		return
	}
	if len(templateInputs.values) > 0 {
		log.Fatal("--input, --input-file and --file need --template")
	}
	if title == "" {
		log.Fatal("title is required: kontora new [flags] TITLE")
	}

	scheduledAt, err := cli.ResolveSchedule(*at, *after, time.Now())
	if err != nil {
		log.Fatal(err)
	}
	if scheduledAt != "" && *status != "" && *status != "open" {
		log.Fatalf("a scheduled ticket is created open, so --status %s contradicts --at/--after", *status)
	}

	var body string
	if *descriptionFile != "" {
		body, err = cli.ReadDescription(*descriptionFile, os.Stdin)
		if err != nil {
			log.Fatal(err)
		}
	}

	rc := remoteClient(*urlFlag, *tokenFlag)
	path := newTicketPath(*repoPath, *parent, rc != nil)
	if rc != nil || len(fields) != 0 {
		req := web.CreateTicketRequest{
			Title:          title,
			Path:           path,
			Pipeline:       *pipeline,
			Agent:          *agent,
			Status:         *status,
			Body:           body,
			Branch:         *branch,
			BaseBranch:     *baseBranch,
			ScheduledAt:    scheduledAt,
			Kind:           *kind,
			Parent:         *parent,
			Notify:         notifyList,
			NotifyChannels: notifyChannelList,
		}
		var info web.TicketInfo
		if len(fields) != 0 {
			rc = fieldClient(rc, *configPath, *ticketsDir)
			// Local new inherits the epic's path, but the create API requires it up front.
			if req.Path == "" {
				req.Parent = mustResolveRemote(rc, req.Parent)
				epic, err := rc.GetTicket(req.Parent)
				if err != nil {
					log.Fatal(err)
				}
				if epic.Path == "" {
					log.Fatalf("parent %s has no repository path; --path is required", req.Parent)
				}
				req.Path = epic.Path
			}
			patch, patchErr := fields.patch(rc, nil)
			if patchErr != nil {
				log.Fatal(patchErr)
			}
			req.Fields, req.SchemaRevision = patch.Set, patch.SchemaRevision
			info, err = rc.CreateTicketWithFields(context.Background(), req)
		} else {
			info, err = rc.CreateTicket(req)
		}
		if err != nil {
			log.Fatal(err)
		}
		printNewTicket(info.ID, *quiet)
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)

	// cli.New writes the whole ticket in one file write, so a ticket created
	// with --status open is never visible as todo for a watching daemon to
	// claim.
	id, err := cli.New(cfg, cli.NewOpts{
		Path:           path,
		Pipeline:       *pipeline,
		Agent:          *agent,
		Status:         *status,
		Title:          title,
		Body:           body,
		Branch:         *branch,
		BaseBranch:     *baseBranch,
		ScheduledAt:    scheduledAt,
		Kind:           *kind,
		Parent:         *parent,
		Notify:         notifyList,
		NotifyChannels: notifyChannelList,
		NoEdit:         true,
	})
	if err != nil {
		log.Fatal(err)
	}
	printNewTicket(id, *quiet)
}

func validateNewTemplate(fs *flag.FlagSet, title, status string) {
	var conflicts []string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "pipeline", "branch", "base-branch", "kind", "at", "after", "notify", "notify-channels", "description-file":
			conflicts = append(conflicts, "--"+f.Name)
		}
	})
	if title != "" {
		conflicts = append([]string{"a title"}, conflicts...)
	}
	if len(conflicts) > 0 {
		log.Fatalf("--template renders the title and decides the workflow and checkout; remove %s", strings.Join(conflicts, ", "))
	}
	if status != "" && status != "open" && status != "todo" {
		log.Fatalf("status must be open or todo, got %q", status)
	}
}

func newTicketPath(path, parent string, remote bool) string {
	switch {
	case remote && path == "":
		log.Fatal("remote new requires --path (a path on the daemon host)")
	case path == "" && parent == "":
		var err error
		path, err = cli.GitRoot()
		if err != nil {
			log.Fatal(err)
		}
	}
	return path
}

// printNewTicket acknowledges a creation. --quiet prints the bare id, which is
// what a script reads back to address the ticket it just made.
func printNewTicket(id string, quiet bool) {
	if quiet {
		fmt.Println(id)
		return
	}
	fmt.Printf("%s %s\n", helpCyan.Render(id), helpFaint.Render("created"))
}

func cmdView() {
	fs := newFlagSet("view")
	configPath, ticketsDir := addStoreFlags(fs)
	bodyOnly := fs.Bool("body", false, "print only the ticket body")
	notesOnly := fs.Bool("notes", false, "print the Notes section and all later sections")
	last := fs.Int("last", 0, "print the last N notes and all later sections")
	jsonOutput := fs.Bool("json", false, "print ticket details as JSON")
	fields := fs.Bool("fields", false, "print only typed fields and revisions (requires daemon)")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	lastSet := flagProvided(fs, "last")
	validateViewFlags(*bodyOnly, *notesOnly, *jsonOutput, lastSet, *last)
	if taskID == "" {
		log.Fatal("ticket ID is required: kontora view TICKET_ID")
	}

	if *fields {
		if *bodyOnly || *notesOnly || lastSet {
			log.Fatal("--fields cannot be combined with --body, --notes, or --last")
		}
		rc := fieldClient(remoteClient(*urlFlag, *tokenFlag), *configPath, *ticketsDir)
		state, err := rc.GetTicketFields(context.Background(), mustResolveRemote(rc, taskID))
		if err != nil {
			log.Fatal(err)
		}
		if err := cli.ViewFields(os.Stdout, state, *jsonOutput); err != nil {
			log.Fatal(err)
		}
		return
	}
	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		info, err := rc.GetTicket(mustResolveRemote(rc, taskID))
		if err != nil {
			log.Fatal(err)
		}
		if *jsonOutput {
			if err := json.NewEncoder(os.Stdout).Encode(info); err != nil {
				log.Fatal(err)
			}
			return
		}
		// --body is never paged: it must stay byte-identical to what
		// `update --body-file` writes back.
		if *bodyOnly {
			fmt.Print(info.Body)
			return
		}
		if lastSet {
			fmt.Print(ticket.NotesTail(info.Body, *last))
			return
		}
		if *notesOnly {
			if info.DescriptionTail != nil {
				fmt.Print(*info.DescriptionTail)
			}
			return
		}
		err = cli.Page(cli.PagerCommand(""), func(w io.Writer) error {
			printRemoteTicket(w, info)
			return nil
		})
		if err != nil {
			log.Fatal(err)
		}
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)

	if *jsonOutput {
		if err := cli.ViewJSON(cfg, taskID, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *bodyOnly {
		if err := cli.ViewBody(cfg, taskID, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *notesOnly || lastSet {
		if err := cli.ViewNotes(cfg, taskID, *last, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	err := cli.Page(cli.PagerCommand(cfg.Pager), func(w io.Writer) error {
		return cli.View(cfg, taskID, w)
	})
	if err != nil {
		log.Fatal(err)
	}
}

func validateViewFlags(bodyOnly, notesOnly, jsonOutput, lastSet bool, last int) {
	if bodyOnly && (notesOnly || lastSet) {
		log.Fatal("usage: --body cannot be combined with --notes or --last")
	}
	if jsonOutput && (bodyOnly || notesOnly || lastSet) {
		log.Fatal("usage: --json cannot be combined with --body, --notes, or --last")
	}
	if lastSet && last <= 0 {
		log.Fatal("usage: --last must be a positive integer")
	}
}

func cmdEdit() {
	fs := newFlagSet("edit")
	configPath, ticketsDir := addStoreFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	rejectInRemoteMode("edit")
	if taskID == "" {
		log.Fatal("ticket ID is required: kontora edit TICKET_ID")
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)

	if err := cli.Edit(cfg.TicketsDir, cfg.Editor, taskID); err != nil {
		log.Fatal(err)
	}
}

func cmdUpdate() {
	fs := newFlagSet("update")
	configPath, ticketsDir := addStoreFlags(fs)
	bodyFile := fs.String("body-file", "", "read the full ticket body from a file ('-' for stdin)")
	descriptionFile := fs.String("description-file", "", "read the title and description from a file without replacing notes ('-' for stdin)")
	expectedBodyHash := fs.String("expected-body-hash", "", "require the SHA-256 body_hash from ticket detail before replacing the body")
	fields := addFieldValues(fs, false)
	var unset []string
	fs.Func("unset-field", "clear INSTANCE/NAME (repeatable; requires daemon)", func(key string) error {
		unset = append(unset, key)
		return nil
	})
	fieldRevision := nonEmptyStringFlag(fs, "expected-field-revision", "require field_revision from view --fields")
	schemaRevision := nonEmptyStringFlag(fs, "expected-schema-revision", "require schema_revision from view --fields")
	pipeline := fs.String("pipeline", "", "set pipeline (pass \"\" or \"none\" to clear)")
	repoPath := fs.String("path", "", "set repository path")
	agent := fs.String("agent", "", "set agent override (pass \"\" or \"none\" to clear)")
	branch := fs.String("branch", "", "set branch (pass \"\" to clear)")
	baseBranch := fs.String("base-branch", "", "set base branch (pass \"\" to clear)")
	notify := fs.String("notify", "", "set comma-separated notification statuses (\"\" or \"none\" stores persistent Off as notify: [])")
	notifyChannels := fs.String("notify-channels", "", "set comma-separated notification channels (pass \"\" to clear, or \"none\" to disable delivery)")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])

	if taskID == "" {
		log.Fatal("ticket ID is required: kontora update TICKET_ID [flags]")
	}

	// Track which flags were actually passed so an explicit empty value (e.g.
	// --agent "") clears the field, distinct from a flag that was omitted.
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	if (*fieldRevision == "") != (*schemaRevision == "") {
		log.Fatal("provide --expected-field-revision and --expected-schema-revision together")
	}
	if len(fields)+len(unset) != 0 {
		// Separate endpoints cannot commit prose/settings and typed fields atomically.
		for _, name := range []string{"body-file", "description-file", "expected-body-hash", "pipeline", "path", "agent", "branch", "base-branch", "notify", "notify-channels"} {
			if set[name] {
				log.Fatalf("ticket field edits cannot be combined with --%s", name)
			}
		}
		rc := fieldClient(remoteClient(*urlFlag, *tokenFlag), *configPath, *ticketsDir)
		id := mustResolveRemote(rc, taskID)
		if err := updateTicketFields(rc, id, fields, unset, *fieldRevision, *schemaRevision); err != nil {
			log.Fatal(err)
		}
		confirm(id, "updated")
		return
	}
	if *fieldRevision != "" {
		log.Fatal("expected field revisions require --field or --unset-field")
	}
	req, err := readUpdateProse(set, *bodyFile, *descriptionFile, *expectedBodyHash)
	if err != nil {
		log.Fatal(err)
	}
	if set["pipeline"] {
		req.Pipeline = pipeline
	}
	if set["path"] {
		req.Path = repoPath
	}
	if set["agent"] {
		req.Agent = agent
	}
	if set["branch"] {
		req.Branch = branch
	}
	if set["base-branch"] {
		req.BaseBranch = baseBranch
	}

	if set["notify"] {
		req.Notify = cli.ParseNotifyList(*notify)
		if len(req.Notify) == 1 && req.Notify[0] == "none" {
			req.Notify = []string{}
		}
	}
	if set["notify-channels"] {
		req.NotifyChannels = cli.ParseNotifyList(*notifyChannels)
	}

	if !hasTicketUpdate(req) {
		log.Fatal("nothing to update: pass at least one of --description-file, --body-file, --pipeline, --path, --agent, --branch, --base-branch, --notify, --notify-channels, --field, --unset-field")
	}

	var result web.TicketBodyReplacement
	switch rc := remoteClient(*urlFlag, *tokenFlag); {
	case rc != nil:
		result, err = cli.UpdateThroughDaemon(rc, mustResolveRemote(rc, taskID), req, *expectedBodyHash)
	case req.Pipeline != nil || req.Body != nil || req.Description != nil:
		result, err = cli.UpdateSelectedTicket(*configPath, *ticketsDir, taskID, req, *expectedBodyHash)
	default:
		result.ID, err = cli.UpdateLocalTicket(mustLoadStoreConfig(*configPath, *ticketsDir), taskID, req)
	}
	if err != nil {
		log.Fatal(err)
	}
	if set["expected-body-hash"] {
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			log.Fatal(err)
		}
		return
	}
	confirm(result.ID, "updated")
}

func hasTicketUpdate(req web.UpdateTicketRequest) bool {
	return req.Body != nil || req.Description != nil || req.Pipeline != nil || req.Path != nil ||
		req.Agent != nil || req.Branch != nil || req.BaseBranch != nil || req.Notify != nil || req.NotifyChannels != nil
}

func readUpdateProse(set map[string]bool, bodyFile, descriptionFile, expectedHash string) (web.UpdateTicketRequest, error) {
	var req web.UpdateTicketRequest
	if set["description-file"] && set["body-file"] {
		return req, errors.New("--description-file cannot be combined with --body-file")
	}
	if set["expected-body-hash"] {
		if !set["body-file"] {
			return req, errors.New("--expected-body-hash requires --body-file")
		}
		if !ticket.ValidBodyHash(expectedHash) {
			return req, errors.New("--expected-body-hash must be a lowercase SHA-256 digest (64 hex characters)")
		}
		for _, flag := range []string{"pipeline", "path", "agent", "branch", "base-branch", "notify", "notify-channels"} {
			if set[flag] {
				return req, errors.New("guarded body replacement cannot be combined with frontmatter updates")
			}
		}
	}
	if set["body-file"] {
		body, err := readBodyFile(bodyFile)
		if err != nil {
			return req, err
		}
		req.Body = &body
	}
	if set["description-file"] {
		description, err := readBodyFile(descriptionFile)
		if err != nil {
			return req, fmt.Errorf("--description-file: %w", err)
		}
		req.Description = &description
	}
	return req, req.ValidateDescription()
}

func readBodyFile(path string) (string, error) {
	if path == "-" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("reading body from stdin: %w", err)
		}
		return string(data), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading body file: %w", err)
	}
	return string(data), nil
}

func cmdDelete() {
	fs := newFlagSet("delete")
	configPath, ticketsDir := addStoreFlags(fs)
	force := fs.Bool("f", false, "confirm deletion (required)")
	yes := fs.Bool("yes", false, "confirm deletion (required)")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])

	if taskID == "" {
		log.Fatal("ticket ID is required: kontora delete TICKET_ID -f")
	}

	if !*force && !*yes {
		log.Fatal("refusing to delete without confirmation: pass -f or --yes")
	}

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		if err := rc.DeleteTicket(id); err != nil {
			log.Fatal(err)
		}
		confirm(id, "deleted")
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	id := mustResolveLocal(cfg, taskID)

	if err := cli.Delete(cfg, id); err != nil {
		log.Fatal(err)
	}
	confirm(id, "deleted")
}

func cmdRun() {
	fs := newFlagSet("run")
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	if taskID == "" {
		log.Fatal("ticket ID is required: kontora run TICKET_ID")
	}

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		info, err := rc.Run(id)
		if err != nil {
			log.Fatal(err)
		}
		confirm(id, runOutcome(info.Blockers))
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	id := mustResolveLocal(cfg, taskID)

	blockers, err := cli.Run(cfg, id)
	if err != nil {
		log.Fatal(err)
	}
	confirm(id, runOutcome(blockers))
}

// runOutcome says what actually happened to a ticket `run` moved to todo. It is
// only queued when nothing holds it back; otherwise the daemon will not pick it
// up until its dependencies close.
func runOutcome(blockers []string) string {
	if len(blockers) == 0 {
		return "queued"
	}
	return "blocked by " + strings.Join(blockers, ", ")
}

// cmdSchedule sets or clears a ticket's pickup time. --after is resolved to an
// instant here, so the delay is measured from when the command was typed.
func cmdSchedule() {
	fs := newFlagSet("schedule")
	configPath, ticketsDir := addStoreFlags(fs)
	at := nonEmptyStringFlag(fs, "at", "pickup time as an instant, e.g. 2099-09-01T09:00:00+02:00 or \"2099-09-01 09:00\"")
	after := nonEmptyStringFlag(fs, "after", "pickup time this long from now, e.g. 90m, 24h, 3d, 2w")
	clearFlag := fs.Bool("clear", false, "remove the schedule and leave the ticket open")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	if taskID == "" {
		log.Fatal("ticket ID is required: kontora schedule TICKET_ID --at TIME | --after DURATION | --clear")
	}
	rejectSelfMove("schedule", taskID)

	scheduledAt, err := cli.ResolveSchedule(*at, *after, time.Now())
	if err != nil {
		log.Fatal(err)
	}
	switch {
	case *clearFlag && scheduledAt != "":
		log.Fatal("--clear removes the schedule, so it cannot be combined with --at or --after")
	case !*clearFlag && scheduledAt == "":
		log.Fatal("one of --at, --after or --clear is required: kontora schedule TICKET_ID --after 24h")
	}

	req := web.ScheduleTicketRequest{ScheduledAt: scheduledAt, Clear: *clearFlag}
	outcome := "scheduled for " + cli.FormatSchedule(scheduledAt)
	if *clearFlag {
		outcome = "schedule cleared"
	}

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		if err := rc.Schedule(id, req); err != nil {
			log.Fatal(err)
		}
		confirm(id, outcome)
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	id := mustResolveLocal(cfg, taskID)

	if err := cli.Schedule(cfg, id, req); err != nil {
		log.Fatal(err)
	}
	confirm(id, outcome)
}

func nonEmptyStringFlag(fs *flag.FlagSet, name, usage string) *string {
	var value string
	fs.Func(name, usage, func(raw string) error {
		if raw == "" {
			return fmt.Errorf("--%s cannot be empty", name)
		}
		value = raw
		return nil
	})
	return &value
}

func cmdNote() {
	fs := newFlagSet("note")
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	authorFlag := fs.String("author", "", "name to sign the note with (default: $KONTORA_AGENT, else the config's author)")
	replyTo := fs.String("reply-to", "", "id of the note this replies to")
	if err := fs.Parse(os.Args[2:]); err != nil {
		log.Fatalf("parsing flags: %v", err)
	}

	if fs.NArg() < 1 {
		log.Fatal("ticket ID is required: kontora note TICKET_ID [TEXT]")
	}
	if word := flagAfterText(fs, fs.Args()[1:]); word != "" {
		log.Fatalf("%s comes after the ticket ID: put flags before it (kontora note [flags] TICKET_ID [TEXT]), or pass the text on stdin", word)
	}
	taskID := fs.Arg(0)

	var text string
	if fs.NArg() >= 2 {
		text = strings.Join(fs.Args()[1:], " ")
	} else {
		fi, err := os.Stdin.Stat()
		if err != nil {
			log.Fatalf("stat stdin: %v", err)
		}
		if fi.Mode()&os.ModeCharDevice != 0 {
			log.Fatal("note text is required: kontora note TICKET_ID TEXT or kontora note TICKET_ID < /absolute/path/note.md")
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			log.Fatalf("reading stdin: %v", err)
		}
		text = strings.TrimRight(string(data), "\n")
	}

	if text == "" {
		log.Fatal("note text is required (as argument or via stdin)")
	}

	// A blank author reaching the daemon means "sign as the config says", which
	// is the same fallback the local path takes below.
	author := cmp.Or(*authorFlag, os.Getenv(config.AgentEnvVar))

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		if err := rc.Note(id, text, author, *replyTo); err != nil {
			log.Fatal(err)
		}
		confirm(id, "note added")
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	id := mustResolveLocal(cfg, taskID)

	if err := cli.Note(cfg.TicketsDir, id, text, cli.NoteOptions{
		Author:  cmp.Or(author, cfg.Author),
		ReplyTo: *replyTo,
	}); err != nil {
		log.Fatal(err)
	}
	confirm(id, "note added")
}

func cmdSummary() {
	fs := newFlagSet("summary")
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	if err := fs.Parse(os.Args[2:]); err != nil {
		log.Fatalf("parsing flags: %v", err)
	}

	if fs.NArg() < 1 {
		log.Fatal("ticket ID is required: kontora summary TICKET_ID [TEXT]")
	}
	if word := flagAfterText(fs, fs.Args()[1:]); word != "" {
		log.Fatalf("%s comes after the ticket ID: put flags before it (kontora summary [flags] TICKET_ID [TEXT]), or pass the text on stdin", word)
	}
	taskID := fs.Arg(0)

	var text string
	if fs.NArg() >= 2 {
		text = strings.Join(fs.Args()[1:], " ")
	} else {
		fi, err := os.Stdin.Stat()
		if err != nil {
			log.Fatalf("stat stdin: %v", err)
		}
		if fi.Mode()&os.ModeCharDevice != 0 {
			log.Fatal("summary text is required: kontora summary TICKET_ID TEXT or kontora summary TICKET_ID < /absolute/path/summary.txt")
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			log.Fatalf("reading stdin: %v", err)
		}
		text = strings.TrimRight(string(data), "\n")
	}

	if text == "" {
		log.Fatal("summary text is required (as argument or via stdin)")
	}

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		if err := rc.Summary(id, text); err != nil {
			log.Fatal(err)
		}
		confirm(id, "summary set")
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	id := mustResolveLocal(cfg, taskID)

	if err := cli.Summary(cfg.TicketsDir, id, text); err != nil {
		log.Fatal(err)
	}
	confirm(id, "summary set")
}

func cmdAction(action string) {
	fs := newFlagSet(action)
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	if taskID == "" {
		log.Fatalf("ticket ID is required: kontora %s TICKET_ID", action)
	}
	rejectSelfMove(action, taskID)

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		var err error
		switch action {
		case "pause":
			err = rc.Pause(id)
		case "retry":
			err = rc.Retry(id)
		case "cancel":
			err = rc.Cancel(id)
		case "done":
			err = rc.Done(id)
		}
		if err != nil {
			log.Fatal(err)
		}
		confirm(id, actionPastTense[action])
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	id := mustResolveLocal(cfg, taskID)

	var err error
	switch action {
	case "pause":
		err = cli.Pause(cfg, id)
	case "retry":
		err = cli.Retry(cfg, id)
	case "cancel":
		err = cli.Cancel(cfg, id)
	case "done":
		err = cli.Done(cfg, id)
	}
	if err != nil {
		log.Fatal(err)
	}
	confirm(id, actionPastTense[action])
}

// actionPastTense names what each verb did, for the confirmation line.
var actionPastTense = map[string]string{
	"pause":  "paused",
	"retry":  "retry accepted",
	"cancel": "cancelled",
	"done":   "done",
}

// relationPastTense names what each relation verb did, for the confirmation
// line. The line names the tickets on the other side of the edge as well, since
// the whole point of the verb is the pair.
var relationPastTense = map[string]string{
	"dep":    "now waits on",
	"undep":  "no longer waits on",
	"link":   "linked to",
	"unlink": "unlinked from",
}

// cmdRelation runs the four relation verbs. Both ends of the relation are
// resolved before the request goes out, so a prefix means the same thing in
// local and remote mode.
func cmdRelation(verb string) {
	fs := newFlagSet(verb)
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	args := parseArgs(fs, os.Args[2:], -1)

	single := verb == "dep" || verb == "undep"
	switch {
	case len(args) < 2:
		if single {
			log.Fatalf("two ticket IDs are required: kontora %s TICKET_ID DEPENDENCY_ID", verb)
		}
		log.Fatalf("two ticket IDs are required: kontora %s TICKET_ID TICKET_ID...", verb)
	case single && len(args) > 2:
		log.Fatalf("kontora %s relates exactly two tickets, got %d", verb, len(args))
	}
	taskID, related := args[0], args[1:]

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		resolved := make([]string, len(related))
		for i, r := range related {
			resolved[i] = mustResolveRemote(rc, r)
		}
		var err error
		switch verb {
		case "dep":
			err = rc.Dep(id, resolved[0])
		case "undep":
			err = rc.Undep(id, resolved[0])
		case "link":
			err = rc.Link(id, resolved)
		case "unlink":
			err = rc.Unlink(id, resolved)
		}
		if err != nil {
			log.Fatal(err)
		}
		confirm(id, relationPastTense[verb]+" "+strings.Join(resolved, ", "))
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)

	var (
		result app.RelationResult
		err    error
	)
	switch verb {
	case "dep":
		result, err = cli.Dep(cfg, taskID, related[0])
	case "undep":
		result, err = cli.Undep(cfg, taskID, related[0])
	case "link":
		result, err = cli.Link(cfg, taskID, related)
	case "unlink":
		result, err = cli.Unlink(cfg, taskID, related)
	}
	if err != nil {
		log.Fatal(err)
	}
	confirm(result.ID, relationPastTense[verb]+" "+strings.Join(result.Related, ", "))
}

// daemonClient returns the client for whichever daemon the command targets: the
// remote one when a URL is set, else the local one this config describes. It is
// used by the verbs that only the daemon can answer — it owns the queue, the
// worktrees, and the run records. It exits if the local board check fails.
func daemonClient(configPath, urlFlag, tokenFlag string) *remote.Client {
	return daemonClientWithConfig(urlFlag, tokenFlag, func() *config.Config { return mustLoadConfig(configPath) })
}

func daemonClientWithConfig(urlFlag, tokenFlag string, load func() *config.Config) *remote.Client {
	if rc := remoteClient(urlFlag, tokenFlag); rc != nil {
		return rc
	}
	return mustLocalClient(load())
}

func localClientForRunningState(configPath string) (*remote.Client, web.ConfigInfo, error) {
	cfg, err := configload.LoadDaemonConnection(configPath)
	if err != nil {
		return nil, web.ConfigInfo{}, fmt.Errorf("loading config: %w", err)
	}
	cfg.ApplyEnvOverrides()
	return cli.LocalClientWithConfig(cfg)
}

func mustLocalClient(cfg *config.Config) *remote.Client {
	rc, err := cli.LocalClient(cfg)
	if err != nil {
		log.Fatal(err)
	}
	return rc
}

func cmdWorkflowRestart() {
	fs := newFlagSet("workflow-restart")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	var from string
	fs.StringVar(&from, "from", "", "start the new execution at this node instead of entry")
	preview := fs.Bool("preview", false, "print the restart plan without applying it (requires --from)")
	taskID := parseTicketFlags(fs, os.Args[2:])
	if taskID == "" {
		log.Fatal("usage: kontora workflow-restart TICKET_ID")
	}
	from = strings.TrimSpace(from)
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "from" && from == "" {
			log.Fatal("--from requires a node ID")
		}
	})
	if *preview && from == "" {
		log.Fatal("--preview requires --from NODE")
	}
	rejectSelfMove("workflow-restart", taskID)
	// Resolve through the daemon in both modes. Never fall back to disk:
	// journals and outstanding reservations are not represented by the ticket.
	rc := daemonClient(*configPath, *urlFlag, *tokenFlag)
	id := mustResolveRemote(rc, taskID)
	if *preview {
		if err := cli.WorkflowRestartPreview(os.Stdout, rc, id, from); err != nil {
			log.Fatal(err)
		}
		return
	}
	if from != "" {
		message, err := cli.WorkflowRestartFrom(os.Stdout, rc, id, from)
		if err != nil {
			log.Fatal(err)
		}
		confirm(id, message)
		return
	}
	if err := rc.WorkflowRestart(id); err != nil {
		log.Fatal(err)
	}
	confirm(id, "workflow restarted")
}

func cmdStats() {
	fs := newFlagSet("stats")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	rng := fs.String("range", "90d", "window to report on: 1d, 1w, 30d, 90d or all")
	project := fs.String("project", "", "only count tickets for this configured project")
	pipeline := fs.String("pipeline", "", "only count tickets for this pipeline")
	asJSON := fs.Bool("json", false, "print the daemon response as JSON")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	parseArgs(fs, os.Args[2:], 0)

	rc := daemonClient(*configPath, *urlFlag, *tokenFlag)
	if *asJSON {
		printDaemonJSON(rc.StatsJSON(*rng, *project, *pipeline))
		return
	}
	info, err := rc.Stats(*rng, *project, *pipeline)
	if err != nil {
		log.Fatal(err)
	}
	if err := cli.PrintStats(info, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func printDaemonJSON(data json.RawMessage, err error) {
	if err != nil {
		log.Fatal(err)
	}
	if _, err := fmt.Fprintln(os.Stdout, string(data)); err != nil {
		log.Fatal(err)
	}
}

func cmdEstimateCompaction() {
	fs := newFlagSet("estimate-compaction")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	logsDirFlag := fs.String("logs-dir", "", "path to logs directory (overrides config logs_dir)")
	stage := fs.String("stage", "implement", "pipeline stage to analyze")
	thresholdsStr := fs.String("thresholds", "100000,125000,150000,200000,250000", "comma-separated token thresholds")
	top := fs.Int("top", 20, "number of top sessions to show")
	parseArgs(fs, os.Args[2:], 0)
	rejectInRemoteMode("estimate-compaction")

	thresholds, err := cli.ParseThresholds(*thresholdsStr)
	if err != nil {
		log.Fatalf("invalid --thresholds: %v", err)
	}

	logsDir := *logsDirFlag
	if logsDir == "" {
		cfg := mustLoadConfig(*configPath)
		logsDir = config.ExpandTilde(cfg.LogsDir)
	}

	report, err := cli.EstimateCompaction(logsDir, *stage, thresholds, *top)
	if err != nil {
		log.Fatal(err)
	}

	if err := cli.PrintCompactionEstimate(report, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

// cmdPhaseComplete is what a checkpointing agent calls at a phase boundary. It
// writes to the sidecar named by KONTORA_CHECKPOINT_FILE and nothing else, so
// it reads no config and talks to no daemon.
func cmdPhaseComplete() {
	fs := newFlagSet("phase-complete")
	completed := fs.String("completed", "", "the phase that just finished")
	next := fs.String("next", "", "the phase to begin next")
	if taskID := parseTicketFlags(fs, os.Args[2:]); taskID == "" {
		log.Fatal("ticket ID is required: kontora phase-complete TICKET_ID --completed TEXT --next TEXT")
	}

	if err := cli.PhaseComplete(os.Getenv(cli.CheckpointFileEnvVar), *completed, *next, time.Now(), os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func cmdWait() {
	fs := newFlagSet("wait")
	var opts cli.WaitOptions
	var checkSet bool
	fs.Func("check", "condition command (specify once; exclusive with --until)", func(command string) error {
		if checkSet {
			return errors.New("--check may be specified only once")
		}
		checkSet = true
		opts.Check = command
		return nil
	})
	fs.StringVar(&opts.Poll, "poll", "", "positive Go polling duration")
	fs.StringVar(&opts.Deadline, "deadline", "", "absolute RFC 3339 deadline")
	fs.StringVar(&opts.Until, "until", "", "absolute RFC 3339 timer time")
	fs.StringVar(&opts.Next, "next", "", "continuation instructions")
	fs.StringVar(&opts.Summary, "summary", "", "wait summary (default: concise timer/check summary)")
	if err := fs.Parse(os.Args[2:]); err != nil {
		log.Fatal(err)
	}
	if fs.NArg() != 0 {
		log.Fatal("wait takes no positional arguments; the invocation comes from the environment")
	}
	if checkSet == flagProvided(fs, "until") {
		log.Fatal("exactly one of --check and --until is required")
	}
	if checkSet && strings.TrimSpace(opts.Check) == "" {
		log.Fatal("--check must not be blank")
	}
	if !checkSet && strings.TrimSpace(opts.Until) == "" {
		log.Fatal("--until must not be blank")
	}
	if err := cli.ReportWait(opts, os.Stdout, os.Getenv); err != nil {
		log.Fatal(err)
	}
}

func cmdArtifact() {
	if len(os.Args) < 3 || os.Args[2] == "-h" || os.Args[2] == "--help" {
		cli.WriteCommandHelp(os.Stdout, "artifact")
		return
	}
	sub := os.Args[2]
	name := "artifact " + sub
	if _, ok := cli.LookupCommand(name); !ok {
		log.Fatalf("unknown artifact command %q", sub)
	}
	fs := newFlagSet(name)
	var opts cli.ArtifactOptions
	if sub != "list" {
		fs.StringVar(&opts.Dir, "dir", "", cli.ArtifactDirHelp)
	}
	if sub == "build" || sub == "check" {
		fs.StringVar(&opts.Runtime, "runtime", "auto", "Source runtime: auto, html or react (TSX default export)")
		fs.StringVar(&opts.Style, "style", "native", "Catalog style")
	}
	if sub == "build" {
		fs.StringVar(&opts.Title, "title", cmp.Or(os.Getenv(session.ArtifactTitleEnvVar), "Artifact"), "Document title")
	}
	maxArgs := 1
	if sub == "gallery" {
		maxArgs = 0
	}
	args := parseArgs(fs, os.Args[3:], maxArgs)
	if err := cli.Artifact(sub, args, opts, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

// cmdPublishReview only stages paths for the current launch. It needs no
// ticket resolution, daemon access or operator credentials.
func cmdPublishReview() {
	fs := newFlagSet("publish-review")
	var stage session.ReviewStage
	markdown := fs.String("markdown", "", "worktree-relative Markdown report path")
	fs.Func("image", "worktree-relative PNG path (repeat up to four times)", func(value string) error {
		stage.Images = append(stage.Images, strings.TrimPrefix(value, "./"))
		return nil
	})
	repo := fs.String("repo", "", "repository owner/repo (requires --pr)")
	pr := fs.String("pr", "", "positive pull request number (requires --repo)")
	parseArgs(fs, os.Args[2:], 0)
	stage.Markdown = strings.TrimPrefix(*markdown, "./")
	if flagProvided(fs, "repo") || flagProvided(fs, "pr") {
		n, err := strconv.ParseInt(*pr, 10, 64)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != *pr {
			log.Fatal("--repo owner/repo requires a positive decimal --pr number")
		}
		stage.External = &session.ReviewExternalRef{Repo: *repo, PR: n}
	}
	if err := stage.Write(os.Getenv(session.ReviewStagingFileEnvVar)); err != nil {
		log.Fatal(err)
	}
	fmt.Println("staged")
}

// cmdResult publishes a stage result using only the daemon-supplied invocation
// environment. It deliberately reads no config and performs no ticket resolution.
func cmdResult() {
	fs := newFlagSet("result")
	inputFile := fs.String("input-file", "", "absolute path to result JSON (default: stdin)")
	verdict := fs.String("verdict", "", "declared workflow verdict (result version 2 or 3)")
	ticketID := parseTicketFlags(fs, os.Args[2:])
	if ticketID == "" {
		log.Fatal("ticket ID is required: kontora result [--input-file /absolute/path/result.json] TICKET_ID")
	}
	var verdictFlag []string
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "verdict" {
			verdictFlag = []string{*verdict}
		}
	})
	if err := cli.ReportResult(ticketID, *inputFile, os.Stdin, os.Stdout, os.Getenv, verdictFlag...); err != nil {
		log.Fatal(err)
	}
}

// cmdSupervisor sends one scoped operation for the current supervisor turn.
func cmdSupervisor() {
	if err := cli.SupervisorTool(os.Args[2:], os.Stdout, os.Getenv); err != nil {
		log.Fatal(err)
	}
}

// cmdAssistantGate answers one PreToolUse hook for an assistant turn. It is
// hidden: the daemon writes the settings file that spawns it, and its address,
// token, thread and per-turn nonce all come from the environment that turn was
// given.
func cmdAssistantGate() {
	client, err := remote.NewAssistant(os.Getenv(cli.AssistantURLEnv), os.Getenv(cli.AssistantTokenEnv))
	if err := cli.AssistantGate(os.Stdin, os.Stdout, assistantGateClient{client: client, err: err}); err != nil {
		log.Fatal(err)
	}
}

// assistantGateClient reports connection setup errors to the gate so the
// hook produces a denial even when no daemon connection is configured.
type assistantGateClient struct {
	client *remote.Client
	err    error
}

func (a assistantGateClient) Ask(thread, nonce, tool string, input map[string]any) (bool, string, error) {
	if a.err != nil {
		return false, "", a.err
	}
	resp, err := a.client.AssistantGateAsk(web.AssistantGateAskRequest{
		Thread: thread, Nonce: nonce, Tool: tool, Input: input,
	})
	if err != nil {
		return false, "", err
	}
	return resp.Allow, resp.Reason, nil
}

func cmdChanges() {
	fs := newFlagSet("changes")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	if taskID == "" {
		log.Fatal("ticket ID is required: kontora changes TICKET_ID")
	}

	rc := daemonClient(*configPath, *urlFlag, *tokenFlag)
	info, err := rc.Changes(mustResolveRemote(rc, taskID))
	if err != nil {
		log.Fatal(err)
	}
	if err := cli.PrintChanges(info, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func cmdActivity() {
	fs := newFlagSet("activity")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	stage := fs.String("stage", "", "stage to show (omit for the newest log or ticket history)")
	run := fs.Int("run", 0, "zero-based run number (requires --stage; named stages default to run 0)")
	asJSON := fs.Bool("json", false, "print the daemon response as JSON without a pager")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	if taskID == "" {
		log.Fatal("ticket ID is required: kontora activity TICKET_ID")
	}
	if flagProvided(fs, "run") {
		if strings.TrimSpace(*stage) == "" {
			log.Fatal("--run requires --stage")
		}
		if *run < 0 {
			log.Fatal("--run must be a non-negative integer")
		}
	}

	rc := daemonClient(*configPath, *urlFlag, *tokenFlag)
	id := mustResolveRemote(rc, taskID)
	if *asJSON {
		printDaemonJSON(rc.ActivityJSON(id, *stage, *run))
		return
	}
	info, err := rc.Activity(id, *stage, *run)
	if err != nil {
		log.Fatal(err)
	}
	err = cli.Page(cli.PagerCommand(""), func(w io.Writer) error {
		return cli.PrintActivity(info, w)
	})
	if err != nil {
		log.Fatal(err)
	}
}

// cmdSessions prints the files behind a ticket's runs. It is local-only: every
// path it prints names a file on the machine that runs it, and in remote mode
// the daemon's path either does not exist here or, if the caller runs kontora
// too, holds another ticket's bytes.
func cmdSessions() {
	fs := newFlagSet("sessions")
	configPath, ticketsDir := addStoreFlags(fs)
	stage := fs.String("stage", "", "only this stage")
	var run *int
	fs.Func("run", "only this run number within the stage (0 or greater)", func(value string) error {
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return errors.New("must be a non-negative integer")
		}
		run = &n
		return nil
	})
	logs := fs.Bool("logs", false, "print the stage log paths instead of the session files")
	events := fs.Bool("events", false, "print the activity sidecar paths instead of the session files")
	all := fs.Bool("all", false, "print every file of every run")
	taskID := parseTicketFlags(fs, os.Args[2:])
	rejectInRemoteMode("sessions")
	if taskID == "" {
		log.Fatal("ticket ID is required: kontora sessions [flags] TICKET_ID")
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	opts := cli.SessionsOptions{Stage: *stage, Run: run, Logs: *logs, Events: *events, All: *all}
	if err := cli.Sessions(cfg, taskID, opts, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

// cmdPlannotator opens a ticket in Plannotator on the daemon host. The daemon
// spawns the binary, so a remote call opens it over there, not on the caller's
// screen.
func cmdPlannotator(action string) {
	fs := newFlagSet(action)
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	if taskID == "" {
		log.Fatalf("ticket ID is required: kontora %s TICKET_ID", action)
	}

	rc := daemonClient(*configPath, *urlFlag, *tokenFlag)
	id := mustResolveRemote(rc, taskID)

	var err error
	switch action {
	case "review":
		err = rc.PlannotatorReview(id)
	case "annotate":
		err = rc.PlannotatorAnnotate(id)
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s %s\n", helpCyan.Render(id), helpFaint.Render("opened in plannotator on the daemon host"))
}

// cmdMove sets a ticket's status directly without advancing its pipeline.
func cmdMove() {
	fs := newFlagSet("move")
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	args := parseArgs(fs, os.Args[2:], 2)
	if len(args) < 2 {
		log.Fatal("usage: kontora move TICKET_ID STATUS")
	}
	taskID, status := args[0], args[1]
	rejectSelfMove("move", taskID)

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		if err := rc.Move(id, status); err != nil {
			log.Fatal(err)
		}
		confirm(id, "moved to "+status)
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	id := mustResolveLocal(cfg, taskID)

	if err := moveLocalTicket(cfg, id, status); err != nil {
		log.Fatal(err)
	}
	confirm(id, "moved to "+status)
}

func moveLocalTicket(cfg *config.Config, id, status string) error {
	if status == string(ticket.StatusTodo) {
		if st, err := store.NewDiskRepo(cfg.TicketsDir).GetRegular(id); err == nil {
			t := st.Ticket
			// Only the daemon can settle a prior graph invocation before
			// admitting this Open ticket. It rechecks eligibility under lock.
			if t.Status == ticket.StatusOpen && t.Kontora && t.InvocationID != "" && t.GraphState != nil &&
				t.GraphState.Wait == nil && cfg.Pipelines[t.Pipeline].IsGraph() {
				rc, err := cli.LocalClient(cfg)
				if err != nil {
					return fmt.Errorf("workflow invocation %q is unresolved; cannot move %s to todo: %w", t.InvocationID, id, err)
				}
				return rc.Move(id, status)
			}
		}
	}
	return cli.Move(cfg, id, status)
}

func cmdArchive() {
	fs := newFlagSet("archive")
	configPath, ticketsDir := addStoreFlags(fs)
	days := fs.Int("days", 0, "required: archive done/cancelled tickets not modified in the last N days")
	dryRun := fs.Bool("dry-run", false, "list tickets that would be archived without writing")
	repoPath := fs.String("path", "", "only archive tickets for this repository path")
	project := fs.String("project", "", "only archive tickets for this configured project")
	status := fs.String("status", "", "only archive tickets with this status (done or cancelled)")
	yes := fs.Bool("yes", false, "archive without asking for confirmation")
	yesShort := fs.Bool("y", false, "archive without asking for confirmation")
	parseArgs(fs, os.Args[2:], 0)
	rejectInRemoteMode("archive")
	rejectBulkFromStage("archive")

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)

	// Only offer the prompt when stdin is a terminal. Piped input would answer
	// it by accident, so a non-interactive run has to pass --yes.
	var in io.Reader
	if isatty.IsTerminal(os.Stdin.Fd()) {
		in = os.Stdin
	}

	opts := cli.ArchiveOpts{Days: *days, DryRun: *dryRun, Path: *repoPath, Project: *project, Status: *status, Yes: *yes || *yesShort, In: in}
	if err := cli.Archive(cfg, os.Stdout, opts); err != nil {
		log.Fatal(err)
	}
}

// cmdSearch matches a query against every ticket file on disk. It is local
// only: there is no daemon endpoint behind it.
func cmdSearch() {
	fs := newFlagSet("search")
	configPath, ticketsDir := addStoreFlags(fs)
	ignoreCase := fs.Bool("i", false, "case-insensitive match (default is smart-case)")
	matchCase := fs.Bool("s", false, "case-sensitive match")
	literal := fs.Bool("F", false, "treat the query as a literal string, not a regex")
	idsOnly := fs.Bool("l", false, "print matching ticket IDs only")
	maxPerFile := fs.Int("m", searchDefaultMaxPerFile, "max matching lines per ticket, 0 for all")
	bodyOnly := fs.Bool("body", false, "search the markdown body only, not the frontmatter")
	asJSON := fs.Bool("json", false, "print results as JSON")
	status := fs.String("status", "", "only search tickets with this status")
	project := fs.String("project", "", "only search tickets for this configured project")
	repoPath := fs.String("path", "", "only search tickets for this repository path")
	pipeline := fs.String("pipeline", "", "only search tickets for this pipeline")
	agent := fs.String("agent", "", "only search tickets for this agent")
	// parseArgs, not a bare fs.Parse: the query reads better at the end
	// (`kontora search worktree --status done`), and only parseArgs accepts
	// flags after a positional. The cost is that a query starting with "-" is
	// read as a flag and needs `--` in front of it, which docs/cli.md documents.
	args := parseArgs(fs, os.Args[2:], 1)
	rejectInRemoteMode("search")
	if len(args) == 0 {
		log.Fatal("usage: kontora search QUERY")
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	opts := cli.SearchOpts{
		Query:      args[0],
		Literal:    *literal,
		IgnoreCase: *ignoreCase,
		MatchCase:  *matchCase,
		BodyOnly:   *bodyOnly,
		IDsOnly:    *idsOnly,
		JSON:       *asJSON,
		MaxPerFile: *maxPerFile,
		Status:     *status,
		Project:    *project,
		Path:       *repoPath,
		Pipeline:   *pipeline,
		Agent:      *agent,
		Warn:       os.Stderr,
	}
	if err := cli.Search(cfg, os.Stdout, opts); err != nil {
		log.Fatal(err)
	}
}

func cmdSkip() {
	fs := newFlagSet("skip")
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	if taskID == "" {
		log.Fatal("ticket ID is required: kontora skip TICKET_ID")
	}
	rejectSelfMove("skip", taskID)

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		if err := rc.Skip(id); err != nil {
			log.Fatal(err)
		}
		confirm(id, "skip applied")
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	id := mustResolveLocal(cfg, taskID)

	if err := cli.Skip(cfg, id); err != nil {
		log.Fatal(err)
	}
	confirm(id, "skip applied")
}

func cmdSetStage() {
	fs := newFlagSet("set-stage")
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	args := parseArgs(fs, os.Args[2:], 2)
	if len(args) < 2 {
		log.Fatal("usage: kontora set-stage TICKET_ID STAGE_OR_NODE")
	}
	taskID, stage := args[0], args[1]
	rejectSelfMove("set-stage", taskID)

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		id := mustResolveRemote(rc, taskID)
		if err := rc.SetStage(id, stage); err != nil {
			log.Fatal(err)
		}
		confirm(id, "stage set to "+stage)
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
	id := mustResolveLocal(cfg, taskID)

	if err := cli.SetStage(cfg, id, stage); err != nil {
		log.Fatal(err)
	}
	confirm(id, "stage set to "+stage)
}

func cmdLogs() {
	fs := newFlagSet("logs")
	configPath, ticketsDir := addStoreFlags(fs)
	stage := fs.String("stage", "", "show only this stage's log, without falling back to another stage")
	var run *int
	fs.Func("run", "show this zero-based run's retained log (requires --stage and a daemon)", func(value string) error {
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return errors.New("must be a non-negative integer")
		}
		run = &n
		return nil
	})
	urlFlag, tokenFlag := addRemoteFlags(fs)
	taskID := parseTicketFlags(fs, os.Args[2:])
	if taskID == "" {
		log.Fatal("ticket ID is required: kontora logs [flags] TICKET_ID")
	}
	if run != nil && !session.ValidLogStage(*stage) {
		log.Fatal("--run requires a valid --stage")
	}

	rc := remoteClient(*urlFlag, *tokenFlag)
	var id, pager string
	if rc == nil {
		cfg := mustLoadStoreConfig(*configPath, *ticketsDir)
		id = mustResolveLocal(cfg, taskID)
		pager = cfg.Pager
		if run == nil {
			if err := cli.Page(cli.PagerCommand(pager), func(w io.Writer) error {
				return cli.LogsExactWithConfig(cfg, id, *stage, w)
			}); err != nil {
				log.Fatal(err)
			}
			return
		}
		rc = mustLocalClient(cfg)
	} else {
		id = mustResolveRemote(rc, taskID)
	}

	var content string
	var err error
	if run != nil {
		content, err = rc.LogsRun(id, *stage, *run)
		if err != nil {
			log.Fatalf("logs for stage %q run %d: %v", *stage, *run, err)
		}
	} else {
		content, err = rc.Logs(id, *stage)
		if err != nil {
			if *stage != "" {
				log.Fatalf("logs for stage %q: %v", *stage, err)
			}
			log.Fatal(err)
		}
	}
	if err := cli.Page(cli.PagerCommand(pager), func(w io.Writer) error {
		_, err := io.WriteString(w, content)
		return err
	}); err != nil {
		log.Fatal(err)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func cmdAttach() {
	fs := newFlagSet("attach")
	configPath, ticketsDir := addStoreFlags(fs)
	rw := fs.Bool("rw", false, "attach in read-write mode")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	operator := connectionFlag(fs, "operator-token", "KONTORA_OPERATOR_TOKEN", "operator credential (or KONTORA_OPERATOR_TOKEN)")
	taskID := parseTicketFlags(fs, os.Args[2:])

	rc := remoteClient(*urlFlag, *tokenFlag)
	if rc == nil && automation.IsID(taskID) {
		rc = mustLocalClient(mustLoadStoreConfig(*configPath, *ticketsDir))
	}
	if rc != nil {
		rc = rc.WithOperatorToken(*operator)
		if taskID == "" {
			log.Fatal("ticket ID is required: kontora attach TICKET_ID")
		}
		resolved := taskID
		if !automation.IsID(taskID) {
			resolved = mustResolveRemote(rc, taskID)
		}
		if err := remote.Attach(context.Background(), rc, resolved, *rw); err != nil {
			log.Fatal(err)
		}
		return
	}

	cfg := mustLoadStoreConfig(*configPath, *ticketsDir)

	if err := cli.Attach(cfg, taskID, *rw); err != nil {
		if errors.Is(err, cli.ErrCancelled) {
			return
		}
		log.Fatal(err)
	}
}

func cmdConfig() {
	if len(os.Args) >= 3 {
		switch os.Args[2] {
		case "edit":
			cmdConfigEdit()
			return
		case "get":
			cmdConfigGet()
			return
		}
	}

	fs := newFlagSet("config")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	parseArgs(fs, os.Args[2:], 0)

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		cfg, err := rc.Config()
		if err != nil {
			log.Fatal(err)
		}
		printRemoteConfig(os.Stdout, cfg)
		return
	}

	cfg := mustLoadConfig(*configPath)
	if err := cli.ShowConfig(cfg, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func cmdConfigGet() {
	fs := newFlagSet("config get")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	args := parseArgs(fs, os.Args[3:], 1)
	if len(args) != 1 {
		log.Fatal("usage: kontora config get KEY")
	}
	key := args[0]
	var selectValue func(*web.ConfigSettings) any
	switch key {
	case "max_concurrent_agents":
		selectValue = func(s *web.ConfigSettings) any { return s.MaxConcurrentAgents }
	case "auto_pick_up":
		selectValue = func(s *web.ConfigSettings) any { return s.AutoPickUp }
	case "assistant.autonomy":
		selectValue = func(s *web.ConfigSettings) any { return s.AssistantAutonomy }
	case "assistant.stream":
		selectValue = func(s *web.ConfigSettings) any { return s.AssistantStream }
	default:
		log.Fatalf("unsupported setting %q; see kontora skills show cli \"kontora config\"", key)
	}

	var cfg web.ConfigInfo
	var err error
	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		cfg, err = rc.Config()
		if err != nil {
			log.Fatalf("reading running settings: %v", remote.WithoutHTTPErrorBody(err))
		}
	} else {
		_, cfg, err = localClientForRunningState(*configPath)
		if err != nil {
			log.Fatalf("connecting to daemon: %v", remote.WithoutHTTPErrorBody(err))
		}
	}
	if cfg.Settings == nil {
		log.Fatalf("running setting %q is unavailable", key)
	}
	value, err := json.Marshal(selectValue(cfg.Settings))
	if err != nil {
		log.Fatalf("encoding running setting %q: %v", key, err)
	}
	if string(value) == "null" {
		log.Fatalf("running setting %q is unavailable", key)
	}
	if _, err := fmt.Fprintln(os.Stdout, string(value)); err != nil {
		log.Fatal(err)
	}
}

// cmdConfigEdit fetches the raw config in remote mode and opens it in $EDITOR.
// The client checks YAML and descriptor-independent rules before upload. The
// daemon checks plugin descriptors before saving and reloads as part of the save.
// In local mode the editor opens the file directly, and the daemon's config
// watcher picks up the save.
func cmdConfigEdit() {
	fs := newFlagSet("config edit")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	parseArgs(fs, os.Args[3:], 0)

	if rc := remoteClient(*urlFlag, *tokenFlag); rc != nil {
		if err := remoteConfigEdit(rc); err != nil {
			log.Fatal(err)
		}
		return
	}

	// Local: open the on-disk config file directly. Use the configured editor
	// when the config loads, otherwise fall back to $EDITOR/vi so a broken
	// config can still be repaired.
	editor := ""
	if cfg, err := configload.Load(*configPath); err == nil {
		editor = cfg.Editor
	}
	if err := cli.EditFile(editor, *configPath); err != nil {
		log.Fatal(err)
	}
}

func remoteConfigEdit(rc *remote.Client) error {
	content, err := rc.RawConfig()
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp("", "kontora-config-*.yaml")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	if err := cli.EditFile("", tmpPath); err != nil {
		return err
	}

	edited, err := os.ReadFile(tmpPath)
	if err != nil {
		return err
	}

	if _, err := configload.LoadRemoteDraft(bytes.NewReader(edited)); err != nil {
		return fmt.Errorf("edited config is invalid, not saving: %w", err)
	}

	if err := rc.PutRawConfigIf(string(edited), content); err != nil {
		return err
	}

	// A relative docs path is no use to a caller on another machine, so name the
	// published page instead.
	fmt.Println("Config saved and reloaded. Settings that need a restart are listed at https://worksonmyai.github.io/kontora/configuration/")
	return nil
}

func cmdCompletion() {
	args := os.Args[2:]
	var shells []string
	if len(args) > 0 && slices.Contains(cli.SupportedShells, args[0]) {
		parseArgs(newFlagSet("completion "+args[0]), args[1:], 0)
		shells = args[:1]
	} else {
		shells = parseArgs(newFlagSet("completion"), args, 1)
	}
	if len(shells) == 0 {
		fmt.Fprintf(os.Stderr, "%s kontora completion <shell>\n\n%s %s\n", helpBold.Render("Usage:"), helpFaint.Render("Supported shells:"), strings.Join(cli.SupportedShells, ", "))
		os.Exit(1)
	}
	if err := cli.Completion(shells[0], os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func cmdDoctor() {
	fs := newFlagSet("doctor")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	opts := cli.DoctorOptions{Version: version}
	fs.BoolVar(&opts.RunPluginDoctor, "run-plugin-doctor", false, "run trusted plugin doctor callbacks with host access")
	parseArgs(fs, os.Args[2:], 0)
	rejectInRemoteMode("doctor")
	if err := cli.DoctorWithOptions(*configPath, os.Stdout, opts); err != nil {
		os.Exit(1)
	}
}

// newFlagSet is flag.NewFlagSet with the command table's usage text for -h.
func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	fs.Usage = func() { cli.WriteUsage(fs) }
	return fs
}

// parseArgs parses a command's flags and up to max positionals, allowing flags
// to appear before, between, and after the positionals. Go's flag parser stops
// at the first positional, so we keep re-parsing the remainder to pick up any
// flag written after one (e.g. `delete abc -f`). A positional past max is
// rejected with a clear error instead of silently swallowing a trailing flag.
//
// Commands whose last positional is free-form text (note, summary, new) do not
// use this: a flag-looking word inside the text belongs to the text, unless it
// names one of the command's own flags (see flagAfterText).
func parseArgs(fs *flag.FlagSet, args []string, maxPositional int) []string {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			log.Fatalf("parsing flags: %v", err)
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional
		}
		// A negative maxPositional means "as many as given", which is what the
		// relation verbs take.
		if maxPositional >= 0 && len(positional) >= maxPositional {
			log.Fatalf("unexpected argument %q", rest[0])
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

// parseTicketFlags is parseArgs for the common case of one ticket ID. It
// returns "" when none was given.
func parseTicketFlags(fs *flag.FlagSet, args []string) string {
	if got := parseArgs(fs, args, 1); len(got) > 0 {
		return got[0]
	}
	return ""
}

// flagAfterText returns the first word that names one of fs's flags, or "".
// Without this check `new "Title" --status open` queues a ticket titled
// "Title --status open" instead of keeping it open.
func flagAfterText(fs *flag.FlagSet, words []string) string {
	for _, word := range words {
		name, ok := strings.CutPrefix(word, "-")
		if !ok {
			continue
		}
		name, _, _ = strings.Cut(strings.TrimPrefix(name, "-"), "=")
		if name == "h" || name == "help" || (name != "" && fs.Lookup(name) != nil) {
			return word
		}
	}
	return ""
}

// addRemoteFlags registers --url and --token on a command's flag set, with
// KONTORA_URL/KONTORA_TOKEN as defaults. A non-empty resolved URL switches the
// command into remote mode.
func addRemoteFlags(fs *flag.FlagSet) (url, token *string) {
	url = connectionFlag(fs, "url", "KONTORA_URL", "remote daemon URL (or KONTORA_URL); enables remote mode")
	token = connectionFlag(fs, "token", "KONTORA_TOKEN", "bearer token for the remote daemon (or KONTORA_TOKEN)")
	return url, token
}

func connectionFlag(fs *flag.FlagSet, name, env, usage string) *string {
	value := fs.String(name, os.Getenv(env), usage)
	fs.Lookup(name).DefValue = ""
	return value
}

// addStoreFlags registers --config and --tickets-dir on a verb that reads the
// local ticket store. --tickets-dir is the escape hatch above both
// KONTORA_TICKETS_DIR and the config file, which is the only way a one-off run
// can beat a globally exported variable. It is ignored in remote mode, where the
// daemon owns the store.
func addStoreFlags(fs *flag.FlagSet) (configPath, ticketsDir *string) {
	configPath = fs.String("config", defaultConfigPath(), "path to config file")
	ticketsDir = fs.String("tickets-dir", "", "path to tickets directory (overrides config and environment)")
	return configPath, ticketsDir
}

// mustLoadStoreConfig is mustLoadConfig plus the --tickets-dir last word. The
// environment overlay already ran inside mustLoadConfig.
func mustLoadStoreConfig(configPath, ticketsDir string) *config.Config {
	cfg := mustLoadConfig(configPath)
	cfg.SetTicketsDir(ticketsDir)
	// Resolve symlinks before filepath.Join can clean away a parent component.
	if dir, err := config.DirectoryIdentity(cfg.TicketsDir); err == nil {
		cfg.TicketsDir = dir
	}
	return cfg
}

// remoteClient returns a client when a URL is configured, else nil (local
// mode). Assistant invocations must use their daemon connection or fail closed.
func remoteClient(url, token string) *remote.Client {
	if os.Getenv(cli.AssistantThreadEnv) != "" {
		base, bearer := os.Getenv(cli.AssistantURLEnv), os.Getenv(cli.AssistantTokenEnv)
		if url != base || token != bearer {
			log.Fatal("Assistant commands cannot override the daemon connection URL or token")
		}
		client, err := remote.NewAssistant(base, bearer)
		if err != nil {
			log.Fatal(err)
		}
		return client
	}
	if url == "" {
		return nil
	}
	return remote.New(url, token)
}

// remoteModeRequested is used by local-only verbs that do not parse remote
// flags. A missing Assistant listener still must not enable local fallback.
func remoteModeRequested() bool {
	return os.Getenv("KONTORA_URL") != "" || os.Getenv(cli.AssistantThreadEnv) != ""
}

// rejectSelfMove aborts a lifecycle verb aimed at the ticket the calling process
// is a stage of, which a set KONTORA_TICKET_ID identifies.
//
// A stage that moves its own ticket is not signalling an outcome, it is
// overriding one: the daemon reads any such write as a human's (isUserOverride),
// kills the run and discards the exit, so the step's on_success never applies
// and neither a history entry nor a final summary is written. A stage says how
// it went by exiting.
//
// Matching is by prefix, because ID resolution is, so `kontora done kon-q` is
// refused too. note and summary are deliberately left alone: a stage is expected
// to record what it did.
func rejectSelfMove(verb, taskID string) {
	if msg := selfMoveRefusal(verb, taskID, os.Getenv(config.TicketEnvVar), os.Getenv(config.StageEnvVar)); msg != "" {
		log.Fatal(msg)
	}
}

// selfMoveRefusal returns the refusal for one verb, or "" when the call is
// allowed. running and stage are KONTORA_TICKET_ID and KONTORA_STAGE.
func selfMoveRefusal(verb, taskID, running, stage string) string {
	if running == "" || taskID == "" || !strings.HasPrefix(running, taskID) {
		return ""
	}
	where := "a stage"
	if stage != "" {
		where = fmt.Sprintf("stage %q", stage)
	}
	return fmt.Sprintf("%s is running %s right now, and this process is that stage's agent, so %q is refused.\n"+
		"The pipeline decides the status when the stage exits: exit 0 if the stage's work is done, non-zero if it is not.\n"+
		"Record what you did with `kontora note %s`.", running, where, verb, running)
}

// rejectBulkFromStage aborts a verb that acts on many tickets at once when the
// calling process is a stage agent. Same reasoning as rejectSelfMove, for the
// verbs that take no ticket ID to match against.
func rejectBulkFromStage(verb string) {
	if msg := bulkRefusal(verb, os.Getenv(config.TicketEnvVar)); msg != "" {
		log.Fatal(msg)
	}
}

func bulkRefusal(verb, running string) string {
	if running == "" {
		return ""
	}
	return fmt.Sprintf("%q is refused: this process is the agent running ticket %s, and the verb acts on every ticket in the store.", verb, running)
}

// rejectInRemoteMode aborts a local-only verb when remote mode is requested.
func rejectInRemoteMode(verb string) {
	if remoteModeRequested() {
		log.Fatalf("%q is not available in remote mode", verb)
	}
}

// mustResolveRemote expands a ticket ID prefix against the remote daemon.
func mustResolveRemote(rc *remote.Client, taskID string) string {
	id, err := rc.ResolveID(taskID)
	if err != nil {
		log.Fatal(err)
	}
	return id
}

// mustResolveLocal expands a ticket ID prefix against the local tickets dir.
func mustResolveLocal(cfg *config.Config, taskID string) string {
	id, err := cli.ResolveTicketID(config.ExpandTilde(cfg.TicketsDir), taskID)
	if err != nil {
		log.Fatal(err)
	}
	return id
}

// confirm prints the acknowledgement a mutating verb ends with. Every one of
// them prints the resolved ID, so a run that passed a prefix can be read back
// to the ticket it actually changed.
func confirm(id, what string) {
	fmt.Printf("%s %s\n", helpCyan.Render(id), helpFaint.Render(what))
}

// foldEnvOverConfig applies the environment overlay and reports a tickets_dir
// the environment moved out from under the config file. It stays silent when the
// two resolve to the same directory, which is the normal case for a shell that
// exports the variable on purpose, so the note only appears when the file looks
// like it is in charge and is not. Only --tickets-dir outranks the environment.
//
// The daemon is the only caller that prints it. A CLI command shows the store it
// read straight away, and `kontora doctor` names the variable outright, while the
// daemon keeps running against whatever it resolved.
func foldEnvOverConfig(cfg *config.Config, configPath string) string {
	fromFile := config.ExpandTilde(cfg.TicketsDir)
	name := cfg.ApplyEnvOverrides()
	if name == "" || cfg.TicketsDir == fromFile {
		return ""
	}
	return fmt.Sprintf("%s sets tickets_dir to %s; %s resolves to %s", name, cfg.TicketsDir, configPath, fromFile)
}

func mustLoadConfig(configPath string) *config.Config {
	cfg, err := configload.Load(configPath)
	if err == nil {
		cfg.ApplyEnvOverrides()
		return cfg
	}
	if errors.Is(err, config.ErrNotFound) {
		fmt.Fprintf(os.Stderr, "\n  %s\n\n  Create one interactively:\n\n    %s\n\n  Or print instructions for a coding agent:\n\n    %s\n\n",
			helpFaint.Render("No configuration found at "+configPath),
			helpCyan.Render("kontora setup"),
			helpCyan.Render("kontora setup --agent"),
		)
		os.Exit(1)
	}
	log.Fatalf("loading config: %v", err)
	return nil
}

type startupConfig struct {
	path    string
	hash    [sha256.Size]byte
	cfg     *config.Config
	plugins configload.Plugins
}

func loadConfigOrSetup(configPath string) startupConfig {
	startup := startupConfig{path: configPath}
	load := func() error {
		var err error
		startup.cfg, startup.plugins, err = (configload.Loader{}).LoadPlugins(context.Background(), configPath, config.WithSourceHash(&startup.hash))
		return err
	}
	err := load()
	if errors.Is(err, config.ErrNotFound) {
		setupMissingConfig(configPath)
		err = load()
	}
	if err != nil {
		log.Fatalf("loading config: %v", err)
	}
	return startup
}

func setupMissingConfig(configPath string) {
	if !interactiveTerminal() {
		log.Fatalf("config not found: %s\nRun \"kontora setup\" on a terminal, or \"kontora setup --agent\" to print setup instructions for a coding agent.", configPath)
	}
	fmt.Fprintf(os.Stderr, "No config found. Running setup...\n\n")
	if setupErr := cli.InitConfig(configPath, os.Stdout); setupErr != nil {
		if errors.Is(setupErr, cli.ErrCancelled) {
			os.Exit(0)
		}
		log.Fatalf("setup: %v", setupErr)
	}
}
