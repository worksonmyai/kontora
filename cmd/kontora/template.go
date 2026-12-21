package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

// templateInputFlags collects repeated --input and --input-file values in
// the order given, so a repeated key can be reported instead of overwritten.
type templateInputFlags struct {
	values []cli.TemplateInputValue
}

func (f *templateInputFlags) add(fs *flag.FlagSet, inputUsage, fileUsage string) {
	fs.Func("input", inputUsage, func(raw string) error { return f.parse(raw, false) })
	fs.Func("input-file", fileUsage, func(raw string) error { return f.parse(raw, true) })
	fs.Func("file", "attach a local file to a file input as ID=PATH (repeatable; uploaded only on creation)", func(raw string) error {
		value, err := cli.ParseTemplateFileArg(raw)
		if err != nil {
			return err
		}
		f.values = append(f.values, value)
		return nil
	})
}

func (f *templateInputFlags) parse(raw string, fromFile bool) error {
	value, err := cli.ParseTemplateInputArg(raw, fromFile)
	if err != nil {
		return err
	}
	f.values = append(f.values, value)
	return nil
}

func cmdTemplate() {
	if len(os.Args) < 3 || strings.HasPrefix(os.Args[2], "-") {
		fs := newFlagSet("template")
		parseArgs(fs, os.Args[2:], 0)
		fs.SetOutput(os.Stdout)
		fs.Usage()
		return
	}
	sub := os.Args[2]
	if _, ok := cli.LookupCommand("template " + sub); !ok {
		log.Fatalf("unknown template command %q; use kontora template -h", sub)
	}
	fs := newFlagSet("template " + sub)
	configPath, ticketsDir := addStoreFlags(fs)
	urlFlag, tokenFlag := addRemoteFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	var path, status, agent, parent *string
	var inputs templateInputFlags
	if sub == "preview" {
		path = fs.String("path", "", "repository path on the daemon host")
		status = fs.String("status", "", "initial status, open or todo (defaults to open)")
		agent = fs.String("agent", "", "agent name, or \"none\"")
		parent = fs.String("parent", "", "id of the epic to file this ticket under")
		inputs.add(fs, "input as ID=VALUE (repeatable)", "text input from a local file as ID=PATH (repeatable)")
	}
	maxArgs := 1
	if sub == "list" {
		maxArgs = 0
	}
	pos := parseArgs(fs, os.Args[3:], maxArgs)
	if maxArgs == 1 && len(pos) == 0 {
		log.Fatalf("usage: kontora template %s TEMPLATE", sub)
	}
	remoteMode := remoteModeSelected(*urlFlag)
	client := daemonClientWithConfig(*urlFlag, *tokenFlag, func() *config.Config {
		return mustLoadStoreConfig(*configPath, *ticketsDir)
	})
	info, err := client.Config()
	if err != nil {
		log.Fatal(err)
	}
	switch sub {
	case "list":
		if *asJSON {
			printJSON(info.Templates)
			return
		}
		if err := cli.PrintTemplateList(os.Stdout, info.Templates); err != nil {
			log.Fatal(err)
		}
	case "show":
		detail, err := cli.FindTemplate(info, pos[0])
		if err != nil {
			log.Fatal(err)
		}
		if *asJSON {
			printJSON(detail)
			return
		}
		if err := cli.PrintTemplate(os.Stdout, detail); err != nil {
			log.Fatal(err)
		}
	case "preview":
		req, _ := templateRequest(client, info, remoteMode, pos[0], *path, *status, *agent, *parent, inputs.values)
		preview, err := client.PreviewTemplateTicket(req)
		if err != nil {
			log.Fatal(err)
		}
		if *asJSON {
			printJSON(preview)
			return
		}
		if err := cli.PrintTemplatePreview(os.Stdout, preview); err != nil {
			log.Fatal(err)
		}
	}
}

// remoteModeSelected reports whether the command targets an explicit remote
// daemon, where local paths mean nothing.
func remoteModeSelected(url string) bool {
	return url != "" || os.Getenv(cli.AssistantThreadEnv) != ""
}

func templateRequest(client *remote.Client, info web.ConfigInfo, remoteMode bool, id, path, status, agent, parent string, values []cli.TemplateInputValue) (web.TemplateTicketRequest, map[string]cli.LocalFile) {
	detail, err := cli.FindTemplate(info, id)
	if err != nil {
		log.Fatal(err)
	}
	inputs, files, err := cli.TemplateInputs(detail, values, client)
	if err != nil {
		log.Fatal(err)
	}
	if path == "" && !remoteMode && !templateSetsCheckout(detail, inputs) && parent == "" {
		// The local daemon shares this machine, so the current repository
		// is a meaningful default. A remote daemon needs a path on its host.
		if root, err := cli.GitRoot(); err == nil {
			path = root
		}
	}
	return web.TemplateTicketRequest{Template: id, Path: path, Status: status, Agent: agent, Parent: parent, Inputs: inputs}, files
}

func templateSetsCheckout(detail cli.TemplateDetail, inputs map[string]json.RawMessage) bool {
	for _, def := range detail.Inputs() {
		if _, ok := inputs[def.ID]; ok && config.IsCheckoutInput(def.Type) {
			return true
		}
	}
	return false
}

// createFromTemplate previews, then creates with the reviewed token. It
// never falls back to ordinary creation and never retries an uncertain write.
func createFromTemplate(client *remote.Client, req web.TemplateTicketRequest, files map[string]cli.LocalFile, quiet bool) string {
	preview, err := client.PreviewTemplateTicket(req)
	if err != nil {
		log.Fatal(err)
	}
	if len(preview.Blockers) > 0 {
		log.Fatalf("cannot create the ticket: %s", strings.Join(preview.Blockers, "; "))
	}
	if len(req.Fields) != 0 {
		// Compare on the wire: JSON decodes an integer in a map as float64.
		want, _ := json.Marshal(req.Fields)
		got, _ := json.Marshal(preview.Fields)
		if preview.PreviewToken == "" || preview.SchemaRevision != req.SchemaRevision || !bytes.Equal(want, got) {
			log.Fatal("template preview did not confirm the requested ticket fields and schema")
		}
	}
	if !quiet {
		for _, warning := range preview.Warnings {
			fmt.Fprintln(os.Stderr, "warning:", warning)
		}
	}
	// Only creation sends file bytes. An upload with no ticket expires.
	if err := cli.AttachTemplateFiles(req.Inputs, files, client); err != nil {
		log.Fatal(err)
	}
	req.PreviewToken = preview.PreviewToken
	info, err := client.CreateTemplateTicket(req)
	if err != nil {
		if remote.IsCreationUncertain(err) {
			log.Fatalf("creation result unknown: %v. Check the board before you run the command again", err)
		}
		log.Fatal(err)
	}
	return info.ID
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		log.Fatal(err)
	}
}
