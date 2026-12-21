package pluginwire

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func controlCatalog(kind string) (ViewDescriptor, []CommandDescriptor) {
	desc := ViewDescriptor{ID: "ci/builds", Label: "Builds", Kind: kind, Features: []string{"view_controls"}, Commands: []string{"ci/retry", "ci/sync"}}
	fields := []Field{
		{Name: "region", Type: "string", Required: true, Enum: []string{"east", "west"}},
		{Name: "ref", Type: "string", Required: true, Pattern: "^[a-z]+$"},
		{Name: "attempt", Type: "int", Min: new(1), Max: new(3)},
		{Name: "force", Type: "bool"}, {Name: "timeout", Type: "duration"},
		{Name: "token", Type: "credential"}, {Name: "note", Type: "string", Sensitive: true},
		{Name: "tags", Type: "string_list"},
	}
	return desc, []CommandDescriptor{{ID: "ci/retry", Scope: "ticket", Fields: fields}, {ID: "ci/sync", Scope: "board"}}
}

func TestViewControlsNegotiation(t *testing.T) {
	for _, kind := range []string{"page", "queue", "ticket_panel", "ticket_tab", "workflow_evidence"} {
		t.Run(kind, func(t *testing.T) {
			desc, _ := controlCatalog(kind)
			d := Descriptor{APIVersion: 2, Views: []ViewDescriptor{desc}}
			require.ErrorContains(t, d.ValidateRequirements(), "required_features")
			d.RequiredFeatures = []string{"view_controls"}
			require.NoError(t, d.ValidateRequirements())
			d.APIVersion = 1
			require.ErrorContains(t, d.ValidateRequirements(), "API 2")
			data := json.RawMessage(`{"components":[{"type":"chart","columns":["Build","Time"],"rows":[["API","2m"]]}]}`)
			model, err := DecodeView(data, desc, nil)
			require.NoError(t, err)
			require.Equal(t, [][]string{{"API", "2m"}}, model.Components[0].Rows)
			for _, features := range [][]string{nil, {"unknown"}, {"view_controls", "view_controls"}} {
				desc.Features = features
				_, err := DecodeView(data, desc, nil)
				require.Error(t, err)
			}
		})
	}
	for _, kind := range []string{"card_badge", "board_filter", "today_widget", "settings", "command_menu", "unknown"} {
		desc, _ := controlCatalog(kind)
		_, err := DecodeView(json.RawMessage(`{"components":[]}`), desc, nil)
		require.Error(t, err, kind)
	}
}

func TestViewControlsBindAndInspect(t *testing.T) {
	desc, commands := controlCatalog("queue")
	data := json.RawMessage(`{"components":[
		{"type":"text","text":"Builds","ticket":"one","children":[
			{"type":"table","columns":["Build"],"rows":[["Z"],["A"]],"searchable":true,"sortable":true,"page_size":1,
			 "actions":[
				{"row":2,"type":"form","label":"Retry","ticket":"two","command":"retry","preset":{"region":"east","attempt":2,"force":false},"choices":{"ref":["main","next"]}},
				{"row":2,"type":"form","label":"Retry","ticket":"two","command":"ci/retry","preset":{"region":"west","attempt":2,"force":false},"choices":{"ref":["main","next"]}},
				{"row":1,"type":"button","ticket":"two","command":"retry","disabled_reason":"In progress"}]}]},
		{"type":"button","command":"retry","ticket":"one"}
	]}`)
	tickets := map[string]bool{"one": true, "two": true}
	model, err := DecodeView(data, desc, tickets)
	require.NoError(t, err)
	require.NoError(t, ValidateViewControls(model, desc, commands))
	bound := BindView(model, desc, commands, "", map[string]string{"one": "unlisted", "two": "snapshot-two", "extra": "other"})
	require.Equal(t, map[string]string{"two": "snapshot-two"}, bound.TargetRevisions)
	validated, err := RevalidateView(bound, desc, commands, "", tickets)
	require.NoError(t, err)
	require.Equal(t, bound, validated)
	var controls []Component
	WalkControls(validated.Components, func(c Component) { controls = append(controls, c) })
	require.Len(t, controls, 4)
	east, west := controls[0], controls[1]
	require.Equal(t, "two", east.Ticket)
	require.Equal(t, 2, east.Row)
	require.Equal(t, "ci/retry", east.Command)
	require.Equal(t, east.Command, west.Command)
	require.Equal(t, east.Ticket, west.Ticket)
	require.NotEqual(t, east, west)
	args := json.RawMessage(`{"region":"east","ref":"next","attempt":2,"force":false,"timeout":"10s"}`)
	require.NoError(t, ValidateControlArgs(east, args))
	require.Error(t, ValidateControlArgs(west, args))
	require.Error(t, ValidateControlArgs(controls[2], args))
	for _, bad := range []string{
		`{"region":"east","ref":"other","attempt":2,"force":false}`,
		`{"region":"east","attempt":2,"force":false}`,
		`{"region":"east","ref":"next","attempt":2}`,
		`{"region":"east","ref":"next","attempt":"2","force":false}`,
		`{"region":"east","ref":"next","attempt":2.0000000000000001,"force":false}`,
		`{"region":"east","ref":"next","attempt":2,"force":false,"force":true}`,
		`null`, `[]`, `{}`, ``,
	} {
		require.Error(t, ValidateControlArgs(east, json.RawMessage(bad)), bad)
	}
	req := CommandRequest{Command: east.Command, Ticket: east.Ticket, TargetRevision: bound.TargetRevisions[east.Ticket], Args: args,
		Inspection: &ControlInspection{View: desc.ID, Control: east}}
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	require.NotContains(t, string(raw), `"tickets"`)
	var roundTrip CommandRequest
	require.NoError(t, json.Unmarshal(raw, &roundTrip))
	require.Equal(t, req, roundTrip)
	for _, rev := range []string{"", " ", "bad\nrevision"} {
		bound.TargetRevisions["two"] = rev
		got, err := RevalidateView(bound, desc, commands, "", tickets)
		require.NoError(t, err)
		require.Empty(t, got.TargetRevisions)
	}
	delete(tickets, "two")
	_, err = RevalidateView(bound, desc, commands, "", tickets)
	require.ErrorContains(t, err, "snapshot")
}

func TestRichViewControlTraversal(t *testing.T) {
	desc, commands := controlCatalog("page")
	desc.Features = append(desc.Features, "rich_views")
	data := json.RawMessage(`{"components":[
		{"type":"section","label":"Checks","ticket":"one","children":[
			{"type":"tabs","children":[
				{"type":"tab","label":"Retry","children":[{"type":"form","command":"retry","preset":{"region":"east"}}]},
				{"type":"tab","label":"Rows","children":[{"type":"table","columns":["Build"],"rows":[["B"]],
					"actions":[{"type":"button","command":"retry","row":1,"ticket":"two"}]}]}]}]},
		{"type":"timeline","children":[{"type":"event","label":"Built","children":[
			{"type":"button","command":"sync","disabled_reason":"Busy"}]}]}
	]}`)
	tickets := map[string]bool{"one": true, "two": true}
	model, err := DecodeView(data, desc, tickets)
	require.NoError(t, err)
	require.ErrorContains(t, ValidateViewControls(model, desc, commands[:1]), "unknown view command")
	require.NoError(t, ValidateViewControls(model, desc, commands))
	revisions := map[string]string{"one": "rev1", "two": "rev2"}
	bound := BindView(model, desc, commands, "", revisions)
	require.Equal(t, revisions, bound.TargetRevisions)
	checked, err := RevalidateView(bound, desc, commands, "", tickets)
	require.NoError(t, err)
	require.Equal(t, bound, checked)
	var controls []Component
	WalkControls(checked.Components, func(c Component) { controls = append(controls, c) })
	require.Len(t, controls, 3)
	for i, target := range []string{"one", "two", ""} {
		require.Equal(t, target, controls[i].Ticket)
		inspection := ControlInspection{Control: controls[i]}
		require.Equal(t, i != 2, inspection.Matches(checked.Components, desc.Kind, target))
	}
	delete(tickets, "two")
	_, err = RevalidateView(bound, desc, commands, "", tickets)
	require.ErrorContains(t, err, "snapshot")
}

func TestViewControlsQueueSelection(t *testing.T) {
	control := Component{Type: "button", Command: "ci/retry"}
	inspection := ControlInspection{View: "ci/builds", Control: control}
	components := []Component{control, {Type: "text", Children: []Component{{Type: "ticket_list", Tickets: []string{"one", "two"}}}}}
	require.True(t, inspection.Matches(components, "queue", "two"))
	require.False(t, inspection.Matches(components, "queue", "other"))
	require.False(t, inspection.Matches(components, "page", "two"))
	board := ControlInspection{View: inspection.View, Control: Component{Type: "button", Command: "ci/sync"}}
	require.True(t, board.Matches([]Component{board.Control}, "queue", ""), "board commands have no selection")
	components[0].Ticket = "one"
	require.False(t, inspection.Matches(components, "queue", "one"), "the bound control changed")
	inspection.Control = components[0]
	require.True(t, inspection.Matches(components, "queue", "one"))
	require.False(t, inspection.Matches(components, "queue", "two"))
}

func TestViewControlsRejectInvalidComponents(t *testing.T) {
	desc, _ := controlCatalog("page")
	decode := func(component string) error {
		_, err := DecodeView(json.RawMessage(`{"components":[`+component+`]}`), desc, map[string]bool{"one": true})
		return err
	}
	require.NoError(t, decode(`{"type":"table","columns":["C"],"page_size":0}`))
	for _, component := range []string{
		`{"type":"chart"}`, `{"type":"chart","columns":["C"],"rows":[[]]}`,
		`{"type":"chart","columns":["C"],"searchable":true}`,
		`{"type":"table","columns":["C"],"page_size":-1}`,
		`{"type":"table","columns":["C"],"page_size":201}`,
		`{"type":"table","columns":["C"],"disabled_reason":"no"}`,
		`{"type":"button","command":"sync","row":1}`,
		`{"type":"button","command":"sync","disabled_reason":" "}`,
		`{"type":"form","command":"retry","choices":{"ref":[]}}`,
		`{"type":"form","command":"retry","choices":{"ref":["a","a"]}}`,
		`{"type":"form","command":"retry","choices":{"ref":["a"]},"preset":{"ref":"a"}}`,
		`{"type":"form","command":"retry","preset":{"tags":["a"]}}`,
		`{"type":"form","command":"retry","preset":{"attempt":1.5}}`,
		`{"type":"form","command":"retry","preset":{"attempt":2.0000000000000001}}`,
		`{"type":"form","command":"retry","preset":{"attempt":9007199254740992}}`,
		`{"type":"text","text":"a","actions":[]}`,
	} {
		require.Error(t, decode(component), component)
	}
	for _, action := range []string{
		`"type":"button","row":0,"ticket":"one"`, `"type":"form","row":2,"ticket":"one"`,
		`"type":"button","ticket":"one"`, `"type":"button","row":1`,
		`"type":"button","row":1,"ticket":"other"`, `"type":"text","row":1,"ticket":"one"`,
		`"type":"button","row":1,"ticket":"one","children":[]`, `"type":"button","row":1,"ticket":"one","actions":[]`,
		`"type":"button","row":1,"ticket":"one","enabled":true`, `"type":"button","row":1,"ticket":"one","disabled_reason":"<b>bad"`,
	} {
		require.Error(t, decode(`{"type":"table","columns":["C"],"rows":[["A"]],"actions":[{"command":"retry",`+action+`}]}`), action)
	}
	desc.Features = nil
	for _, component := range []string{
		`{"type":"form","command":"retry","preset":{"ref":"main"}}`,
		`{"type":"form","command":"retry","choices":{"ref":["main"]}}`,
		`{"type":"form","command":"retry","disabled_reason":"busy"}`,
		`{"type":"table","columns":["C"],"sortable":true}`, `{"type":"table","columns":["C"],"actions":[]}`,
	} {
		require.ErrorContains(t, decode(component), "view_controls")
	}
}

func TestViewControlsCommandFields(t *testing.T) {
	desc, commands := controlCatalog("ticket_tab")
	tickets := map[string]bool{"one": true}
	check := func(options string, catalog []CommandDescriptor) error {
		data := json.RawMessage(`{"components":[{"type":"form","command":"retry",` + options + `}]}`)
		model, err := DecodeView(data, desc, tickets)
		require.NoError(t, err)
		return ValidateViewControls(model, desc, catalog)
	}
	require.NoError(t, check(`"preset":{"timeout":"20s"},"choices":{"region":["west"]}`, commands))
	for _, catalog := range [][]CommandDescriptor{nil, {{ID: "ci/retry", Scope: "project"}}, {commands[0], commands[0]}} {
		require.Error(t, check(`"preset":{"region":"west"}`, catalog))
	}
	for _, options := range []string{
		`"preset":{"token":"TOKEN"}`, `"preset":{"note":"private"}`, `"preset":{"unknown":true}`,
		`"preset":{"force":1}`, `"preset":{"timeout":"later"}`, `"preset":{"attempt":4}`, `"preset":{"region":"north"}`,
		`"choices":{"token":["TOKEN"]}`, `"choices":{"note":["private"]}`, `"choices":{"unknown":["A"]}`,
		`"choices":{"attempt":["2"]}`, `"choices":{"ref":["main","BAD"]}`, `"choices":{"region":["north"]}`,
	} {
		require.Error(t, check(options, commands), options)
	}
	response := ViewResponse{Components: []Component{{Type: "table", Columns: []string{"C"}, Rows: [][]string{{"A"}},
		Actions: []Component{{Type: "button", Row: 1, Command: "ci/sync", Ticket: "one"}}}}}
	_, err := RevalidateView(response, desc, commands, "one", tickets)
	require.ErrorContains(t, err, "ticket command")
	action := &response.Components[0].Actions[0]
	action.Command = "ci/retry"
	action.Choices = map[string][]string{"note": {"private"}}
	_, err = RevalidateView(response, desc, commands, "one", tickets)
	require.ErrorContains(t, err, "public string field")
}

func TestViewControlsStandalone(t *testing.T) {
	desc, commands := controlCatalog("ticket_panel")
	data := json.RawMessage(`{"components":[
		{"type":"form","command":"retry","preset":{"region":"east"},"choices":{"ref":["main"]}},
		{"type":"button","command":"sync","disabled_reason":"Busy","preset":{},"choices":{}},
		{"type":"button","command":"sync"}
	]}`)
	model, err := DecodeView(data, desc, nil)
	require.NoError(t, err)
	require.NoError(t, ValidateViewControls(model, desc, commands))
	bound := BindView(model, desc, commands, "one", map[string]string{"one": "rev"})
	require.Equal(t, "one", bound.Components[0].Ticket)
	require.Equal(t, "rev", bound.TargetRevisions["one"])
	require.Empty(t, bound.Components[1].Ticket)
	require.Error(t, ValidateControlArgs(bound.Components[1], json.RawMessage(`{}`)))
	require.NoError(t, ValidateControlArgs(bound.Components[2], json.RawMessage(`{}`)))
	for _, c := range []Component{{Type: "text", Command: "ci/sync"}, {Type: "button"}, {Type: "form", Command: "sync"}} {
		require.Error(t, ValidateControlArgs(c, json.RawMessage(`{}`)))
	}
	for _, raw := range []string{`{"region":"west","ref":"main"}`, `{"region":"east","ref":"other"}`} {
		require.Error(t, ValidateControlArgs(bound.Components[0], json.RawMessage(raw)))
	}
	require.NoError(t, ValidateControlArgs(bound.Components[0], json.RawMessage(`{"region":"east","ref":"main"}`)))
	req := CommandRequest{Inspection: &ControlInspection{View: desc.ID, Tickets: []string{"one"}, Control: bound.Components[1]}}
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	var got CommandRequest
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Equal(t, req, got)
}

func TestViewControlsRowBindingBudget(t *testing.T) {
	desc, commands := controlCatalog("ticket_panel")
	tickets := map[string]bool{"one": true}
	table := Component{Type: "table", Columns: []string{"Build"}, Actions: []Component{{Type: "form", Command: "retry", Row: 1, Ticket: "one"}}}
	for range 64 {
		table.Rows = append(table.Rows, []string{strings.Repeat("x", maxViewTextBytes)})
	}
	model := ViewModel{Components: []Component{table}}
	data, err := json.Marshal(model)
	require.NoError(t, err)
	model.Components[0].Rows[0][0] = table.Rows[0][0][len(data)-maxDisplayBytes:]
	data, err = json.Marshal(model)
	require.NoError(t, err)
	require.Len(t, data, maxDisplayBytes)
	decoded, err := DecodeView(data, desc, tickets)
	require.NoError(t, err)
	bound := BindView(decoded, desc, commands, "one", map[string]string{"one": "rev"})
	_, err = RevalidateView(bound, desc, commands, "one", tickets)
	require.NoError(t, err)
	bound.Components[0].Rows[0][0] += "x"
	_, err = RevalidateView(bound, desc, commands, "one", tickets)
	require.ErrorContains(t, err, "bytes")
}

func TestViewControlComponentBudget(t *testing.T) {
	desc, _ := controlCatalog("page")
	const action = `{"type":"form","row":1,"ticket":"one","command":"retry","preset":{"attempt":2},"choices":{"ref":["main"]}}`
	for _, n := range []int{maxViewComponents - 1, maxViewComponents} {
		data := fmt.Sprintf(`{"components":[{"type":"table","columns":["C"],"rows":[["A"]],"actions":[%s]}]}`, strings.Repeat(action+",", n-1)+action)
		_, err := DecodeView(json.RawMessage(data), desc, map[string]bool{"one": true})
		if n == maxViewComponents {
			require.ErrorContains(t, err, "components")
		} else {
			require.NoError(t, err)
		}
	}
}
