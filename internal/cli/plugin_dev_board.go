package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/fixture"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func renderDevPackage(ctx context.Context, root string) ([]byte, error) {
	snapshot, err := packagefs.Load(root)
	if err != nil {
		return nil, err
	}
	tests := fixtureNames(snapshot)
	if len(tests) == 0 {
		tests = []string{""}
	}
	var page bytes.Buffer
	for _, name := range tests {
		if err := renderDevFixture(ctx, &page, root, snapshot, name); err != nil {
			if name == "" {
				return nil, fmt.Errorf("sample board: %w (add a fixture under tests/ to supply settings and tickets)", err)
			}
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return page.Bytes(), nil
}

// Keep the disposable delivery journals outside the watched tree.
func devScratch(root string) (string, error) {
	tmp, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", err
	}
	tmp, err = filepath.EvalSymlinks(tmp)
	if err != nil {
		return "", err
	}
	pkg, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	for dir := tmp; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err != nil {
			return "", err
		}
		if os.SameFile(pkg, info) {
			return "", errors.New("set TMPDIR outside the plugin package")
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return os.MkdirTemp(tmp, "kontora-plugin-dev-*")
}

func renderDevFixture(ctx context.Context, page *bytes.Buffer, root string, snapshot packagefs.Snapshot, name string) error {
	data := snapshot.Files[name]
	if name == "" {
		data = []byte(`{"version":2,"grants":["tickets.read","state.read"],"steps":[{"method":"view"}]}`)
	}
	seq, err := fixture.ParseSequence(name, data)
	if err != nil {
		return err
	}
	dir, err := devScratch(root)
	if err != nil {
		return err
	}
	runner, err := newFixtureRunner(ctx, root, snapshot, seq)
	if err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	defer runner.close()
	runner.dir, runner.journals = dir, make(map[string]*event.Journal)
	desc := runner.plugin.Descriptor
	if page.Len() == 0 {
		header := struct {
			pluginwire.Descriptor
			Digest string
		}{desc, fmt.Sprintf("%x", snapshot.Digest[:6])}
		if err := devBoard.ExecuteTemplate(page, "header", header); err != nil {
			return err
		}
	}
	if err := devBoard.ExecuteTemplate(page, "fixture", name); err != nil {
		return err
	}
	if name == "" {
		seq.Steps = sampleDevViews(runner.plugin)
		if len(seq.Steps) == 0 {
			return nil
		}
	}
	if err := validateFixtureWith("plugin_with", seq.PluginWith, desc.Settings); err != nil {
		return err
	}
	for i, step := range seq.Steps {
		if err := runner.run(ctx, step); err != nil {
			return fmt.Errorf("fixture step %d (%s): %w", i+1, step.Method, err)
		}
		if err := runner.renderStep(page, i+1, step); err != nil {
			return err
		}
		if page.Len() > 8<<20 {
			return errors.New("plugin preview exceeds 8 MiB")
		}
	}
	return nil
}

func sampleDevViews(plugin registry.InteractivePlugin) []fixture.Step {
	steps := make([]fixture.Step, len(plugin.Descriptor.Views))
	for i, view := range plugin.Descriptor.Views {
		steps[i] = fixture.Step{Method: "view", ID: view.ID}
		if slices.Contains(view.Features, "review_report") {
			steps[i].Input = json.RawMessage(`{"tickets":[{"id":"demo-1","title":"Check the release","status":"todo","revision":"v1","review":{"id":"review-demo","run":0,"stage":"build","project":"demo"}}]}`)
		} else if view.Query != nil {
			steps[i].Input = json.RawMessage(`{"tickets":[{"id":"demo-1","title":"Check the release","status":"todo"}],"page":{"query":{},"total":1,"snapshot":"sample"}}`)
		} else if slices.Contains(plugin.Grants, "tickets.read") {
			steps[i].Input = json.RawMessage(`{"tickets":[{"id":"demo-1","title":"Check the release","status":"todo"}]}`)
		}
	}
	return steps
}

func (r *pluginTestRunner) renderStep(page io.Writer, number int, step fixture.Step) error {
	// Never render transcripts, state or private job data. Only show job
	// display text the author explicitly asserted in a passing fixture.
	var row struct {
		Number        int
		Method, ID    string
		ExpectedError bool
		TicketID      string
		fixtureViewInput
		Job struct {
			Progress string `json:"progress"`
			Result   string `json:"result"`
		}
		Calls []struct {
			Op string `json:"op"`
		}
		pluginwire.ViewModel
	}
	row.Number, row.Method, row.ID, row.ExpectedError = number, step.Method, step.ID, step.Error != nil
	if step.Method == "view" && step.Error == nil {
		row.ID, row.Components = r.inspected.desc.ID, r.inspected.components
		row.fixtureViewInput = r.inspected.fixtureViewInput
	} else if step.Method == "job" && step.Result != nil {
		if err := json.Unmarshal(step.Result, &row.Job); err != nil {
			return err
		}
	} else if step.Input != nil {
		var input struct {
			TicketID string `json:"ticket_id"`
		}
		if err := json.Unmarshal(step.Input, &input); err != nil {
			return err
		}
		row.TicketID = input.TicketID
	}
	if step.Expect != nil {
		if err := json.Unmarshal(step.Expect, &row.Calls); err != nil {
			return err
		}
	}
	return devBoard.ExecuteTemplate(page, "step", row)
}

var devBoard = template.Must(template.New("board").Parse(`
{{define "header"}}<h1>{{.Name}} {{.Version}}</h1>
<p>Read-only fixture board for <code>{{.Digest}}</code>. Refresh after editing the package.</p>
<p>Capabilities: {{range .Capabilities}}<code>{{.}}</code> {{else}}none{{end}}</p>{{end}}
{{define "fixture"}}<h2>{{if .}}{{.}}{{else}}Sample board{{end}}</h2>
{{if not .}}<p>Add a JSON fixture under <code>tests/</code> to preview your own tickets and provider responses.</p>{{end}}{{end}}
{{define "step"}}<h3>{{.Number}}. {{.Method}} {{.ID}} {{.TicketID}}</h3>
{{if .ExpectedError}}Expected error{{else if eq .Method "view"}}
{{with .Page}}<p>{{len $.Tickets}} of {{.Total}} tickets
{{with .Query}}{{if .Text}} · Search: {{.Text}}{{end}}{{if .Project}} · Project: {{.Project}}{{end}}{{if .Status}} · Status: {{.Status}}{{end}}{{if .Sort}} · Sort: {{.Sort}}{{end}}{{if .Cursor}} <button disabled>Previous</button>{{end}}{{end}}
{{if .Next}} <button disabled>Next</button>{{end}}</p>{{end}}
{{range .Tickets}}<p><code>{{.ID}}</code> {{.Title}} {{.Status}}</p>{{end}}
{{range .Components}}{{template "component" .}}{{else}}No components{{end}}
{{else}}Passed{{with .Job.Progress}}<p>Progress: {{.}}</p>{{end}}{{with .Job.Result}}<pre>{{.}}</pre>{{end}}{{end}}
{{if .Calls}}<p>Fixture calls: {{range .Calls}}<code>{{.Op}}</code> {{end}}</p>{{end}}{{end}}
{{define "component"}}<div>
{{if .Command}}{{if .Row}}Row {{.Row}}: {{end}}<button disabled>{{.Label}} {{.Command}}</button> {{.DisabledReason}}{{else}}<strong>{{.Label}}</strong>{{end}}
{{if eq .Type "code"}}<pre><code>{{.Text}}</code></pre>{{else if eq .Type "diff"}}<pre>{{range .Lines}}{{if eq .Kind "add"}}+{{else if eq .Kind "remove"}}-{{else}} {{end}} {{.Text}}
{{end}}</pre>{{else}}{{.Text}}{{end}} {{.Value}} {{.Ticket}} {{.URL}}
{{if .Columns}}<table><thead><tr>{{range .Columns}}<th>{{.}}</th>{{end}}</tr></thead>
<tbody>{{range .Rows}}<tr>{{range .}}<td>{{.}}</td>{{end}}</tr>{{end}}</tbody></table>{{end}}
{{if .Tickets}}<ul>{{range .Tickets}}<li>{{.}}</li>{{end}}</ul>{{end}}
{{range .Actions}}{{template "component" .}}{{end}}
{{if eq .Type "timeline"}}<ol>{{range .Children}}<li>{{template "component" .}}</li>{{end}}</ol>
{{else if eq .Type "tabs"}}{{range .Children}}<section>{{template "component" .}}</section>{{end}}
{{else}}{{range .Children}}{{template "component" .}}{{end}}{{end}}</div>{{end}}`))
