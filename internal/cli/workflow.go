package cli

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

// WorkflowRestart requires the daemon: only it can inspect invocation journals
// and release execution reservations safely. There is no disk-only fallback.
func WorkflowRestart(cfg *config.Config, id string) error {
	client, err := LocalClient(cfg)
	if err != nil {
		return err
	}
	return client.WorkflowRestart(id)
}

// WorkflowRestartFrom previews and applies a selected-node restart through
// one daemon. It never falls back to entry restart.
func WorkflowRestartFrom(w io.Writer, client *remote.Client, id, node string) (string, error) {
	preview, err := previewWorkflowRestart(w, client, id, node)
	if err != nil {
		return "", err
	}
	info, err := client.WorkflowRestartFrom(id, web.WorkflowRestartFromRequest{Node: node, PreviewToken: preview.PreviewToken})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("workflow restarted at %s (%s)", node, info.Status), nil
}

// WorkflowRestartPreview shows the restart plan without applying it.
func WorkflowRestartPreview(w io.Writer, client *remote.Client, id, node string) error {
	_, err := previewWorkflowRestart(w, client, id, node)
	return err
}

func previewWorkflowRestart(w io.Writer, client *remote.Client, id, node string) (web.WorkflowRestartPreview, error) {
	preview, err := client.WorkflowRestartPreview(id, node)
	if err != nil {
		return web.WorkflowRestartPreview{}, err
	}
	exits := make([]string, 0, len(preview.Exits))
	for _, exit := range preview.Exits {
		exits = append(exits, exit.Port+" -> "+exit.To)
	}
	var plan strings.Builder
	fmt.Fprintf(&plan, "start:  %s (%s)\nexits:  %s\n", preview.Node, preview.NodeType, strings.Join(exits, ", "))
	if preview.First != "" && preview.First != preview.Node {
		fmt.Fprintf(&plan, "first:  %s (%s)\n", preview.First, preview.FirstType)
	}
	for _, warning := range preview.Warnings {
		fmt.Fprintf(&plan, "warning: %s\n", warning)
	}
	_, err = io.WriteString(w, plan.String())
	return preview, err
}

// Releases never fall back to offline ticket writes: receipt acceptance and
// per-wait replay belong to the daemon, even when it is on localhost.
func WorkflowRelease(cfg *config.Config, id string, req web.WorkflowReleaseRequest) (*ticket.WorkflowReceipt, error) {
	client, err := LocalClient(cfg)
	if err != nil {
		return nil, err
	}
	return client.WorkflowRelease(id, req)
}

func DeploymentRelease(cfg *config.Config, req web.DeploymentReleaseRequest) (*ticket.WorkflowReceipt, error) {
	client, err := LocalClient(cfg)
	if err != nil {
		return nil, err
	}
	return client.DeploymentRelease(req)
}

func ParseWorkflowRelease(executionID, waitID, revision, requestID, reason, port string) (web.WorkflowReleaseRequest, error) {
	req := web.WorkflowReleaseRequest{ExecutionID: executionID, WaitID: waitID, RequestID: requestID, Reason: reason, Port: port}
	if err := req.Validate(); err != nil {
		return req, err
	}
	if revision == "" {
		return req, fmt.Errorf("release requires --revision from the inspected wait")
	}
	n, err := strconv.ParseUint(revision, 10, 64)
	if err != nil {
		return req, fmt.Errorf("invalid workflow revision %q: expected an unsigned 64-bit integer", revision)
	}
	req.Revision = n
	return req, nil
}

// PrintWorkflow renders shared projections without treating definition order as
// progress. Transitions are the actual selected edges, including repetitions.
func PrintWorkflow(w io.Writer, id, stage string, definition *app.GraphDefinitionView, execution *app.GraphExecutionView) {
	printWorkflow(w, id, stage, definition, execution, false)
}

// PrintRemoteWorkflow includes a URL placeholder in plugin release templates.
func PrintRemoteWorkflow(w io.Writer, id, stage string, definition *app.GraphDefinitionView, execution *app.GraphExecutionView) {
	printWorkflow(w, id, stage, definition, execution, true)
}

func printWorkflow(w io.Writer, id, stage string, definition *app.GraphDefinitionView, execution *app.GraphExecutionView, remoteView bool) {
	if definition == nil && execution == nil {
		return
	}
	if definition != nil {
		fmt.Fprintf(w, "workflow:  graph (entry %s)\n", definition.Entry)
	}
	if execution == nil {
		fmt.Fprintln(w, "execution: not started")
		if stage != "" {
			fmt.Fprintf(w, "stored node: %s\n", stage)
		}
		printWorkflowNodes(w, definition)
		fmt.Fprintln(w, "Edges (definition):")
		for _, edge := range definition.Edges {
			fmt.Fprintf(w, "  %s.%s -> %s\n", edge.From.Node, edge.From.Port, edge.To)
		}
		return
	}
	fmt.Fprintf(w, "execution: %s (revision %d)\n", execution.ExecutionID, execution.Revision)
	fmt.Fprintf(w, "node:      %s\n", execution.CurrentNode)
	if execution.CurrentTemplate != "" {
		fmt.Fprintf(w, "template:  %s\n", execution.CurrentTemplate)
	}
	fmt.Fprintf(w, "visit:     %d (%s)\n", execution.Visit, execution.VisitID)
	if execution.HasAttempt() {
		fmt.Fprintf(w, "attempt:   %d (within this visit)\n", execution.Attempt+1)
	}
	if r := execution.WorkResult; r != nil {
		fmt.Fprintf(w, "work:      %s · visit %s · invocation %s · %s", r.NodeID, r.VisitID, r.InvocationID, r.Outcome)
		if r.Verdict != "" {
			fmt.Fprintf(w, " · verdict %s", r.Verdict)
		}
		fmt.Fprintln(w)
	}
	printWorkflowWait(w, id, definition, execution, remoteView)
	printWorkflowTrace(w, execution)
	if definition != nil {
		printWorkflowNodes(w, definition)
	}
}

// QuoteShellArg prevents expansion when an operator copies a generated command.
func QuoteShellArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// PluginWaitRelease groups each option with its value so the TUI can wrap
// the template at 60 columns without clipping UUIDs.
func PluginWaitRelease(id string, definition *app.GraphDefinitionView, execution *app.GraphExecutionView) (command []string, ports []string) {
	wait := execution.Wait
	if definition == nil || wait == nil || wait.Phase != "pending" || wait.Disarmed || !ticket.IsPluginWaitKind(wait.Kind) ||
		(!wait.Deadline.IsZero() && !time.Now().Before(wait.Deadline)) {
		return nil, nil
	}
	for _, edge := range definition.Edges {
		if edge.From.Node == wait.NodeID {
			ports = append(ports, edge.From.Port)
		}
	}
	if len(ports) == 0 {
		return nil, nil
	}
	return []string{
		"kontora release",
		"--execution-id " + QuoteShellArg(execution.ExecutionID),
		"--wait-id " + QuoteShellArg(wait.ID),
		fmt.Sprintf("--revision %d", execution.Revision),
		"--request-id REQUEST",
		"--reason REASON",
		"--port PORT",
		"-- " + QuoteShellArg(id),
	}, ports
}

const PluginWaitReleaseInstructions = "Choose a listed port for PORT.\n" +
	"Replace REQUEST with a unique request ID.\n" +
	"Replace REASON with a shell-quoted reason."

func printWorkflowWait(w io.Writer, id string, definition *app.GraphDefinitionView, execution *app.GraphExecutionView, remoteView bool) {
	if wait := execution.Wait; wait != nil {
		fmt.Fprintf(w, "Waiting:   %s (%s, wait %s)\n", wait.Kind, wait.Phase, wait.ID)
		if wait.Disarmed {
			now := time.Now()
			switch {
			case wait.Phase == "probing":
				fmt.Fprintln(w, "progress:  Disarmed. Wait for the probe to stop, then inspect the ticket again.")
			case wait.Phase == "recovery_required":
				fmt.Fprintln(w, "progress:  Disarmed. Use daemon-backed retry to check whether the previous probe stopped.")
			case wait.Phase != "pending" && wait.Phase != "ready":
				fmt.Fprintln(w, "progress:  Disarmed. Inspect the wait before retrying.")
			case wait.Phase == "pending" && ticket.IsPluginWaitKind(wait.Kind) && !wait.Deadline.IsZero() && !now.Before(wait.Deadline):
				fmt.Fprintln(w, "progress:  Disarmed. The plugin wait deadline expired. Only the timeout edge remains for retry; no more probes will run.")
				fmt.Fprintln(w, "Let any saved transition or accepted release finish before deciding what to do.")
				if wait.PluginRetryBlockedByDeadline(now) {
					fmt.Fprintln(w, "Retry requires the last recorded probe to have returned without error. To start over, use workflow-restart.")
					fmt.Fprintln(w, "Restart starts at the workflow entry and can repeat earlier actions.")
				} else {
					fmt.Fprintln(w, "The last recorded probe returned without error. Use retry after resolving the cause.")
				}
			default:
				fmt.Fprintln(w, "progress:  Disarmed. Use retry after resolving the cause.")
			}
		}
		printWaitEvidence(w, wait, true)
		fmt.Fprintf(w, "wakes:     %d", execution.WakeCount)
		if definition != nil {
			for _, node := range definition.Nodes {
				if node.ID == execution.CurrentNode && node.Wake != nil {
					fmt.Fprintf(w, "/%d", node.Wake.Max)
				}
			}
		}
		fmt.Fprintln(w)
		if wait.Kind == "human" {
			fmt.Fprintf(w, "release:   kontora release --execution-id %s --wait-id %s --revision %d --request-id REQUEST --reason REASON TICKET_ID\n", execution.ExecutionID, wait.ID, execution.Revision)
		}
		if wait.Kind == "deployment" {
			fmt.Fprintf(w, "release:   kontora release --repo REPO --environment %s --rev DEPLOYED_FULL_COMMIT --event-id EVENT_ID (required commit %s)\n", QuoteShellArg(wait.Environment), wait.RequiredCommit)
		}
		if command, ports := PluginWaitRelease(id, definition, execution); len(command) > 0 {
			if remoteView {
				command = slices.Insert(command, 1, "--url URL")
			}
			fmt.Fprintf(w, "release template: %s\nports:     %s\n%s\n", strings.Join(command, " "), strings.Join(ports, ", "), PluginWaitReleaseInstructions)
			if remoteView {
				fmt.Fprintln(w, "Replace URL with the daemon URL used for kontora view.")
				fmt.Fprintln(w, "Use the same authentication options as kontora view.")
			}
		}
	}
	if execution.Wake != nil {
		fmt.Fprintf(w, "wake:      %s (count %d)\n", execution.Wake.Reason, execution.Wake.Count)
	}
}

func printWaitEvidence(w io.Writer, wait *ticket.WorkflowWait, current bool) {
	if !wait.Deadline.IsZero() {
		fmt.Fprintf(w, "deadline:  %s\n", wait.Deadline.Format(time.RFC3339Nano))
	}
	if !wait.Until.IsZero() {
		fmt.Fprintf(w, "until:     %s\n", wait.Until.Format(time.RFC3339Nano))
	}
	if wait.Poll > 0 {
		fmt.Fprintf(w, "poll interval: %s\n", wait.Poll)
	}
	plugin := ticket.IsPluginWaitKind(wait.Kind)
	nextPoll := wait.NextPoll
	if plugin {
		nextPoll = wait.PluginNextPoll()
	}
	if current && !nextPoll.IsZero() {
		fmt.Fprintf(w, "next poll: %s (completed polls %d)\n", nextPoll.Format(time.RFC3339Nano), wait.PollCount)
	} else if plugin || wait.PollCount != 0 {
		fmt.Fprintf(w, "polls:     %d completed\n", wait.PollCount)
	}
	if wait.Next != "" {
		fmt.Fprintf(w, "next:      %s\n", wait.Next)
	}
	output := wait.Output
	if plugin {
		if wait.ProbeSummary != "" {
			fmt.Fprintf(w, "summary:   %s\n", wait.ProbeSummary)
		}
		output = wait.PluginOutput()
	}
	if output != "" {
		fmt.Fprintf(w, "output:    %s\n", output)
	}
	if wait.ProbeError != "" {
		fmt.Fprintf(w, "probe error: %s\n", wait.ProbeError)
	}
	if wait.OutputTruncated {
		if plugin {
			fmt.Fprintln(w, "Probe output was truncated to fit the 16 KiB limit.")
		} else {
			fmt.Fprintln(w, "output:    truncated; inspect the probe log")
		}
	}
	if wait.LogPath != "" {
		fmt.Fprintf(w, "probe log: %s\n", wait.LogPath)
	}
}

func printRetainedWait(w io.Writer, wait *ticket.WorkflowWait) {
	fmt.Fprintf(w, "Historical wait: %s (%s, node %s, wait %s)\n", wait.Kind, wait.Phase, wait.NodeID, wait.ID)
	printWaitEvidence(w, wait, false)
}

func printWorkflowTrace(w io.Writer, execution *app.GraphExecutionView) {
	for i := range execution.WaitHistory {
		printRetainedWait(w, &execution.WaitHistory[i])
	}
	for _, loop := range execution.Loops {
		note := ""
		if loop.Exhausted {
			note = " (exhausted)"
		}
		limit := "unknown"
		if loop.Max > 0 {
			limit = strconv.Itoa(loop.Max)
		}
		fmt.Fprintf(w, "loop:      %s %d/%s%s\n", loop.NodeID, loop.Used, limit, note)
	}
	for _, previous := range execution.PreviousExecutions {
		fmt.Fprintf(w, "Previous execution: %s\n", previous.ExecutionID)
		if previous.Wait != nil {
			printRetainedWait(w, previous.Wait)
		}
		for i := range previous.WaitHistory {
			printRetainedWait(w, &previous.WaitHistory[i])
		}
		for _, edge := range previous.Transitions {
			fmt.Fprintf(w, "  %s.%s -> %s (revision %d)\n", edge.From, edge.Port, edge.To, edge.Revision)
		}
		printWorkflowOverrides(w, previous.ExecutionID, previous.Overrides)
	}
	printWorkflowOverrides(w, execution.ExecutionID, execution.Overrides)
	edges := execution.Transitions
	if len(edges) == 0 {
		edges = execution.SelectedEdges
	}
	if len(edges) > 0 {
		fmt.Fprintln(w, "Transitions:")
		for _, edge := range edges {
			fmt.Fprintf(w, "  %s.%s -> %s (revision %d", edge.From, edge.Port, edge.To, edge.Revision)
			if edge.LoopCount > 0 {
				fmt.Fprintf(w, ", loop count %d", edge.LoopCount)
			}
			fmt.Fprintln(w, ")")
		}
	}
}

func printWorkflowOverrides(w io.Writer, executionID string, overrides []ticket.GraphOverride) {
	if len(overrides) == 0 {
		return
	}
	fmt.Fprintf(w, "Operator overrides for execution %s:\n", executionID)
	for _, override := range overrides {
		from := override.From
		if from == "" {
			from = "(no stored node)"
		}
		fmt.Fprintf(w, "  %s: %s -> %s (revision %d)\n", override.Kind, from, override.To, override.Revision)
	}
}

// ArtifactNodeSettings renders the public recipe, not the agent's prompt.
func ArtifactNodeSettings(node app.GraphNodeView) string {
	var s strings.Builder
	fmt.Fprintf(&s, "%q", node.Title)
	if node.AgentSource != "" {
		fmt.Fprintf(&s, " agent_source %s", node.AgentSource)
		if node.Agent != "" {
			fmt.Fprintf(&s, " agent %s", node.Agent)
		}
	}
	if node.Template != "" {
		fmt.Fprintf(&s, " template %s", node.Template)
	}
	if node.Style != "" {
		fmt.Fprintf(&s, " style %s", node.Style)
	}
	fmt.Fprintf(&s, " runtime %s", node.Runtime)
	if node.Format != "" {
		fmt.Fprintf(&s, " format %s", node.Format)
	}
	return s.String()
}

func printWorkflowNodes(w io.Writer, definition *app.GraphDefinitionView) {
	fmt.Fprintln(w, "Nodes (definition order):")
	for _, node := range definition.Nodes {
		fmt.Fprintf(w, "  %s (%s)", node.ID, node.Type)
		if node.Type == "artifact" {
			fmt.Fprintf(w, " %s", ArtifactNodeSettings(node))
		} else if node.Template != "" {
			fmt.Fprintf(w, " template %s", node.Template)
		}
		if node.Type == "loop" {
			fmt.Fprintf(w, " max %d", node.Max)
		}
		if node.Type == "action" {
			fmt.Fprintf(w, " mode %s, timeout %s", node.Mode, node.Timeout)
		}
		if node.Status != "" {
			fmt.Fprintf(w, " status %s", node.Status)
		}
		fmt.Fprintln(w)
	}
}
