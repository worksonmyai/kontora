package cli

import (
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
)

const (
	docsBaseURL       = "https://worksonmyai.github.io/kontora"
	GettingStartedURL = docsBaseURL + "/getting-started/"
	CLIReferenceURL   = docsBaseURL + "/cli/"
)

var pluginHelpGroups = []struct {
	title, guide string
	commands     []string
}{
	{"Develop and test locally", "Build an API 2 package", []string{"new", "schema", "check", "describe", "lint", "test", "dev", "diff", "call"}},
	{"Inspect and reload the daemon", "Validate and enable", []string{"list", "catalog", "inspect", "permissions", "logs", "reload"}},
	{"Run commands", "Run a command", []string{"run", "request", "jobs", "job", "cancel-job"}},
	{"Diagnose attempts", "Inspect plugin attempts", []string{"history", "failures", "trace", "explain"}},
	{"Recover deliveries", "Recover event delivery", []string{"deliveries", "redeliver", "resolve-delivery"}},
	{"Manage local packages", "Manage installed packages", []string{"pack", "verify", "install", "installed", "app", "dependencies", "disable", "uninstall", "export", "import", "rollback"}},
	{"Manage offline state", "Preview a package and migrate state", []string{"state"}},
}

// LookupCommand finds a verb in the command table. A two-word name such as
// "config edit" names a subcommand.
func LookupCommand(name string) (Command, bool) {
	parent, child, nested := strings.Cut(name, " ")
	for _, cmd := range Commands {
		if cmd.Name != parent {
			continue
		}
		if !nested {
			return cmd, true
		}
		for _, sub := range cmd.Subcommands {
			if sub.Name == child {
				return sub, true
			}
		}
	}
	return Command{}, false
}

// WriteCommandHelp prints usage without constructing the command's runtime parser.
func WriteCommandHelp(w io.Writer, name string) bool {
	switch name {
	case "plugin state inspect", "plugin state migrate":
		name = "plugin state"
	}
	cmd, ok := LookupCommand(name)
	if !ok {
		return false
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(w)
	for _, f := range cmd.AllFlags() {
		for _, alias := range []string{f.Name, f.Short} {
			if alias == "" {
				continue
			}
			if f.TakesValue() {
				desc := f.Desc
				if len(f.Choices) > 0 {
					desc += ": " + strings.Join(f.Choices, ", ")
				}
				fs.String(alias, "", desc+" (`"+f.Value+"`)")
			} else {
				fs.Bool(alias, false, f.Desc)
			}
		}
	}
	WriteUsage(fs)
	return true
}

// WriteUsage prints `kontora VERB -h` for the verb fs is named after, to fs's
// output. Go's default lists only the flags, so a reader could not tell which
// positional comes first, as in `dep`, or that the verb has subcommands.
func WriteUsage(fs *flag.FlagSet) {
	w, name := fs.Output(), fs.Name()
	cmd, ok := LookupCommand(name)
	if !ok {
		fmt.Fprintf(w, "Usage of %s:\n", name)
		fs.PrintDefaults()
		return
	}
	if name == "supervisor" {
		fmt.Fprintf(w, "Usage: kontora supervisor <command> [flags]\n\n%s\n\n%s\n\nFlags:\n", cmd.Desc, supervisorCommands)
		fs.PrintDefaults()
		WriteUsageFooter(w, name)
		return
	}
	hasFlags := false
	fs.VisitAll(func(*flag.Flag) { hasFlags = true })
	synopsis := []string{"kontora", name}
	if hasFlags {
		synopsis = append(synopsis, "[flags]")
	}
	if cmd.TicketID {
		synopsis = append(synopsis, "TICKET_ID")
	}
	if cmd.Args != "" {
		synopsis = append(synopsis, cmd.Args)
	}
	fmt.Fprintf(w, "Usage: %s\n\n%s\n", strings.Join(synopsis, " "), cmd.Desc)
	if name == "plugin" {
		fmt.Fprintln(w, "\nUse kontora help plugin COMMAND for flags and the matching guide.")
		for _, group := range pluginHelpGroups {
			fmt.Fprintf(w, "\n%s:\n", group.title)
			for _, child := range group.commands {
				sub, _ := LookupCommand("plugin " + child)
				fmt.Fprintf(w, "  %-16s %s\n", child, sub.Desc)
			}
		}
	} else if len(cmd.Subcommands) > 0 {
		fmt.Fprintf(w, "\nCommands:\n")
		for _, sub := range cmd.Subcommands {
			fmt.Fprintf(w, "  %-10s %s\n", sub.Name, sub.Desc)
		}
	}
	if hasFlags {
		fmt.Fprintf(w, "\nFlags:\n")
		fs.PrintDefaults()
	}
	switch name {
	case "new":
		fmt.Fprintln(w, "\nUse --status open for a draft. Ordinary unscheduled tickets default to todo and can start immediately.")
		fmt.Fprintln(w, "With --template ID, omit TITLE. Templates and epics default to open.")
	case "init":
		fmt.Fprintln(w, "\nFor ordinary tickets, local init asks for status. Remote init defaults to todo and clears any schedule. Use --status open to keep a draft.")
	case "plugin", "plugin new", "plugin check", "plugin describe", "plugin schema", "plugin test":
		fmt.Fprintln(w, "\nOffline example: kontora skills show plugins 'Test a workflow action'")
	case "plugin app", "plugin install", "plugin installed", "plugin dependencies", "plugin disable", "plugin uninstall", "plugin export", "plugin import", "plugin rollback", "plugin state":
		fmt.Fprintln(w, "\nLocal operation only. Kontora refuses this command when KONTORA_URL is set.")
	case "plugin call":
		fmt.Fprintln(w, "\nUse package:PATH for a single API 2 file. For commands and views, use plugin test instead.")
		fmt.Fprintln(w, "Fixtures: kontora skills show plugins 'Test a callback offline'")
	case "workflow-simulate":
		fmt.Fprintln(w, "\nExample: kontora workflow-simulate --recipe implement-test-review --preflight")
		fmt.Fprintln(w, "Scenarios: kontora skills show pipelines 'Starter graph and offline simulation'")
	}
	WriteUsageFooter(w, name)
	refuseOwnTicket := cmd.RefuseOwnTicket
	switch name {
	case "done", "cancel", "move", "pause", "retry", "skip", "set-stage", "schedule", "workflow-restart":
		refuseOwnTicket = true
	case "release":
		fmt.Fprintln(w, "\nA stage agent cannot release its own wait or publish deployment receipts.")
	case "archive", "plugin run", "plugin cancel-job", "plugin redeliver", "plugin resolve-delivery", "plugin app", "plugin install", "plugin disable", "plugin uninstall", "plugin export", "plugin import":
		fmt.Fprintln(w, "\nThis command is not available to stage agents.")
	}
	if refuseOwnTicket {
		fmt.Fprintln(w, "\nA stage agent cannot use this command on its own ticket.")
	}
}

func WriteUsageFooter(w io.Writer, name string) {
	verb, sub, _ := strings.Cut(name, " ")
	section := verb
	if verb == "plugin" && sub != "" {
		for _, group := range pluginHelpGroups {
			if slices.Contains(group.commands, sub) {
				fmt.Fprintf(w, "\nGuide: kontora skills show plugins '%s'\n", group.guide)
				break
			}
		}
	}
	if verb == "automation" {
		section = name
	}
	fmt.Fprintf(w, "\nReference: kontora skills show cli %q\nDocs: %s\n", "kontora "+section, commandDocsURL(verb, sub))
}

func commandDocsURL(verb, sub string) string {
	switch verb {
	case "setup", "start", "doctor":
		return GettingStartedURL
	case "new", "update":
		return docsBaseURL + "/tickets/"
	case "config":
		return docsBaseURL + "/configuration/"
	case "workflow-simulate":
		return docsBaseURL + "/configuration/#workflow-graphs"
	case "completion":
		return docsBaseURL + "/configuration/#shell-completions"
	case "automation":
		return docsBaseURL + "/automations/"
	case "plugin":
		switch sub {
		case "new", "check", "call", "describe", "schema", "test", "dev", "lint", "diff":
			return docsBaseURL + "/plugin-development/"
		default:
			return docsBaseURL + "/plugins/"
		}
	default:
		return CLIReferenceURL
	}
}
