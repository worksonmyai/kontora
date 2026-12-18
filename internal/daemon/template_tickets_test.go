package daemon

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

const typedTemplateExample = "  def handler():\n      return 1\n\nKeep the indentation.\n"

func newTypedTemplateDaemon(t *testing.T) (*testHarness, *Daemon) {
	t.Helper()
	h := newHarness(t)
	h.cfg.Projects = map[string]config.Project{"local": {Path: h.repoDir}}
	h.cfg.Pipelines["handoff"] = config.PipelineDefinition{
		Legacy: h.cfg.Pipelines["one-stage"].Legacy, Pushes: true,
		Inputs: []config.InputDefinition{
			{ID: "dry_run", Label: "Dry run", Type: config.InputBoolean, Required: true},
			{ID: "priority", Label: "Priority", Type: config.InputChoice, Options: []string{"low", "high"}},
		},
	}
	h.cfg.Templates = map[string]config.TicketTemplate{
		"implement-handoff": {Name: "Implement handoff", Pipeline: "handoff",
			Title: "Implement {{ inputs.feature }}",
			Body:  "{{ inputs.example }}\nSource: {{ inputs.source }} Design: {{ inputs.design }} Dry run: {{ inputs.dry_run }}",
			Inputs: []config.InputDefinition{
				{ID: "feature", Label: "Feature", Type: config.InputText, Required: true},
				{ID: "example", Label: "Example", Type: config.InputTextarea},
				{ID: "source", Label: "Source ticket", Type: config.InputTicket},
				{ID: "design", Label: "Design", Type: config.InputURL},
			}},
	}
	h.writeTicket("src-0001.md", h.taskMD("src-0001", "done", "one-stage"))
	return h, h.newDaemon(h.cfg)
}

func typedTemplateRequest(h *testHarness) web.TemplateTicketRequest {
	example, _ := json.Marshal(typedTemplateExample)
	return web.TemplateTicketRequest{Template: "implement-handoff", Path: h.repoDir, Inputs: map[string]json.RawMessage{
		"feature": json.RawMessage(`"Chat settings"`), "example": example, "source": json.RawMessage(`"src-0001"`),
		"design": json.RawMessage(`"https://example.com/design"`), "dry_run": json.RawMessage(`false`), "priority": json.RawMessage(`"high"`),
	}}
}

func boardFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func boardTickets(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.md"))
	require.NoError(t, err)
	return names
}

func TestTemplatePreviewWritesNothingAndCreateMatchesIt(t *testing.T) {
	h, d := newTypedTemplateDaemon(t)
	ctx := context.Background()
	before := boardFiles(t, h.tasksDir)
	req := typedTemplateRequest(h)

	preview, err := d.PreviewTemplateTicket(ctx, req)
	require.NoError(t, err)
	again, err := d.PreviewTemplateTicket(ctx, req)
	require.NoError(t, err)
	require.Equal(t, preview, again)
	require.Equal(t, before, boardFiles(t, h.tasksDir))
	require.Zero(t, d.queue.Len())

	require.Equal(t, "Implement Chat settings", preview.Title)
	require.Equal(t, typedTemplateExample+"\nSource: src-0001 Design: https://example.com/design Dry run: false", preview.Body)
	require.Equal(t, "handoff", preview.Pipeline)
	require.Equal(t, "open", preview.Status)
	require.Equal(t, h.repoDir, preview.Path)
	require.Equal(t, "local", preview.Project)
	require.Equal(t, "test-instance", preview.Instance)
	require.NotEmpty(t, preview.Host)
	require.True(t, preview.Pushes)
	require.Empty(t, preview.Blockers)
	require.Empty(t, preview.Warnings)
	require.NotEmpty(t, preview.PreviewToken)
	require.Equal(t, false, preview.Inputs["dry_run"])

	req.PreviewToken = preview.PreviewToken
	created, err := d.CreateTemplateTicket(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "open", created.Status)
	require.Equal(t, "implement-handoff", created.Template)
	stored := h.readTask(created.ID + ".md")
	require.Equal(t, preview.Title, stored.Title())
	require.Contains(t, stored.Body, typedTemplateExample)
	require.Equal(t, preview.Inputs, stored.Inputs)
	require.Equal(t, false, stored.Inputs["dry_run"])
	require.Equal(t, "src-0001", stored.Inputs["source"])
	require.Empty(t, stored.Parent)
	require.Empty(t, stored.Deps)
	require.Empty(t, stored.Links)
	require.Zero(t, d.queue.Len())
}

func TestTemplateCreateRefusesStaleOrInvalidRequests(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *testHarness, *Daemon, *web.TemplateTicketRequest)
		want   string
	}{
		{"changed input", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			req.Inputs["dry_run"] = json.RawMessage(`true`)
		}, "changed after the preview"},
		{"changed config", func(_ *testing.T, _ *testHarness, d *Daemon, _ *web.TemplateTicketRequest) {
			cfg := *d.config()
			cfg.RuntimeRevision = d.configRevision(&cfg) + 1
			d.cfg.Store(&cfg)
		}, "changed after the preview"},
		{"changed target", func(_ *testing.T, h *testHarness, d *Daemon, _ *web.TemplateTicketRequest) {
			cfg := *d.config()
			cfg.Pipelines = maps.Clone(h.cfg.Pipelines)
			handoff := cfg.Pipelines["handoff"]
			handoff.Pushes = false
			cfg.Pipelines["handoff"] = handoff
			d.cfg.Store(&cfg)
		}, "changed after the preview"},
		{"forged token", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			req.PreviewToken = "0000"
		}, "changed after the preview"},
		{"invalid choice", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			req.Inputs["priority"] = json.RawMessage(`"urgent"`)
		}, "must be one of low, high"},
		{"missing ticket", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			req.Inputs["source"] = json.RawMessage(`"src-9999"`)
		}, `no ticket "src-9999"`},
		{"ticket prefix", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			req.Inputs["source"] = json.RawMessage(`"src-00"`)
		}, `no ticket "src-00"`},
		{"bad URL", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			req.Inputs["design"] = json.RawMessage(`"file:///etc/passwd"`)
		}, "http or https URL"},
		{"boolean as text", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			req.Inputs["dry_run"] = json.RawMessage(`"false"`)
		}, "true or false"},
		{"missing required boolean", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			delete(req.Inputs, "dry_run")
		}, `input "dry_run" requires a valid boolean value`},
		{"unknown input", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			req.Inputs["extra"] = json.RawMessage(`"x"`)
		}, `unknown input "extra"`},
		{"workflow override", func(_ *testing.T, _ *testHarness, _ *Daemon, req *web.TemplateTicketRequest) {
			req.Pipeline = "one-stage"
		}, `uses workflow "handoff"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d := newTypedTemplateDaemon(t)
			req := typedTemplateRequest(h)
			preview, err := d.PreviewTemplateTicket(ctx, req)
			require.NoError(t, err)
			req.PreviewToken = preview.PreviewToken
			tc.change(t, h, d, &req)
			before := boardTickets(t, h.tasksDir)
			_, err = d.CreateTemplateTicket(ctx, req)
			require.ErrorContains(t, err, tc.want)
			require.Equal(t, before, boardTickets(t, h.tasksDir))
		})
	}
}

func TestTemplatePreviewReportsQueueBlockersAndWarnings(t *testing.T) {
	ctx := context.Background()
	h, d := newTypedTemplateDaemon(t)
	req := typedTemplateRequest(h)
	req.Status = "todo"
	preview, err := d.PreviewTemplateTicket(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "todo", preview.Status)
	require.Empty(t, preview.Blockers)
	require.Len(t, preview.Warnings, 1, "%+v", preview)
	require.Contains(t, preview.Warnings[0], "handoff can push changes")

	req.Path = t.TempDir()
	preview, err = d.PreviewTemplateTicket(ctx, req)
	require.NoError(t, err)
	require.Len(t, preview.Blockers, 1)
	require.Contains(t, preview.Blockers[0], "not a git repository")
	require.Empty(t, preview.PreviewToken)
	req.PreviewToken = "anything"
	_, err = d.CreateTemplateTicket(ctx, req)
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.Len(t, boardTickets(t, h.tasksDir), 1)

	req.Status = "open"
	preview, err = d.PreviewTemplateTicket(ctx, req)
	require.NoError(t, err)
	require.Empty(t, preview.Blockers, "a draft can be saved for a path that is not ready yet")
}

func TestTypedInputsSurviveEditsAndWorkflowSwitch(t *testing.T) {
	ctx := context.Background()
	h, d := newTypedTemplateDaemon(t)
	req := typedTemplateRequest(h)
	preview, err := d.PreviewTemplateTicket(ctx, req)
	require.NoError(t, err)
	req.PreviewToken = preview.PreviewToken
	created, err := d.CreateTemplateTicket(ctx, req)
	require.NoError(t, err)

	require.NoError(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Inputs: map[string]json.RawMessage{"priority": json.RawMessage(`"low"`)}}))
	stored := h.readTask(created.ID + ".md")
	require.Equal(t, false, stored.Inputs["dry_run"])
	require.Equal(t, typedTemplateExample, stored.Inputs["example"])
	require.Equal(t, "low", stored.Inputs["priority"])

	require.ErrorContains(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Inputs: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)}}), "must be one of")
	require.ErrorContains(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Inputs: map[string]json.RawMessage{"dry_run": json.RawMessage(`null`)}}), `input "dry_run" requires`)

	// Another workflow that requires an input the ticket lacks refuses the switch.
	cfg := *d.config()
	cfg.Pipelines = maps.Clone(h.cfg.Pipelines)
	cfg.Pipelines["strict"] = config.PipelineDefinition{Legacy: h.cfg.Pipelines["one-stage"].Legacy,
		Inputs: []config.InputDefinition{{ID: "confirmed", Label: "Confirmed", Type: config.InputBoolean, Required: true}}}
	d.cfg.Store(&cfg)
	require.ErrorContains(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Pipeline: new("strict")}), `input "confirmed"`)
	require.NoError(t, d.UpdateTicket(created.ID, web.UpdateTicketRequest{Pipeline: new("strict"),
		Inputs: map[string]json.RawMessage{"confirmed": json.RawMessage(`false`)}}))
	stored = h.readTask(created.ID + ".md")
	require.Equal(t, "strict", stored.Pipeline)
	require.Equal(t, false, stored.Inputs["confirmed"])
	require.Equal(t, false, stored.Inputs["dry_run"], "an undeclared input keeps its type")
	require.NoError(t, validateWorkflowLaunchInputs(&cfg, stored))

	stored.Inputs["confirmed"] = "false"
	require.ErrorContains(t, validateWorkflowLaunchInputs(&cfg, stored), `input "confirmed" must be boolean`)
	stored.Inputs = ticket.InputValues{}
	require.ErrorContains(t, validateWorkflowLaunchInputs(&cfg, stored), `requires input "confirmed"`)
}
