package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func cmdPlugin() {
	if len(os.Args) < 3 || os.Args[2] == "-h" || os.Args[2] == "--help" {
		fs := newFlagSet("plugin")
		fs.SetOutput(os.Stdout)
		fs.Usage()
		return
	}
	sub := os.Args[2]
	command, ok := cli.LookupCommand("plugin " + sub)
	if !ok {
		log.Fatalf("unknown plugin command %q; use kontora plugin -h", sub)
	}
	fs := newFlagSet("plugin " + sub)
	if command.Remote {
		if err := cmdDaemonPlugin(fs, sub); err != nil {
			if strings.ContainsFunc(err.Error(), unicode.IsControl) {
				log.Fatalf("%q", err.Error())
			}
			log.Fatal(err)
		}
		return
	}
	switch sub {
	case "call":
		cmdPluginCall(fs)
		return
	case "dev":
		cmdPluginDev(fs)
		return
	case "state":
		cmdPluginState(fs)
		return
	case "new":
		cmdPluginNew(fs)
		return
	case "app":
		cmdPluginApp(fs)
		return
	case "installed", "dependencies", "disable", "uninstall", "export", "import":
		if err := cmdPluginStore(fs, sub); err != nil {
			log.Fatal(err)
		}
		return
	case "pack", "verify", "install", "rollback":
		cmdPluginPackage(fs, sub)
		return
	}
	configPath := ""
	if command.Config {
		fs.StringVar(&configPath, "config", defaultConfigPath(), "path to config file")
	}
	var lua bool
	minArgs, maxArgs := 1, 1
	switch sub {
	case "test":
		maxArgs = 2
	case "diff":
		minArgs, maxArgs = 2, 2
	case "schema":
		minArgs = 0
		fs.BoolVar(&lua, "lua", false, "generate Lua language server definitions")
	}
	args := parseArgs(fs, os.Args[3:], maxArgs)
	if len(args) < minArgs {
		fs.Usage()
		os.Exit(1)
	}
	ctx := context.Background()
	var err error
	switch sub {
	case "test":
		if len(args) == 1 {
			err = cli.TestPluginDir(ctx, os.Stdout, args[0])
		} else {
			err = cli.TestPlugin(ctx, os.Stdout, args[0], args[1])
		}
	case "lint":
		err = cli.LintPlugin(ctx, os.Stdout, args[0])
	case "diff":
		err = cli.DiffPlugins(ctx, os.Stdout, args[0], args[1])
	case "schema":
		err = cli.PluginSchema(ctx, os.Stdout, configPath, strings.Join(args, ""), lua)
	case "describe":
		err = cli.DescribePlugin(ctx, os.Stdout, configPath, args[0])
	case "check":
		err = cli.CheckPlugin(ctx, os.Stdout, args[0])
	}
	if err != nil {
		log.Fatal(err)
	}
}

func cmdPluginApp(fs *flag.FlagSet) {
	m, opts, err := parsePluginApp(fs, os.Args[3:])
	if err != nil {
		log.Fatal(err)
	}
	result, err := m.App(opts)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(strings.TrimSuffix(result, "\n"))
}

func parsePluginApp(fs *flag.FlagSet, args []string) (cli.PluginMaintenance, cli.PluginAppOptions, error) {
	var m cli.PluginMaintenance
	var opts cli.PluginAppOptions
	var path string
	pluginStringFlag(fs, &path, "config", "one saved config `file` (required)")
	pluginStringFlag(fs, &opts.Prefix, "prefix", "local name prefix (required)")
	pluginStringFlag(fs, &opts.Project, "project", "configured project (required)")
	pluginStringFlag(fs, &opts.Agent, "agent", "configured agent (required)")
	pluginStringFlag(fs, &opts.Digest, "apply", "apply the reviewed preview `digest` after backing up the config")
	fs.BoolVar(&opts.Automations, "automations", false, "include automations, disabled for automatic starts")
	pos := parseArgs(fs, args, 1)
	checkPluginStoreMode(fs, "app")
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return m, opts, fmt.Errorf("plugin app requires INSTANCE")
	}
	if strings.TrimSpace(path) == "" || strings.TrimSpace(opts.Prefix) == "" || strings.TrimSpace(opts.Project) == "" || strings.TrimSpace(opts.Agent) == "" {
		return m, opts, fmt.Errorf("plugin app requires --config FILE --prefix PREFIX --project PROJECT --agent AGENT")
	}
	opts.Instance = pos[0]
	m.Configs = []string{config.ExpandTilde(path)}
	m.Apply = opts.Digest != ""
	return m, opts, nil
}

func cmdPluginNew(fs *flag.FlagSet) {
	dir := nonEmptyStringFlag(fs, "package", "create an API 2 package in a new `directory`")
	template := nonEmptyStringFlag(fs, "template", "API 2 template `kind`: "+strings.Join(cli.PluginTemplates, ", "))
	wait := fs.Bool("wait", false, "write a legacy wait plugin (default)")
	channel := fs.Bool("channel", false, "write a legacy notification channel plugin")
	action := fs.Bool("action", false, "write a legacy action plugin")
	args := parseArgs(fs, os.Args[3:], 1)
	if *dir != "" || *template != "" {
		if len(args) != 0 || *wait || *channel || *action || *dir == "" || *template == "" {
			log.Fatal("use --package DIR --template KIND without a script path or legacy flags")
		}
		if err := cli.NewPluginPackage(*dir, *template); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(args) != 1 {
		fs.Usage()
		os.Exit(1)
	}
	kind := "wait"
	switch {
	case *wait && (*channel || *action), *channel && *action:
		log.Fatal("use only one of --wait, --channel, or --action")
	case *channel:
		kind = "channel"
	case *action:
		kind = "action"
	}
	if err := cli.NewPlugin(args[0], kind); err != nil {
		log.Fatal(err)
	}
}

type daemonPluginFlags struct {
	run        cli.PluginRunOptions
	resolution web.PluginResolutionRequest
	history    pluginwire.HistoryQuery
}

func pluginStringFlag(fs *flag.FlagSet, dest *string, name, usage string) {
	fs.Func(name, usage, func(s string) error {
		if s == "" || *dest != "" {
			return fmt.Errorf("--%s requires a single nonempty value", name)
		}
		*dest = s
		return nil
	})
}

func (f *daemonPluginFlags) parse(fs *flag.FlagSet, sub string) []string {
	arity := 1
	switch sub {
	case "list", "catalog", "jobs", "deliveries", "failures", "explain":
		arity = 0
	case "redeliver", "resolve-delivery":
		arity = 2
	}
	if sub == "resolve-delivery" {
		pluginStringFlag(fs, &f.resolution.Identity, "identity", "stored subscription identity from plugin deliveries")
		fs.BoolVar(&f.resolution.Confirmed, "confirm", false, "confirm you reconciled the ticket and any external effects")
	}
	if sub == "history" || sub == "failures" {
		pluginStringFlag(fs, &f.history.Cursor, "cursor", "continue from the previous page's next_cursor")
		fs.Func("limit", "page size from 1 through 100 (default 50)", func(s string) error {
			n, err := strconv.ParseUint(s, 10, 8)
			if f.history.Limit != 0 || err != nil || n < 1 || n > 100 {
				return fmt.Errorf("--limit requires a single integer from 1 through 100")
			}
			f.history.Limit = int(n)
			return nil
		})
	}
	opts := &f.run
	if sub == "run" || sub == "catalog" || sub == "explain" {
		pluginStringFlag(fs, &opts.Ticket, "ticket", "exact primary ticket ID")
	}
	if sub == "run" {
		pluginStringFlag(fs, &opts.Args, "args", "command arguments as a JSON object (default: {})")
		fs.BoolVar(&opts.Confirmed, "confirm", false, "accept the command's confirmation prompt")
		pluginStringFlag(fs, &opts.RequestID, "request-id", "request ID (generated if omitted). Reuse only for the same request.")
		pluginStringFlag(fs, &opts.Revision, "revision", "require this inspected catalog revision")
		pluginStringFlag(fs, &opts.TargetRevision, "target-revision", "require this inspected ticket revision")
	}
	args := parseArgs(fs, os.Args[3:], arity)
	if sub != "inspect" && len(args) != arity {
		fs.Usage()
		os.Exit(1)
	}
	return args
}

func (f *daemonPluginFlags) validate(sub string, args []string) error {
	if running := os.Getenv(config.TicketEnvVar); running != "" {
		switch sub {
		case "run", "redeliver", "resolve-delivery", "cancel-job":
			return fmt.Errorf("plugin %s is refused: a stage agent cannot run plugin commands, cancel jobs or manage deliveries while working on %q", sub, running)
		}
	}
	if f.history.Cursor != "" && !web.ValidPluginTraceID(f.history.Cursor) {
		return fmt.Errorf("invalid plugin history --cursor")
	}
	switch sub {
	case "job", "cancel-job":
		if !web.ValidPluginRequestID(args[0]) {
			return fmt.Errorf("invalid plugin job ID")
		}
	case "history":
		name := args[0]
		if !web.ValidPluginName(name) {
			return fmt.Errorf("plugin history requires a valid plugin NAME")
		}
		f.history.Plugin = name
	case "failures":
		f.history.Failures = true
	case "trace":
		if !web.ValidPluginTraceID(args[0]) {
			return fmt.Errorf("invalid plugin trace ID")
		}
	case "explain":
		if f.run.Ticket == "" {
			return fmt.Errorf("plugin explain requires --ticket ID")
		}
	case "resolve-delivery":
		f.resolution.Subscription, f.resolution.EventID = args[0], args[1]
		if err := f.resolution.Validate(); err != nil {
			return fmt.Errorf("%w; use --identity ID from plugin deliveries and --confirm after reconciliation", err)
		}
	}
	return nil
}

func cmdDaemonPlugin(fs *flag.FlagSet, sub string) error {
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	url, token := addRemoteFlags(fs)
	var flags daemonPluginFlags
	args := flags.parse(fs, sub)
	if err := flags.validate(sub, args); err != nil {
		return err
	}
	client := remoteClient(*url, *token)
	if client == nil {
		var err error
		client, _, err = localClientForRunningState(*configPath)
		if err != nil {
			return err
		}
	}
	switch sub {
	case "list":
		rows, err := client.ListPlugins()
		if err != nil {
			return err
		}
		return cli.WritePluginList(context.Background(), os.Stdout, rows)
	case "inspect", "logs", "permissions":
		return cli.PluginDiagnostics(client, sub, strings.Join(args, ""), os.Stdout)
	case "history", "failures":
		return cli.PluginHistory(client, flags.history, os.Stdout)
	case "trace":
		return cli.PluginTrace(client, args[0], os.Stdout)
	case "explain":
		return cli.PluginExplain(client, flags.run.Ticket, os.Stdout)
	case "catalog":
		return cli.PluginCatalog(client, flags.run.Ticket, os.Stdout)
	case "run":
		return cli.RunPlugin(client, args[0], flags.run, os.Stdout, os.Stderr)
	case "request":
		return cli.PluginRequest(client, args[0], os.Stdout)
	case "jobs":
		return cli.PluginJobs(client, os.Stdout)
	case "job", "cancel-job":
		return cli.PluginJob(client, args[0], sub == "cancel-job", os.Stdout)
	case "deliveries":
		return cli.PluginDeliveries(client, os.Stdout)
	case "redeliver":
		return client.RedeliverPlugin(args[0], args[1])
	case "resolve-delivery":
		return client.ResolvePluginDelivery(flags.resolution)
	case "reload":
		return client.ReloadPlugin(args[0])
	}
	return fmt.Errorf("unknown daemon plugin command %q", sub)
}

func cmdPluginCall(fs *flag.FlagSet) {
	configPath := fs.String("config", "", "path to config file")
	opts := cli.PluginCallOptions{Version: version}
	fs.Func("with", "wait, action, or channel settings (`JSON` object); alias for --plugin-with with doctor", func(value string) error {
		opts.With = new(value)
		return nil
	})
	fs.Func("plugin-with", "plugin-level settings as a `JSON` object", func(value string) error {
		opts.PluginWith = new(value)
		return nil
	})
	fs.StringVar(&opts.Input, "input", "", "probe, action, or delivery input as a JSON object")
	fs.StringVar(&opts.StateDir, "state-dir", "", "directory for plugin state (default: a temporary directory)")
	fs.Func("fixture", "scripted offline call from a JSON `file`", func(value string) error {
		opts.Fixture = new(value)
		return nil
	})
	args := parseArgs(fs, os.Args[3:], 2)
	if len(args) != 2 {
		fs.Usage()
		os.Exit(1)
	}
	var explicitConfig bool
	fs.Visit(func(f *flag.Flag) {
		if opts.Fixture != nil && f.Name != "fixture" {
			log.Fatalf("--fixture cannot be combined with --%s", f.Name)
		}
		explicitConfig = explicitConfig || f.Name == "config"
	})
	if opts.Fixture == nil && !explicitConfig {
		*configPath = defaultConfigPath()
	}
	failed, err := cli.CallPlugin(context.Background(), os.Stdout, os.Stderr, *configPath, args[0], args[1], opts)
	if err != nil {
		log.Fatal(err)
	}
	if failed {
		os.Exit(1)
	}
}
