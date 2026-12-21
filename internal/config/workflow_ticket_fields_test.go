package config

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestWorkflowFieldSnapshotStorage(t *testing.T) {
	g := &WorkflowGraph{TicketFields: map[string]string{}, FieldSchemas: pluginwire.TicketFieldCatalog{}}
	for alias, kind := range map[string]string{"count": "int", "flag": "bool", "text": "string", "missing": "string"} {
		g.TicketFields[alias] = "sample/" + alias
		g.FieldSchemas[alias] = pluginwire.TicketFieldSchema{Identity: "pkg", Version: 1, Name: alias, Type: kind}
	}
	doc, err := ticket.ParseBytes([]byte("---\nid: test-1234\nstatus: open\n---\n# Sample\n"))
	require.NoError(t, err)
	values := map[string]any{"flag": false, "count": 0, "text": ""}
	require.NoError(t, doc.PatchPluginFields("sample", "pkg", 1, values, nil))
	fields, err := CaptureWorkflowFields(g, doc)
	require.NoError(t, err)
	s := &ticket.GraphState{ExecutionID: "first", TicketFields: fields}
	require.NoError(t, doc.SetField("graph_state", s))
	data, err := doc.Marshal()
	require.NoError(t, err)
	restored, err := ticket.ParseBytes(data)
	require.NoError(t, err)
	require.NoError(t, ValidateWorkflowFields(g, restored.GraphState))
	require.Equal(t, values, restored.GraphState.SelectedFields())
	next := s.Clone()
	next.RetainExecution(s)
	delete(s.TicketFields, "flag")
	require.ErrorContains(t, ValidateWorkflowFields(g, s), "flag")
	data, err = json.Marshal(next)
	require.NoError(t, err)
	var replay ticket.GraphState
	require.NoError(t, json.Unmarshal(data, &replay))
	require.Equal(t, values, replay.SelectedFields())
	require.Equal(t, replay.TicketFields, replay.PreviousExecutions[0].TicketFields)
	require.NoError(t, ValidateWorkflowFields(g, &replay))
	changed := g.FieldSchemas["count"]
	changed.Max = new(10)
	g.FieldSchemas["count"] = changed
	require.ErrorContains(t, ValidateWorkflowFields(g, &replay), "sample/count")
}
