package config

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

const fieldSelectionYAML = `
agents: {claude: {binary: claude}}
plugins: {triage: {package: provider}}
pipelines:
  work:
    version: 2
    ticket_fields: {urgency: triage/priority, ready: triage/ready, points: triage/score}
    entry: choose
    nodes:
      - {id: choose, type: condition, when: {field: ticket_fields.urgency, in: [urgent, low]}}
      - {id: finish, type: end, status: done}
      - {id: inspect, type: end, status: paused}
    edges:
      - {from: {node: choose, port: "true"}, to: finish}
      - {from: {node: choose, port: "false"}, to: inspect}
`

type fieldSelectionCatalog struct {
	workflowActionCatalog
	fields pluginwire.TicketFieldCatalog
}

func (c fieldSelectionCatalog) TicketFields() pluginwire.TicketFieldCatalog { return c.fields }

func selectionCatalog() pluginwire.TicketFieldCatalog {
	fields := make(pluginwire.TicketFieldCatalog)
	for _, f := range []pluginwire.Field{
		{Name: "priority", Type: "string", Enum: []string{"urgent", "low"}},
		{Name: "ready", Type: "bool"},
		{Name: "score", Type: "int", Min: new(0)},
		{Name: "other", Type: "string"},
	} {
		fields["triage/"+f.Name] = pluginwire.TicketFieldSchema{Identity: "provider", Version: 1, Field: f}
	}
	return fields
}

func selectionResolver(fields pluginwire.TicketFieldCatalog) CatalogResolver {
	return func(*Config) (Catalog, error) { return fieldSelectionCatalog{fields: fields}, nil }
}

func TestWorkflowFieldSelection(t *testing.T) {
	cfg, err := LoadReader(strings.NewReader(fieldSelectionYAML), WithCatalogResolver(selectionResolver(nil)))
	require.NoError(t, err)
	definition := cfg.Pipelines["work"]
	g := definition.Graph
	require.Nil(t, g.FieldSchemas)
	_, err = CaptureWorkflowFields(g, &ticket.Ticket{})
	require.ErrorContains(t, err, "cannot be resolved")
	require.ErrorContains(t, cfg.ValidateWithResolver(selectionResolver(pluginwire.TicketFieldCatalog{})), "unknown ticket field")
	fields := selectionCatalog()
	require.NoError(t, cfg.ValidateWithResolver(selectionResolver(fields)))
	require.Len(t, g.FieldSchemas, 3)
	require.Equal(t, "priority", g.FieldSchemas["urgency"].Name)
	require.Equal(t, []string{"urgent", "low"}, fields["triage/priority"].Enum)
	require.Equal(t, []string{"low", "urgent"}, g.FieldSchemas["urgency"].Enum)
	require.NotSame(t, fields["triage/score"].Min, g.FieldSchemas["points"].Min)

	data, err := yaml.Marshal(definition)
	require.NoError(t, err)
	require.NotContains(t, string(data), "provider")
	var decoded PipelineDefinition
	require.NoError(t, yaml.Unmarshal(data, &decoded))
	require.Equal(t, g.TicketFields, decoded.Graph.TicketFields)
	require.Nil(t, decoded.Graph.FieldSchemas)
	var direct WorkflowGraph
	require.NoError(t, yaml.Unmarshal(data, &direct))
	require.Equal(t, g.TicketFields, direct.TicketFields)
	encoded, err := json.Marshal(g)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "provider")
	require.Contains(t, string(encoded), `"urgency":"triage/priority"`)

	before, err := CaptureWorkflowFields(g, &ticket.Ticket{})
	require.NoError(t, err)
	changed := fields.Clone()
	delete(changed, "triage/other")
	f := changed["triage/priority"]
	f.Label, f.Doc, f.Sortable, f.Filterable = "New", "Updated", true, true
	f.Enum = []string{"low", "urgent"}
	changed["triage/priority"] = f
	require.NoError(t, cfg.ValidateWithResolver(selectionResolver(changed)))
	after, err := CaptureWorkflowFields(g, &ticket.Ticket{})
	require.NoError(t, err)
	require.Equal(t, before, after)
	f.Enum = append(f.Enum, "high")
	changed["triage/priority"] = f
	require.NoError(t, cfg.ValidateWithResolver(selectionResolver(changed)))
	after, err = CaptureWorkflowFields(g, &ticket.Ticket{})
	require.NoError(t, err)
	require.NotEqual(t, before["urgency"].Contract, after["urgency"].Contract)
	// Doctor revalidates without descriptors after computing valid schemas.
	require.NoError(t, cfg.ValidateWithResolver(selectionResolver(nil)))
	require.Equal(t, []string{"high", "low", "urgent"}, g.FieldSchemas["urgency"].Enum)
}

func TestWorkflowFieldSelectionValidation(t *testing.T) {
	for _, tc := range []struct{ old, replacement, want string }{
		{"urgency:", "bad-alias:", "invalid alias"},
		{"triage/priority", "priority", "expected plugin/field"},
		{"triage/priority", "null", "plugin/field string"},
		{"triage/priority", "other/priority", "not configured"},
		{"triage/priority", "triage/score", "already selected"},
		{"package: provider", "", "API 2 package"},
		{"ticket_fields.urgency", "ticket_fields.other", "not selected"},
		{"in: [urgent, low]", "in: [urgent, 0]", "type string"},
		{"in: [urgent, low]", "in: [urgent, urgent]", "duplicate value"},
		{"in: [urgent, low]", "equals: null, not_equals: low", "operands"},
		{"in: [urgent, low]", "in: [1.0, 2.0]", "operands"},
		{"in: [urgent, low]", "in: [{x: 1}]", "operands"},
		{"in: [urgent, low]", "in: []", "must not be empty"},
	} {
		t.Run(tc.replacement, func(t *testing.T) {
			input := strings.Replace(fieldSelectionYAML, tc.old, tc.replacement, 1)
			for _, fields := range []pluginwire.TicketFieldCatalog{nil, selectionCatalog()} {
				_, err := LoadReader(strings.NewReader(input), WithCatalogResolver(selectionResolver(fields)))
				require.ErrorContains(t, err, tc.want)
			}
		})
	}
}

func TestWorkflowFieldPromptSelection(t *testing.T) {
	const selection = "    ticket_fields: {urgency: triage/priority}\n"
	const plugins = "plugins: {triage: {package: provider}}\n"
	for _, tc := range []struct{ name, source, want string }{
		{"stage", strings.Replace(workflowConfig, "prompt: implement", `prompt: '{{ .TicketFields.urgency }}'`, 1), `stage "code" prompt`},
		{"resume", `resume_prompt: '{{ index $.TicketFields "urgency" }}'` + "\n" + workflowConfig, "resume_prompt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := plugins + strings.Replace(tc.source, "    entry:", selection+"    entry:", 1)
			for _, fields := range []pluginwire.TicketFieldCatalog{nil, selectionCatalog()} {
				resolver := WithCatalogResolver(selectionResolver(fields))
				_, err := LoadReader(strings.NewReader(input), resolver)
				require.NoError(t, err)
				// The same prompt must be valid in each graph that uses it.
				_, graph, _ := strings.Cut(tc.source, "  work:")
				_, err = LoadReader(strings.NewReader(input+"  second:"+graph), resolver)
				require.ErrorContains(t, err, tc.want)
				require.ErrorContains(t, err, ".TicketFields.urgency")
			}
		})
	}
}

func TestWorkflowFieldPromptIgnoresUnusedPrompts(t *testing.T) {
	const prompts = `
resume_prompt: '{{ .TicketFields.other }}'
stages:
  unused: {prompt: '{{ .TicketFields.other }}'}
`
	// The graph contains no agents, and legacy pipelines have no graph selections.
	input := prompts + fieldSelectionYAML + "  legacy: [{stage: unused, agent: claude, on_success: done, on_failure: pause}]\n"
	_, err := LoadReader(strings.NewReader(input), WithCatalogResolver(selectionResolver(selectionCatalog())))
	require.NoError(t, err)
}

func TestWorkflowFieldTypedOperands(t *testing.T) {
	for _, tc := range []struct{ condition, want string }{
		{"ready, equals: false", ""},
		{"ready, in: [true, false]", ""},
		{"points, not_equals: 0", ""},
		{"points, in: [11, 0, 1]", ""},
		{"urgency, not_equals: low", ""},
		{"urgency, equals: missing", "descriptor enum"},
		{"points, equals: '1'", "integer"},
		{"points, in: [-1, 0]", "at least 0"},
		{"ready, not_equals: 'false'", "type bool"},
	} {
		t.Run(tc.condition, func(t *testing.T) {
			input := strings.Replace(fieldSelectionYAML, "urgency, in: [urgent, low]", tc.condition, 1)
			cfg, err := LoadReader(strings.NewReader(input), WithCatalogResolver(selectionResolver(nil)))
			require.NoError(t, err)
			err = cfg.ValidateWithResolver(selectionResolver(selectionCatalog()))
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.want)
				require.Nil(t, cfg.Pipelines["work"].Graph.FieldSchemas)
			}
		})
	}
}
