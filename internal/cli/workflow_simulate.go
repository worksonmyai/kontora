package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/ticket"
)

type WorkflowSimulationOptions struct {
	Recipe, Config, Pipeline, Scenario, Ticket string
	Preflight                                  bool
}

// WorkflowSimulate reads only explicitly selected input files and writes the
// report to out. It does not construct a daemon/client, store, or runner.
func WorkflowSimulate(out io.Writer, opts WorkflowSimulationOptions) error {
	if opts.Preflight == (opts.Scenario != "") {
		return fmt.Errorf("select exactly one of --scenario FILE and --preflight")
	}
	if opts.Preflight && opts.Ticket != "" {
		return fmt.Errorf("--ticket requires --scenario")
	}
	graph, catalog, err := simulationGraph(opts)
	if err != nil {
		return err
	}
	report := bufio.NewWriter(out)
	var resultErr error
	if opts.Preflight {
		writePreflightHeader(report, graph)
		result := pipeline.PreflightGraph(graph, catalog, pipeline.GraphPreflightLimit)
		var rejected bool
		var diagnostics int
		for _, d := range result.Diagnostics {
			switch {
			case d.PausedInPlace:
				fmt.Fprintf(report, "Paused at %q: %s\n", d.Node, d.Reason)
			case d.Warning:
				diagnostics++
				fmt.Fprintf(report, "Warning at %q: %s\n", d.Node, d.Reason)
			default:
				diagnostics++
				rejected = true
				fmt.Fprintf(report, "Rejected at %q: %s\n", d.Node, d.Reason)
				if p := d.Producer; p != nil {
					fmt.Fprintf(report, "  Producer %q: %s, exit_code=%d", p.NodeID, p.Outcome, *p.ExitCode)
					if p.Verdict != "" {
						fmt.Fprintf(report, ", verdict=%q", p.Verdict)
					}
					fmt.Fprintln(report)
				} else {
					fmt.Fprintln(report, "  No preceding executable result")
				}
			}
			writeSimulationWitness(report, graph.Entry, d.Path())
			if err := report.Flush(); err != nil {
				return err
			}
		}
		switch {
		case result.Inconclusive:
			if result.Explored < pipeline.GraphPreflightLimit {
				fmt.Fprintln(report, "Preflight inconclusive: could not cover all constrained ticket field values.")
			} else {
				fmt.Fprintf(report, "Preflight inconclusive: exploration cap reached (%d interpreter steps).\n", result.Explored)
			}
			resultErr = errors.New("preflight inconclusive")
		case diagnostics != 0:
			fmt.Fprintf(report, "Preflight found %d diagnostic(s) in %d interpreter steps.\n", diagnostics, result.Explored)
			if rejected {
				resultErr = errors.New("preflight found rejected paths")
			}
		default:
			fmt.Fprintf(report, "Preflight found no rejected paths in %d interpreter steps.\n", result.Explored)
		}
	} else {
		events, err := readWorkflowScenario(opts.Scenario)
		if err != nil {
			return fmt.Errorf("reading scenario: %w", err)
		}
		var source *ticket.Ticket
		if opts.Ticket != "" {
			source, err = ticket.ParseFile(opts.Ticket)
			if err != nil {
				return fmt.Errorf("reading simulation ticket: %w", err)
			}
		} else if len(graph.TicketFields) != 0 {
			return fmt.Errorf("ticket field selection %v requires --ticket FILE", slices.Sorted(maps.Keys(graph.TicketFields)))
		}
		result := pipeline.SimulateGraphForTicket(graph, events, source)
		fmt.Fprintf(report, "Entry: %s\n", graph.Entry)
		writeSimulationEdges(report, result.Transitions)
		for _, binding := range result.Bindings {
			inputs := binding.Inputs
			fmt.Fprintf(report, "Inputs at %q: %s", binding.Node, strings.Join(inputs.Bindings, ", "))
			if inputs.Producer != nil && (inputs.Commit != "" || inputs.Outputs != nil) {
				fmt.Fprintf(report, " (producer %q, visit %s)", inputs.Producer.NodeID, inputs.Producer.VisitID)
			}
			if inputs.Commit != "" {
				fmt.Fprintf(report, " commit=%s", inputs.Commit)
			}
			fmt.Fprintln(report)
		}
		for _, binding := range result.PluginBindings {
			writeSimulationBinding(report, binding)
		}
		fmt.Fprintf(report, "Final: %s (%s, status=%s)", result.Cursor, result.Stop, result.Status)
		if result.Reason != "" {
			fmt.Fprintf(report, ": %s", result.Reason)
		}
		fmt.Fprintln(report)
		if result.Stop == "rejected" {
			resultErr = errors.New("scenario transition rejected")
		}
	}
	if err := report.Flush(); err != nil {
		return err
	}
	return resultErr
}

func simulationGraph(opts WorkflowSimulationOptions) (*config.WorkflowGraph, config.Catalog, error) {
	if opts.Recipe != "" {
		if opts.Config != "" || opts.Pipeline != "" {
			return nil, nil, fmt.Errorf("--recipe cannot be combined with --config or --pipeline")
		}
		if opts.Recipe != graphRecipeName {
			return nil, nil, fmt.Errorf("unknown graph recipe %q (choose %s)", opts.Recipe, graphRecipeName)
		}
		const agent = "synthetic-agent"
		recipe, graph := graphRecipe(agent)
		cfg := config.Config{
			DefaultAgent: agent, TmuxSession: "offline",
			Agents:    map[string]config.Agent{agent: {Binary: agent}},
			Stages:    make(map[string]config.Stage, len(recipe.steps)),
			Pipelines: map[string]config.PipelineDefinition{recipe.name: {Graph: graph}},
		}
		for _, step := range recipe.steps {
			cfg.Stages[step.name] = config.Stage{Prompt: step.prompt}
		}
		if err := (configload.Loader{}).Validate(&cfg); err != nil {
			return nil, nil, fmt.Errorf("validating graph recipe: %w", err)
		}
		return graph, nil, nil
	}
	if opts.Config == "" || opts.Pipeline == "" {
		return nil, nil, fmt.Errorf("select either --recipe NAME or both --config FILE and --pipeline NAME")
	}
	cfg, err := configload.Load(opts.Config)
	if err != nil {
		return nil, nil, err
	}
	definition, ok := cfg.Pipelines[opts.Pipeline]
	if !ok {
		return nil, nil, fmt.Errorf("unknown pipeline %q", opts.Pipeline)
	}
	if !definition.IsGraph() {
		return nil, nil, fmt.Errorf("pipeline %q is not a graph", opts.Pipeline)
	}
	return definition.Graph, cfg.PluginCatalog(), nil
}

func writePreflightHeader(report io.Writer, graph *config.WorkflowGraph) {
	if slices.ContainsFunc(graph.Nodes, config.WorkflowNode.CommandCondition) {
		fmt.Fprintln(report, "Preflight uses only synthetic exit codes 0 and 1 for command conditions.")
	}
	if slices.ContainsFunc(graph.Nodes, func(n config.WorkflowNode) bool { return len(n.Bindings) != 0 }) {
		fmt.Fprintln(report, "Preflight assumes each producer supplies valid data. Use --scenario to test missing or invalid data.")
	}
	for _, node := range graph.Nodes {
		if len(node.Inputs) != 0 {
			fmt.Fprintf(report, "Inputs at %q: %s\n", node.ID, strings.Join(node.Inputs, ", "))
		}
		for _, name := range slices.Sorted(maps.Keys(node.Bindings)) {
			writeSimulationBinding(report, pipeline.GraphScenarioPluginBinding{Node: node.ID, Name: name, Source: node.Bindings[name]})
		}
	}
}

func writeSimulationBinding(w io.Writer, b pipeline.GraphScenarioPluginBinding) {
	fmt.Fprintf(w, "Binding %q at %q: node %q, port %q", b.Name, b.Node, b.Source.Node, b.Source.Port)
	if b.Occurrence != "" {
		fmt.Fprintf(w, " (%s)", b.Occurrence)
	}
	fmt.Fprintln(w)
}

func writeSimulationWitness(w io.Writer, entry string, path []ticket.GraphTransition) {
	if path != nil {
		fmt.Fprintf(w, "  Witness (entry %q):\n", entry)
		writeSimulationEdges(w, path)
	}
}

func writeSimulationEdges(w io.Writer, edges []ticket.GraphTransition) {
	for _, edge := range edges {
		fmt.Fprintf(w, "  %s --%s--> %s", edge.From, edge.Port, edge.To)
		if edge.LoopCount != 0 {
			fmt.Fprintf(w, " (loop count %d)", edge.LoopCount)
		}
		fmt.Fprintln(w)
	}
}

func readWorkflowScenario(path string) ([]pipeline.GraphScenarioEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	start, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if start != json.Delim('[') {
		return nil, fmt.Errorf("expected a JSON array of events")
	}
	var events []pipeline.GraphScenarioEvent
	for dec.More() {
		var event pipeline.GraphScenarioEvent
		if err := dec.Decode(&event); err != nil {
			return nil, fmt.Errorf("event %d: %w", len(events)+1, err)
		}
		events = append(events, event)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("unexpected data after scenario array")
	}
	return events, nil
}
