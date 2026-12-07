package main

import (
	"context"
	"flag"
	"log"
	"os"

	"github.com/worksonmyai/kontora/internal/cli"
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
	if sub == "call" {
		cmdPluginCall(fs)
		return
	}
	configPath := ""
	if command.Config {
		fs.StringVar(&configPath, "config", defaultConfigPath(), "path to config file")
	}
	var url, token *string
	if command.Remote {
		url, token = addRemoteFlags(fs)
	}
	var wait, channel, action bool
	arity := 1
	switch sub {
	case "list":
		arity = 0
	case "new":
		fs.BoolVar(&wait, "wait", false, "write a wait plugin (default)")
		fs.BoolVar(&channel, "channel", false, "write a notification channel plugin")
		fs.BoolVar(&action, "action", false, "write an action plugin")
	}
	args := parseArgs(fs, os.Args[3:], arity)
	if len(args) != arity {
		fs.Usage()
		os.Exit(1)
	}
	ctx := context.Background()
	var err error
	switch sub {
	case "list", "reload":
		client := remoteClient(*url, *token)
		if client == nil {
			client, _, err = localClientForRunningState(configPath)
			if err != nil {
				log.Fatal(err)
			}
		}
		if sub == "list" {
			rows, listErr := client.ListPlugins()
			err = listErr
			if err == nil {
				err = cli.WritePluginList(ctx, os.Stdout, rows)
			}
		} else {
			err = client.ReloadPlugin(args[0])
		}
	case "describe":
		err = cli.DescribePlugin(ctx, os.Stdout, configPath, args[0])
	case "check":
		err = cli.CheckPlugin(ctx, os.Stdout, args[0])
	case "new":
		kind := "wait"
		switch {
		case wait && (channel || action), channel && action:
			log.Fatal("use only one of --wait, --channel, or --action")
		case channel:
			kind = "channel"
		case action:
			kind = "action"
		}
		err = cli.NewPlugin(args[0], kind)
	}
	if err != nil {
		log.Fatal(err)
	}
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
