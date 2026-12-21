package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/worksonmyai/kontora/internal/cli"
)

func cmdPluginDev(fs *flag.FlagSet) {
	args := parseArgs(fs, os.Args[3:], 1)
	if len(args) != 1 {
		fs.Usage()
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := cli.DevPlugin(ctx, os.Stdout, args[0])
	stop()
	if err != nil {
		log.Fatal(err)
	}
}
