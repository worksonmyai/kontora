package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

type ticketFlags struct {
	source, revision, note, parent string
	lookup                         web.TicketLookupRequest
}

func cmdTicket() {
	if len(os.Args) < 3 || strings.HasPrefix(os.Args[2], "-") {
		fs := newFlagSet("ticket")
		parseArgs(fs, os.Args[2:], 0)
		fs.SetOutput(os.Stdout)
		fs.Usage()
		return
	}

	sub := os.Args[2]
	cmd, ok := cli.LookupCommand("ticket " + sub)
	if !ok {
		log.Fatalf("unknown ticket command %q; use kontora ticket -h", sub)
	}
	fs := newFlagSet("ticket " + sub)
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	var opts ticketFlags
	opts.addFlags(fs, sub)
	maxArgs := 1
	switch sub {
	case "sources":
		maxArgs = 0
	case "reparent":
		maxArgs = 2
	}
	pos := parseArgs(fs, os.Args[3:], maxArgs)
	if err := opts.validate(cmd, pos, os.Getenv(config.TicketEnvVar)); err != nil {
		log.Fatal(err)
	}
	client := daemonClientWithConfig(*urlFlag, *tokenFlag, func() *config.Config {
		return mustLoadStoreConfig(*configPath, *ticketsDir)
	})
	out, err := opts.execute(client, sub, pos)
	if err != nil {
		log.Fatalf("ticket %s: %v", sub, err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		log.Fatal(err)
	}
}

func (o *ticketFlags) addFlags(fs *flag.FlagSet, sub string) {
	switch sub {
	case "sources":
	case "lookup":
		o.lookup.Mode = web.TicketLookupSearch
		ticketScopeFlag(fs, &o.lookup.Scope, "scope", "required: all or primary")
		fs.IntVar(&o.lookup.Limit, "limit", 20, "maximum matches (1 to 40)")
	case "detail":
		ticketScopeFlag(fs, &o.source, "source", "required: primary or an exact secondary source ID")
	case "claim":
		ticketScopeFlag(fs, &o.source, "source", "required: exact secondary source ID")
		ticketScopeFlag(fs, &o.revision, "revision", "required: revision from the reviewed ticket detail")
	default:
		ticketScopeFlag(fs, &o.source, "source", "required: primary")
		if sub == "archive" {
			fs.StringVar(&o.note, "note", "", "reason to record with the archive stamp")
		}
		if sub == "unparent" {
			ticketScopeFlag(fs, &o.parent, "expected-parent", "required: exact epic ID from the reviewed ticket detail")
		}
	}
}

func ticketScopeFlag(fs *flag.FlagSet, dst *string, name, usage string) {
	var set bool
	fs.Func(name, usage, func(value string) error {
		if set {
			return fmt.Errorf("--%s must appear only once", name)
		}
		set, *dst = true, value
		return nil
	})
}

func (o *ticketFlags) validate(cmd cli.Command, pos []string, running string) error {
	sub := cmd.Name
	switch sub {
	case "sources":
		return nil
	case "lookup":
		if o.lookup.Scope != web.TicketLookupAllSources && o.lookup.Scope != web.TicketLookupPrimary {
			return errors.New("ticket lookup requires --scope all or --scope primary")
		}
		if len(pos) != 0 {
			o.lookup.Query = pos[0]
		}
		return o.lookup.Validate()
	}

	if len(pos) == 0 || !ticket.IsSafeID(pos[0]) {
		return fmt.Errorf("ticket %s requires an exact ticket ID", sub)
	}
	switch sub {
	case "detail", "claim":
		if !ticket.IsSafeID(o.source) {
			return fmt.Errorf("ticket %s requires --source with an exact source ID", sub)
		}
	default:
		if o.source != web.TicketLookupPrimary {
			return fmt.Errorf("ticket %s requires --source primary", sub)
		}
	}

	if cmd.RefuseOwnTicket && pos[0] == running {
		return fmt.Errorf("ticket %s is refused on %q: a stage agent cannot use it on its own ticket", sub, running)
	}
	switch sub {
	case "claim":
		if o.source == web.TicketLookupPrimary || strings.TrimSpace(o.revision) == "" {
			return errors.New("ticket claim requires a secondary source and the reviewed --revision")
		}
	case "reparent":
		if len(pos) != 2 || !ticket.IsSafeID(pos[1]) {
			return errors.New("ticket reparent requires an exact epic ID")
		}
	case "unparent":
		if !ticket.IsSafeID(o.parent) {
			return errors.New("ticket unparent requires --expected-parent with the reviewed epic ID")
		}
	}
	return nil
}

func (o *ticketFlags) execute(client *remote.Client, sub string, pos []string) (any, error) {
	switch sub {
	case "sources":
		return client.TicketSources()
	case "lookup":
		return client.LookupTicketMetadata(o.lookup)
	case "detail":
		return client.ScopedTicket(o.source, pos[0])
	case "claim":
		return client.ClaimSecondaryTicket(o.source, pos[0], o.revision)
	case "archive":
		return client.ArchivePrimaryTicket(pos[0], o.note)
	case "restore":
		return client.RestorePrimaryTicket(pos[0])
	case "reparent":
		return client.ReparentPrimaryTicket(pos[0], pos[1])
	case "unparent":
		return client.UnparentPrimaryTicket(pos[0], o.parent)
	default:
		return nil, fmt.Errorf("unknown ticket command %q", sub)
	}
}
