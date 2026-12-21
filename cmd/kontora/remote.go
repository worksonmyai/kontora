package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/web"
)

// cmdRelease has no offline mode. Deployment receipts deliberately take no
// ticket: one accepted event may release multiple present or future waits.
func cmdRelease() {
	fs := newFlagSet("release")
	configPath := fs.String("config", defaultConfigPath(), "path to config file")
	urlFlag, tokenFlag := addRemoteFlags(fs)
	executionID := fs.String("execution-id", "", "inspected execution ID")
	waitID := fs.String("wait-id", "", "inspected wait ID")
	revision := fs.String("revision", "", "inspected state revision")
	requestID := fs.String("request-id", "", "Unique per manual release on this board. Reuse only for an identical retry.")
	reason := fs.String("reason", "", "manual release reason")
	var port string
	fs.Func("port", "Outgoing graph port. Required for plugin waits; omit for human and deployment releases.", func(value string) error {
		if value == "" {
			return fmt.Errorf("port must not be empty")
		}
		port = value
		return nil
	})
	repo := fs.String("repo", "", "repository path on the daemon host")
	environment := fs.String("environment", "", "deployment environment")
	commit := fs.String("rev", "", "full commit ID actually deployed")
	eventID := fs.String("event-id", "", "stable deployment event ID")
	id := parseTicketFlags(fs, os.Args[2:])
	deployment := *repo != "" || *environment != "" || *commit != "" || *eventID != ""
	if deployment {
		if id != "" || *executionID != "" || *waitID != "" || *revision != "" || *requestID != "" || *reason != "" || port != "" {
			log.Fatal("deployment release takes no ticket or manual release flags")
		}
		rejectBulkFromStage("release")
		req := web.DeploymentReleaseRequest{Repository: *repo, Environment: *environment, Commit: *commit, EventID: *eventID}
		if err := req.Validate(); err != nil {
			log.Fatal(err)
		}
		receipt, err := daemonClient(*configPath, *urlFlag, *tokenFlag).DeploymentRelease(req)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(os.Stdout, receipt.ID)
		return
	}
	if id == "" {
		log.Fatal("usage: kontora release TICKET --execution-id ID --wait-id ID --revision N --request-id ID --reason TEXT [--port PORT]")
	}
	rejectSelfMove("release", id)
	req, err := cli.ParseWorkflowRelease(*executionID, *waitID, *revision, *requestID, *reason, port)
	if err != nil {
		log.Fatal(err)
	}
	rc := daemonClient(*configPath, *urlFlag, *tokenFlag)
	// Resolve prefixes through the daemon, including archived tickets.
	resolved := mustResolveRemote(rc, id)
	receipt, err := rc.WorkflowRelease(resolved, req)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprintln(os.Stdout, receipt.ID)
}

// printRemoteList fetches all daemon tickets and applies the shared listing filters.
func printRemoteList(w io.Writer, rc *remote.Client, opts cli.ListOpts) error {
	var tickets []web.TicketInfo
	var err error
	if opts.FieldQuery.Active() {
		tickets, err = rc.ListTicketsWithFields(context.Background(), true, opts.FieldQuery)
	} else {
		tickets, _, err = rc.ListAllTickets()
	}
	if err != nil {
		return err
	}
	return cli.RenderList(remoteListing(tickets, opts), w, opts)
}

// remoteListing filters daemon rows without recalculating readiness. The daemon
// can resolve dependencies in secondary folders that are absent from the listing.
func remoteListing(tickets []web.TicketInfo, opts cli.ListOpts) cli.Listing {
	items := make([]cli.ListItem, 0, len(tickets))
	for _, t := range tickets {
		items = append(items, remoteListItem(t))
	}
	return cli.FilterList(items, opts)
}

// remoteListItem projects a daemon ticket payload onto the shared row. The
// daemon resolves the project name, because only it has the config.
func remoteListItem(t web.TicketInfo) cli.ListItem {
	return cli.ListItem{
		ID:              t.ID,
		Title:           t.Title,
		Status:          t.Status,
		ExecutionActive: t.IsRunning(),
		Kontora:         t.Kontora,
		Path:            t.Path,
		Project:         t.Project,
		Pipeline:        t.Pipeline,
		Stage:           t.Stage,
		Agent:           t.Agent,
		CreatedAt:       t.CreatedAt,
		StartedAt:       t.StartedAt,
		CompletedAt:     t.FinishedAt,
		Deps:            refIDs(t.Deps),
		Links:           refIDs(t.Links),
		Parent:          refID(t.Parent),
		Kind:            t.Kind,
		EpicExecution:   t.EpicExecution,
		ChildOrder:      t.ChildOrder,
		Branch:          t.Branch,
		BaseBranch:      t.BaseBranch,
		ScheduledAt:     t.ScheduledAt,
		WaitingForInput: t.WaitingForInput,
		WaitingSince:    t.WaitingSince,
		WaitingTool:     t.WaitingTool,
		WaitingQuestion: t.WaitingQuestion,
		Ready:           t.Ready,
		Blockers:        t.Blockers,
		Fields:          t.Fields,
	}
}

func refIDs(refs []web.TicketRef) []string {
	if len(refs) == 0 {
		return nil
	}
	ids := make([]string, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}
	return ids
}

func refID(ref *web.TicketRef) string {
	if ref == nil {
		return ""
	}
	return ref.ID
}

// printRemoteTicket renders a single ticket for remote `view`.
func printRemoteTicket(w io.Writer, t web.TicketInfo) {
	fmt.Fprintf(w, "ID:       %s\n", t.ID)
	fmt.Fprintf(w, "Title:    %s\n", t.Title)
	fmt.Fprintf(w, "Status:   %s\n", t.Status)
	if t.Stage != "" && t.GraphDefinition == nil && t.GraphExecution == nil {
		fmt.Fprintf(w, "Stage:    %s\n", t.Stage)
	}
	if t.Pipeline != "" {
		fmt.Fprintf(w, "Pipeline: %s\n", t.Pipeline)
	}
	cli.PrintRemoteWorkflow(w, t.ID, t.Stage, t.GraphDefinition, t.GraphExecution)
	if t.Agent != "" {
		fmt.Fprintf(w, "Agent:    %s\n", t.Agent)
	}
	if t.Path != "" {
		fmt.Fprintf(w, "Path:     %s\n", t.Path)
	}
	if t.Branch != "" {
		fmt.Fprintf(w, "Branch:   %s\n", t.Branch)
	}
	if t.ScheduledAt != "" {
		fmt.Fprintf(w, "Starts:   %s\n", cli.FormatSchedule(t.ScheduledAt))
	}
	if t.LastError != "" {
		fmt.Fprintf(w, "Error:    %s\n", t.LastError)
	}
	if strings.TrimSpace(t.Body) != "" {
		fmt.Fprintf(w, "\n%s\n", strings.TrimRight(t.Body, "\n"))
	}
}

// printRemoteConfig renders the daemon's pipelines and agents for remote `config`.
func printRemoteConfig(w io.Writer, cfg web.ConfigInfo) {
	fmt.Fprintf(w, "Default agent: %s\n", dash(cfg.DefaultAgent))
	fmt.Fprintf(w, "Branch prefix: %s\n", dash(cfg.BranchPrefix))

	agents := append([]string(nil), cfg.Agents...)
	sort.Strings(agents)
	fmt.Fprintf(w, "\nAgents: %s\n", strings.Join(agents, ", "))

	fmt.Fprintln(w, "\nPipelines:")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, p := range cfg.PipelineInfos {
		if p.GraphDefinition != nil {
			fmt.Fprintf(tw, "  %s\tgraph · entry %s · %d nodes\n", p.Name, p.GraphDefinition.Entry, len(p.GraphDefinition.Nodes))
		} else {
			fmt.Fprintf(tw, "  %s\t%s\n", p.Name, strings.Join(p.Stages, " -> "))
		}
	}
	_ = tw.Flush()

	if len(cfg.CustomStatuses) > 0 {
		fmt.Fprintf(w, "\nCustom statuses: %s\n", strings.Join(cfg.CustomStatuses, ", "))
	}
}

func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
