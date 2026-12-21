package pluginwire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestApplicationDeclarations(t *testing.T) {
	for _, feature := range []string{"view_queries", "rich_views", "jobs"} {
		require.Contains(t, HostFeatures(), feature)
	}
	legacy := Descriptor{APIVersion: 2, Commands: []CommandDescriptor{{ID: "check", Label: "Check", Scope: "ticket"}}, Views: []ViewDescriptor{{ID: "list", Label: "List", Kind: "page", Commands: []string{"check"}}}}
	require.NoError(t, legacy.ValidateRequirements())
	require.NoError(t, legacy.Commands[0].Validate())
	require.NoError(t, legacy.Views[0].Validate(map[string]bool{"check": true}))
	data, err := json.Marshal(legacy.Views[0])
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"list","label":"List","kind":"page","commands":["check"]}`, string(data))

	page := ViewDescriptor{ID: "releases", Label: "Releases", Kind: "page", Toolbar: true,
		Query: &ViewQuery{Filters: []string{"text", "project", "status"}, Sort: []string{"title", "created_at"}, PageSize: 100}}
	d := Descriptor{APIVersion: 2, Views: []ViewDescriptor{page}}
	require.ErrorContains(t, d.ValidateRequirements(), "view_queries")
	d.RequiredFeatures = []string{"view_queries"}
	require.ErrorContains(t, d.ValidateRequirements(), "tickets.read")
	d.Permissions = []string{"tickets.read"}
	require.NoError(t, d.ValidateRequirements())
	d.Views[0].Features = []string{"view_queries", "rich_views"}
	require.ErrorContains(t, d.ValidateRequirements(), "rich_views")
	d.RequiredFeatures = append(d.RequiredFeatures, "rich_views")
	require.NoError(t, d.ValidateRequirements())
	d.APIVersion = 1
	require.ErrorContains(t, d.ValidateRequirements(), "API 2")

	rich := ViewDescriptor{ID: "details", Kind: "ticket_tab", Label: "Details", Features: []string{"rich_views"}}
	d = Descriptor{APIVersion: 2, Views: []ViewDescriptor{rich}, RequiredFeatures: []string{"rich_views"}}
	require.NoError(t, d.ValidateRequirements())
	for _, v := range []ViewDescriptor{
		{Kind: "queue", Features: rich.Features}, {Kind: "ticket_tab", Query: page.Query},
		{Kind: "ticket_tab", Toolbar: true}, {Kind: "page", Features: []string{"view_queries"}},
		{Kind: "page", Features: []string{"jobs"}}, {Kind: "page", Features: []string{"rich_views", "rich_views"}},
	} {
		v.Label = "Invalid"
		require.Error(t, v.Validate(nil), "%+v", v)
	}
	for _, q := range []ViewQuery{
		{}, {PageSize: -1}, {PageSize: 101},
		{PageSize: 1, Filters: []string{"owner"}}, {PageSize: 1, Filters: []string{"text", "text"}},
		{PageSize: 1, Sort: []string{"project"}}, {PageSize: 1, Sort: []string{"title", "title"}},
	} {
		page.Query = &q
		require.Error(t, page.Validate(nil), "%+v", q)
	}
}

func TestJobDeclarations(t *testing.T) {
	require.True(t, ValidPermission("jobs.run"))
	for _, denied := range []string{"jobs.*", "jobs.run:scan", "jobs.write"} {
		require.False(t, ValidPermission(denied))
	}
	cmd := CommandDescriptor{ID: "start", Label: "Start", Scope: "board", Confirmation: "Start scan?", Job: "scan"}
	d := Descriptor{APIVersion: 2, Jobs: []JobDescriptor{{Name: "scan"}}, Commands: []CommandDescriptor{cmd}}
	require.ErrorContains(t, d.ValidateRequirements(), "required_features")
	d.RequiredFeatures = []string{"jobs"}
	require.ErrorContains(t, d.ValidateRequirements(), "jobs.run")
	d.Permissions = []string{"jobs.run"}
	require.NoError(t, d.ValidateRequirements())
	d.APIVersion = 1
	require.ErrorContains(t, d.ValidateRequirements(), "API 2")
	d.APIVersion = 2
	d.Commands[0].Scope = "ticket"
	require.ErrorContains(t, d.ValidateRequirements(), "board")
	d.Commands[0] = cmd
	d.Commands[0].Confirmation = ""
	require.ErrorContains(t, d.ValidateRequirements(), "confirmation")
	d.Commands[0] = cmd
	d.Commands[0].Fields = []Field{{Name: "token", Type: "string", Sensitive: true}}
	require.ErrorContains(t, d.ValidateFieldSchemas(), "sensitive")
	d.Commands[0].Fields[0].Sensitive = false
	require.NoError(t, d.ValidateFieldSchemas())
	for _, jobs := range [][]JobDescriptor{nil, {{Name: "other"}}, {{Name: "INVALID"}}, {{Name: "scan"}, {Name: "scan"}}} {
		d.Jobs = jobs
		require.Error(t, d.ValidateRequirements(), "%+v", jobs)
	}
}

func TestJobStep(t *testing.T) {
	checkpoint := json.RawMessage(`{"page":2}`)
	for _, step := range []JobStep{{Checkpoint: checkpoint}, {Checkpoint: checkpoint, Progress: "Scanning"}, {Result: "Checks passed\nNo blockers"}} {
		require.NoError(t, step.Validate())
	}
	for _, step := range []JobStep{
		{}, {Progress: "Pending"}, {Checkpoint: checkpoint, Result: "done"},
		{Checkpoint: json.RawMessage(`null`)}, {Checkpoint: json.RawMessage(`[]`)}, {Checkpoint: json.RawMessage(`{`)},
		{Checkpoint: json.RawMessage(`{"a":1,"a":2}`)}, {Checkpoint: json.RawMessage(strings.Repeat(" ", MaxResultDataBytes) + "{}")},
		{Checkpoint: checkpoint, Progress: "\x1b[2J"}, {Checkpoint: checkpoint, Progress: strings.Repeat("x", MaxCommandTextRunes+1)},
		{Result: " "}, {Result: "<script>"}, {Result: "\x1b[31mred"}, {Result: strings.Repeat("x", MaxResultDataBytes+1)},
	} {
		require.Error(t, step.Validate())
	}
	data, err := json.Marshal(JobInput{Args: json.RawMessage(`{}`), Checkpoint: checkpoint, Attempt: 2})
	require.NoError(t, err)
	require.JSONEq(t, `{"args":{},"checkpoint":{"page":2},"attempt":2}`, string(data))
}

func TestPageInspectionWire(t *testing.T) {
	query := PageQuery{Text: "ship", Project: "release", Status: "open", Sort: "title", Cursor: "second"}
	page := &ViewPage{Query: query, Next: "third", Snapshot: "board-snapshot", Total: 50}
	features := []string{"view_queries"}
	request := ViewRequest{View: "app/list", Features: features, Query: &query}
	data, err := json.Marshal(request)
	require.NoError(t, err)
	require.JSONEq(t, `{"board":"","revision":"","source":"","view":"app/list","features":["view_queries"],"query":{"text":"ship","project":"release","status":"open","sort":"title","cursor":"second"}}`, string(data))
	for _, source := range []any{ViewResponse{Page: page}, ControlInspection{Page: page}} {
		data, err := json.Marshal(source)
		require.NoError(t, err)
		var envelope struct {
			Page *ViewPage `json:"page"`
		}
		require.NoError(t, json.Unmarshal(data, &envelope))
		require.Equal(t, page, envelope.Page)
	}
	command := CommandRequest{Features: features, Inspection: &ControlInspection{Page: page}}
	data, err = json.Marshal(command)
	require.NoError(t, err)
	var got CommandRequest
	require.NoError(t, json.Unmarshal(data, &got))
	require.Equal(t, command, got)
}

func TestOwnerOnlyApplicationCatalog(t *testing.T) {
	local := PluginCatalog{
		Commands: []CommandDescriptor{{ID: "app/start", Scope: "board", Job: "scan"}},
		Views: []ViewDescriptor{
			{ID: "app/list", Kind: "page", Query: &ViewQuery{PageSize: 1}},
			{ID: "app/tab", Kind: "ticket_tab", Features: []string{"rich_views"}},
			{ID: "app/launch", Kind: "ticket_panel", Commands: []string{"app/start"}},
		},
	}
	features := PeerViewFeatures().Negotiate("jobs,rich_views,view_queries", true)
	require.Empty(t, features)
	peer := NewPeerCatalog(local, true, features)
	require.Empty(t, peer.Views)
	require.Empty(t, peer.Commands)
	peer.Views = local.Views[:2]
	for _, v := range peer.Views {
		_, ok := peer.View(v.ID)
		require.False(t, ok)
	}
}
