package pluginwire

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecodeView(t *testing.T) {
	desc := ViewDescriptor{ID: "builds/queue", Kind: "queue", Commands: []string{"builds/refresh", "builds/retry"}}
	tickets := map[string]bool{"t1": true, "t2": true}
	model, err := DecodeView(json.RawMessage(`{"components":[
		{"type":"text","text":"CI < 5 minutes","children":[
			{"type":"button","label":"Refresh","ticket":"t1","command":"refresh"},
			{"type":"form","command":"builds/retry"}]},
		{"type":"ticket_list","tickets":["t2","t1"]},
		{"type":"badge","text":"Failed","tone":"error","ticket":"t2"},
		{"type":"stat","label":"Skipped","value":"3","tone":"neutral"},
		{"type":"key_value","label":"Branch","value":"main"},
		{"type":"table","columns":["Check","State"],"rows":[["Lint","Passed"]]},
		{"type":"progress","value":"0","tone":"warn"},
		{"type":"progress","value":"100","tone":"ok"},
		{"type":"link","url":"https://ci.example:8443/build%201#checks"}
	]}`), desc, tickets)
	require.NoError(t, err)
	require.Len(t, model.Components, 9)
	require.Equal(t, "builds/refresh", model.Components[0].Children[0].Command)
	require.Equal(t, "builds/retry", model.Components[0].Children[1].Command)
	require.Equal(t, []string{"t2", "t1"}, model.Components[1].Tickets)
	require.Equal(t, [][]string{{"Lint", "Passed"}}, model.Components[5].Rows)

	model, err = DecodeView(json.RawMessage(`{"components":[]}`), desc, nil)
	require.NoError(t, err)
	require.Equal(t, []Component{}, model.Components)
}

func TestBindView(t *testing.T) {
	data, err := os.ReadFile("testdata/view_targets.json")
	require.NoError(t, err)
	var cases []struct {
		Name, Kind, Detail, Selection, Target string
		Missing                               bool
		Components                            []Component
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	commands := []CommandDescriptor{{ID: "ci/refresh", Scope: "ticket"}, {ID: "ci/board", Scope: "board"}}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			desc := ViewDescriptor{ID: "ci/test", Kind: tc.Kind, Commands: []string{"ci/refresh", "ci/board"}}
			revisions := map[string]string{"one": "hash-one", "two": "hash-two"}
			if tc.Missing {
				revisions = nil
			}
			out := BindView(ViewModel{Components: tc.Components}, desc, commands, tc.Detail, revisions)
			control := out.Components[len(out.Components)-1]
			for len(control.Children) > 0 {
				control = control.Children[0]
			}
			if tc.Kind == "queue" {
				require.Equal(t, map[string]string{"two": "hash-two"}, out.TargetRevisions)
				require.Equal(t, tc.Target != "", out.TargetRevisions[tc.Selection] != "")
			} else if tc.Missing {
				require.Empty(t, out.TargetRevisions)
			} else {
				require.Equal(t, tc.Target, control.Ticket)
				require.Equal(t, revisions[tc.Target], out.TargetRevisions[control.Ticket])
			}
		})
	}
}

func TestBindViewCardPlacement(t *testing.T) {
	desc := ViewDescriptor{ID: "ci/cards", Kind: "card_badge", Commands: []string{"ci/board"}}
	commands := []CommandDescriptor{{ID: "ci/board", Scope: "board"}, {ID: "ci/refresh", Scope: "ticket"}}
	model := ViewModel{Components: []Component{
		{Type: "button", Command: "ci/board", Ticket: "one"},
		{Type: "badge", Ticket: "two", Text: "Failed"},
	}}
	revisions := map[string]string{"one": "hash-one", "two": "hash-two", "three": "hash-three"}
	board := BindView(model, desc, commands, "", revisions)
	require.Equal(t, "one", board.Components[0].Ticket)
	require.Empty(t, board.TargetRevisions)

	desc.Commands = append(desc.Commands, "ci/refresh")
	cards := BindView(model, desc, commands, "", revisions)
	require.Equal(t, "one", cards.Components[0].Ticket)
	require.Equal(t, map[string]string{"one": "hash-one", "two": "hash-two"}, cards.TargetRevisions)
}

func TestDecodeViewRejectsInvalidModels(t *testing.T) {
	desc := ViewDescriptor{ID: "ci/panel", Commands: []string{"ci/refresh"}}
	for _, data := range []string{
		``, `[]`, `{}`, `{"Components":[]}`, `{"components":null}`, `{"components":[null]}`,
		`{"components":[],"target_revisions":{"a":"forged"}}`,
		`{"components":[],"script":"run()"}`, `{"components":[],"components":[]}`, `{"components":[]} {}`,
		`{"components":[{"type":"text","text":"x","children":[{"type":"text","text":"y","onClick":"run()"}]}]}`,
		`{"components":[{"type":"text","\u0074ype":"button","command":"refresh"}]}`,
		`{"components":[{"type":"text","text":"ok","label":null}]}`,
	} {
		got, err := DecodeView(json.RawMessage(data), desc, nil)
		require.Error(t, err, data)
		require.Zero(t, got)
	}
}

func TestDecodeViewRejectsInvalidComponents(t *testing.T) {
	desc := ViewDescriptor{ID: "ci/panel", Commands: []string{"ci/refresh"}}
	tickets := map[string]bool{"t1": true, "t2": false}
	for _, tc := range []struct{ name, component string }{
		{"unknown type", `{"type":"html","text":"x"}`},
		{"unknown tone", `{"type":"text","text":"x","tone":"red"}`},
		{"empty text", `{"type":"text","text":" "}`},
		{"HTML label", `{"type":"stat","value":"4","label":"\u003cimg src=x onerror=alert(1)>"}`},
		{"terminal in table", `{"type":"table","columns":["Check"],"rows":[["\u001b[0m"]]}`},
		{"empty column", `{"type":"table","columns":[" "]}`},
		{"missing columns", `{"type":"table","rows":[["x"]]}`},
		{"uneven row", `{"type":"table","columns":["a","b"],"rows":[["x"]]}`},
		{"negative progress", `{"type":"progress","value":"-1"}`},
		{"large progress", `{"type":"progress","value":"101"}`},
		{"fractional progress", `{"type":"progress","value":"0.5"}`},
		{"numeric progress", `{"type":"progress","value":50}`},
		{"missing progress", `{"type":"progress"}`},
		{"unexpected table", `{"type":"text","text":"x","rows":[]}`},
		{"unexpected link", `{"type":"text","text":"x","url":"https://ci.example"}`},
		{"unexpected command", `{"type":"badge","text":"x","command":"refresh"}`},
		{"unexpected list", `{"type":"badge","text":"x","tickets":["t1"]}`},
		{"missing command", `{"type":"form"}`},
		{"undeclared command", `{"type":"button","command":"delete"}`},
		{"other plugin", `{"type":"button","command":"other/refresh"}`},
		{"nested command", `{"type":"text","text":"x","children":[{"type":"form","command":"ci/delete"}]}`},
		{"outside snapshot", `{"type":"button","command":"refresh","ticket":"t3"}`},
		{"nested ticket", `{"type":"text","text":"x","children":[{"type":"badge","text":"x","ticket":"t2"}]}`},
		{"denied list entry", `{"type":"ticket_list","tickets":["t1","t2"]}`},
		{"duplicate list entry", `{"type":"ticket_list","tickets":["t1","t1"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := json.RawMessage(`{"components":[{"type":"button","command":"refresh"},` + tc.component + `]}`)
			got, err := DecodeView(data, desc, tickets)
			require.Error(t, err)
			require.Zero(t, got)
		})
	}
}

func TestDecodeViewRequiresQualifiedDescriptor(t *testing.T) {
	data := json.RawMessage(`{"components":[{"type":"button","command":"refresh"}]}`)
	for _, desc := range []ViewDescriptor{
		{ID: "panel", Commands: []string{"ci/refresh"}},
		{ID: "ci/panel", Commands: []string{"refresh"}},
		{ID: "ci/panel", Commands: []string{"other/refresh"}},
	} {
		_, err := DecodeView(data, desc, nil)
		require.Error(t, err)
	}
}

func TestDecodeViewCardTickets(t *testing.T) {
	desc := ViewDescriptor{ID: "ci/badges", Kind: "card_badge"}
	data := json.RawMessage(`{"components":[{"type":"badge","ticket":"t1","text":"Ready"}]}`)
	_, err := DecodeView(data, desc, map[string]bool{"t1": true})
	require.NoError(t, err)
	_, err = DecodeView(data, desc, nil)
	require.Error(t, err)
	_, err = DecodeView(json.RawMessage(`{"components":[{"type":"badge","text":"Ready"}]}`), desc, map[string]bool{"t1": true})
	require.Error(t, err)
}

func TestDecodeViewRejectsUnsafeLinks(t *testing.T) {
	for _, link := range []string{
		"", "//ci.example", "/checks", "http://ci.example", "javascript:alert(1)", "data:text/html,test", "file:///tmp/build",
		"https:ci.example", "https:///build", "https://:443/path", "https://ci.example:99999", "https://user@ci.example",
		"https://ci.example/?token=hidden", "https://ci.example\\@other.example", "https://ci.example/path with spaces",
		"https://ci.example/%0d%0a", "https://ci.example/#%1b", "https://ci.example/%zz", "https://ci.example/%ff",
		"https://ci%E2%80%AE.example", "https://ci.example/%3Cscript%3E",
	} {
		data, err := json.Marshal(ViewModel{Components: []Component{{Type: "link", URL: link}}})
		require.NoError(t, err)
		_, err = DecodeView(data, ViewDescriptor{ID: "ci/panel"}, nil)
		require.Error(t, err, link)
	}
}

func TestDecodeViewLimits(t *testing.T) {
	desc := ViewDescriptor{ID: "ci/panel"}
	txt := Component{Type: "text", Text: "x"}
	nested := txt
	for i := 1; i < maxViewDepth; i++ {
		nested = Component{Type: "text", Text: "x", Children: []Component{nested}}
	}
	decode := func(c Component) error {
		data, err := json.Marshal(ViewModel{Components: []Component{c}})
		require.NoError(t, err)
		_, err = DecodeView(data, desc, nil)
		return err
	}
	oversized := `{"components":[]}` + strings.Repeat(" ", maxDisplayBytes)
	_, err := DecodeView(json.RawMessage(oversized), desc, nil)
	require.ErrorContains(t, err, "bytes")
	require.NoError(t, decode(nested))
	require.ErrorContains(t, decode(Component{Type: "text", Text: "x", Children: []Component{nested}}), "levels")
	many := txt
	for range maxViewComponents - 1 {
		many.Children = append(many.Children, txt)
	}
	require.NoError(t, decode(many))
	many.Children = append(many.Children, txt)
	require.ErrorContains(t, decode(many), "components")
	require.ErrorContains(t, decode(Component{Type: "text", Text: strings.Repeat("x", maxViewTextBytes+1)}), "bytes")
	require.ErrorContains(t, decode(Component{Type: "table", Columns: make([]string, maxViewColumns+1)}), "columns")
	rows := make([][]string, maxViewRows+1)
	for i := range rows {
		rows[i] = []string{"passed"}
	}
	require.ErrorContains(t, decode(Component{Type: "table", Columns: []string{"x"}, Rows: rows}), "rows")
	tickets := make(map[string]bool)
	list := Component{Type: "ticket_list"}
	for i := range maxViewRows + 1 {
		id := fmt.Sprintf("ticket-%d", i)
		tickets[id] = true
		list.Tickets = append(list.Tickets, id)
	}
	data, err := json.Marshal(ViewModel{Components: []Component{list}})
	require.NoError(t, err)
	_, err = DecodeView(data, desc, tickets)
	require.ErrorContains(t, err, "entries")
}

func TestDecodeRichView(t *testing.T) {
	desc := ViewDescriptor{ID: "ci/releases", Kind: "page", Features: []string{"rich_views"}}
	data := json.RawMessage(`{"components":[
		{"type":"section","label":"Checks","children":[
			{"type":"tabs","children":[
				{"type":"tab","label":"Source","children":[{"text":"if x < 3 then\n\treturn true\nend","type":"code"}]},
				{"type":"tab","label":"Changes","children":[{"type":"diff","lines":[
					{"kind":"context","text":""},{"kind":"remove","text":"x = 1"},{"kind":"add","text":"x = 2"}]}]}]}]},
		{"type":"timeline","children":[{"type":"event","label":"Built","children":[{"type":"badge","text":"Passed"}]}]}
	]}`)
	model, err := DecodeView(data, desc, nil)
	require.NoError(t, err)
	tabs := model.Components[0].Children[0].Children
	require.Equal(t, "if x < 3 then\n\treturn true\nend", tabs[0].Children[0].Text)
	require.Equal(t, []DiffLine{{Kind: "context"}, {Kind: "remove", Text: "x = 1"}, {Kind: "add", Text: "x = 2"}}, tabs[1].Children[0].Lines)
	encoded, err := json.Marshal(model)
	require.NoError(t, err)
	require.JSONEq(t, string(data), string(encoded))
	for _, features := range [][]string{nil, {"view_controls"}} {
		desc.Features = features
		_, err := DecodeView(data, desc, nil)
		require.ErrorContains(t, err, "rich_views")
	}
}

func TestDecodeRichViewRejectsInvalidContent(t *testing.T) {
	desc := ViewDescriptor{ID: "ci/releases", Kind: "page", Features: []string{"rich_views"}}
	for _, component := range []string{
		`{"type":"section","label":" " ,"children":[{"type":"text","text":"ok"}]}`,
		`{"type":"section","label":"Checks","children":[]}`,
		`{"type":"tab","label":"Builds","children":[{"type":"text","text":"ok"}]}`,
		`{"type":"event","label":"Builds","children":[{"type":"text","text":"ok"}]}`,
		`{"type":"tabs","children":[{"type":"text","text":"ok"}]}`,
		`{"type":"timeline","children":[{"type":"text","text":"ok"}]}`,
		`{"type":"tabs","children":[]}`,
		`{"type":"code","text":" "}`,
		`{"type":"code","text":"ok","children":[{"type":"text","text":"ok"}]}`,
		`{"type":"code","text":"ok","script":"alert(1)"}`,
		`{"type":"code","text":"<script>alert(1)</script>"}`,
		`{"type":"code","text":"JaVaScript\n:alert(1)"}`,
		`{"type":"code","text":"ok\rhidden"}`,
		`{"type":"code","text":"\u001b[2J"}`,
		`{"type":"code","text":"ok","path":"/tmp/build"}`,
		`{"type":"code","text":"cat /etc/passwd"}`,
		`{"type":"code","text":"C:\\private\\file"}`,
		`{"type":"code","text":"file:///tmp/build"}`,
		`{"type":"code","label":"../secret","text":"ok"}`,
		`{"type":"text","text":"ok\nnext"}`,
		`{"type":"text","text":"ok","lines":[]}`,
		`{"type":"diff","lines":[]}`,
		`{"type":"diff","lines":[{"kind":"patch","text":"ok"}]}`,
		`{"type":"diff","lines":[{"kind":"add"}]}`,
		`{"type":"diff","lines":[{"kind":"add","text":"ok","path":"foo"}]}`,
		`{"type":"diff","lines":[{"kind":"context","text":"line\nline"}]}`,
		`{"type":"diff","lines":[{"kind":"remove","text":"\u009b31m"}]}`,
		`{"type":"diff","lines":[{"kind":"add","text":"<b>unsafe</b>"}]}`,
		`{"type":"diff","lines":[{"kind":"add","text":"../../private"}]}`,
	} {
		got, err := DecodeView(json.RawMessage(`{"components":[`+component+`]}`), desc, nil)
		require.Error(t, err, component)
		require.Zero(t, got)
	}
}

func TestRichViewLimits(t *testing.T) {
	desc := ViewDescriptor{ID: "ci/releases", Kind: "page", Features: []string{"rich_views"}}
	diff := Component{Type: "diff"}
	for range maxViewRows {
		diff.Lines = append(diff.Lines, DiffLine{Kind: "add", Text: "x"})
	}
	decode := func(components ...Component) error {
		raw, err := json.Marshal(ViewModel{Components: components})
		require.NoError(t, err)
		_, err = DecodeView(raw, desc, nil)
		return err
	}
	require.NoError(t, decode(diff, diff), "lines are not components")
	diff.Lines = append(diff.Lines, DiffLine{Kind: "context"})
	require.ErrorContains(t, decode(diff), "lines")
	code := Component{Type: "code", Text: strings.Repeat("x", maxViewTextBytes+1)}
	require.ErrorContains(t, decode(code), "bytes")
	code.Text = "ok"
	for range maxViewDepth {
		code = Component{Type: "section", Label: "More", Children: []Component{code}}
	}
	require.ErrorContains(t, decode(code), "levels")
}

func TestValidateDisplayJSON(t *testing.T) {
	require.NoError(t, ValidateDisplayJSON(json.RawMessage(`{"summary":"Tests < 3s ✓","data":[1,true,{"name":"Build & test"}]}`)))
	for _, data := range []string{
		``, `{`, `{} []`, `{"ok":1,"ok":2}`, `{"\u003cscript>" : 1}`, `{"nested":["<b>bad</b>"]}`,
		`{"x":"JaVaScRiPt:alert(1)"}`, `{"x":"data:text/html,test"}`, `{"nested":[{"x":"\u001b]52;;data\u0007"}]}`,
		`{"\u009b31m":"x"}`, `{"x":"\r"}`, `{"x":"\u007f"}`, `{"x":"\u0000"}`, `{"x":"\u202e"}`,
		`{"x":"\ud800"}`, "\"\xff\"", `"` + strings.Repeat("x", maxDisplayBytes) + `"`,
		strings.Repeat("[", 100) + strings.Repeat("]", 100),
	} {
		require.Error(t, ValidateDisplayJSON(json.RawMessage(data)), "accepted %.80q", data)
	}
}
