package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"os"
	"strconv"
	"syscall"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
)

func cmdPluginState(fs *flag.FlagSet) {
	from := nonEmptyStringFlag(fs, "from", "expected current state version (0 for unversioned data)")
	to := nonEmptyStringFlag(fs, "to", "new state version")
	changes := nonEmptyStringFlag(fs, "changes", "file with a JSON array of state changes")
	args := parseArgs(fs, os.Args[3:], 2)
	if len(args) != 2 || args[1] == "" {
		fs.Usage()
		os.Exit(1)
	}
	rejectInRemoteMode(fs.Name())
	ctx, dir := context.Background(), args[1]
	switch args[0] {
	case "inspect":
		if fs.NFlag() != 0 {
			log.Fatal("plugin state inspect takes only a state directory")
		}
		info, err := lua.InspectState(ctx, dir)
		if err != nil {
			log.Fatal(err)
		}
		printJSON(info)
	case "migrate":
		if *from == "" || *to == "" {
			log.Fatal("plugin state migrate requires --from N and --to N")
		}
		oldVersion, newVersion := pluginStateVersion("from", *from), pluginStateVersion("to", *to)
		batch, err := readStateChanges(*changes)
		if err != nil {
			log.Fatal(err)
		}
		backup, err := lua.MigrateState(ctx, dir, oldVersion, newVersion, batch)
		if err != nil {
			if backup != "" {
				log.Fatalf("%v; original state backed up at %q", err, backup)
			}
			log.Fatal(err)
		}
		printJSON(map[string]any{"from": oldVersion, "to": newVersion, "backup": backup})
	default:
		log.Fatalf("unknown plugin state operation %q; use inspect or migrate", args[0])
	}
}

func pluginStateVersion(name, raw string) int {
	version, err := strconv.Atoi(raw)
	if err != nil || version < 0 {
		log.Fatalf("--%s must be a nonnegative integer", name)
	}
	return version
}

func readStateChanges(path string) (json.RawMessage, error) {
	if path == "" {
		return json.RawMessage(`[]`), nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("--changes requires a regular file")
	}
	const maxSize = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSize {
		return nil, errors.New("--changes file exceeds 1 MiB")
	}
	return data, nil
}
