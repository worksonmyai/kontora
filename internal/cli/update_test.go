package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func updateTestConfig(dir string) *config.Config {
	return &config.Config{
		TicketsDir: dir,
		Statuses:   []string{"blocked"},
		Pipelines: map[string]config.PipelineDefinition{
			"one-stage": {Legacy: config.Pipeline{{Stage: "s1", Agent: "a1", OnSuccess: "done", OnFailure: "pause"}}},
			"two-stage": {Legacy: config.Pipeline{{Stage: "s1", Agent: "a1", OnSuccess: "next", OnFailure: "pause"}, {Stage: "s2", Agent: "a1", OnSuccess: "done", OnFailure: "pause"}}},
		},
		Agents: map[string]config.Agent{"a1": {Binary: "true"}},
		Notifications: config.Notifications{Channels: map[string]config.NotifyChannel{
			"tg": {}, "hook": {},
		}},
	}
}

func TestUpdate_UpdatesSelectedFields(t *testing.T) {
	for _, tc := range []struct {
		name         string
		req          web.UpdateTicketRequest
		wantNotify   []string
		wantChannels []string
	}{
		{name: "body and pipeline", req: web.UpdateTicketRequest{Pipeline: new("two-stage"), Body: new("# Updated body\n\nNew content.\n")}, wantNotify: []string{"paused"}, wantChannels: []string{"tg"}},
		{name: "notify only", req: web.UpdateTicketRequest{Notify: []string{"done", "waiting", "blocked"}}, wantNotify: []string{"done", "waiting", "blocked"}, wantChannels: []string{"tg"}},
		{name: "channels only", req: web.UpdateTicketRequest{NotifyChannels: []string{"hook"}}, wantNotify: []string{"paused"}, wantChannels: []string{"hook"}},
		{name: "both notify fields", req: web.UpdateTicketRequest{Notify: []string{"human_review"}, NotifyChannels: []string{"hook"}}, wantNotify: []string{"human_review"}, wantChannels: []string{"hook"}},
		{name: "channels opt out", req: web.UpdateTicketRequest{NotifyChannels: []string{"none"}}, wantNotify: []string{"paused"}, wantChannels: []string{"none"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTicket(t, dir, "tst-001.md", `---
id: tst-001
status: open
pipeline: one-stage
path: ~/old/path
agent: a1
notify: [paused]
notify_channels: [tg]
---
# Original body
`)
			require.NoError(t, Update(updateTestConfig(dir), "tst-001", tc.req))
			stored, err := ticket.ParseFile(filepath.Join(dir, "tst-001.md"))
			require.NoError(t, err)
			assert.Equal(t, tc.wantNotify, stored.Notify.Statuses)
			assert.Equal(t, tc.wantChannels, stored.NotifyChannels)
			if tc.req.Pipeline != nil {
				assert.Equal(t, *tc.req.Pipeline, stored.Pipeline)
			} else {
				assert.Equal(t, "one-stage", stored.Pipeline)
			}
			if tc.req.Body != nil {
				assert.Equal(t, *tc.req.Body, stored.Body)
			} else {
				assert.Equal(t, "# Original body\n", stored.Body)
			}
			// Untouched fields stay intact.
			assert.Equal(t, "~/old/path", stored.Path)
			assert.Equal(t, "a1", stored.Agent)
		})
	}
}

func TestUpdate_DescriptionCompatibility(t *testing.T) {
	const prefix = "# Original\n\nDetails  \r\n\n"
	const tail = " \t## Notes \r\n\n**legacy**\n\nold note\n## Later\nkeep\n## Notes\nsecond section"
	for _, tc := range []struct {
		name    string
		req     web.UpdateTicketRequest
		want    string
		invalid bool
	}{
		{name: "omitted", want: prefix + tail},
		{name: "round trip", req: web.UpdateTicketRequest{Description: new(prefix)}, want: prefix + tail},
		{name: "replace", req: web.UpdateTicketRequest{Description: new("# Changed")}, want: "# Changed\n" + tail},
		{name: "clear", req: web.UpdateTicketRequest{Description: new("")}, want: tail},
		{name: "full body replaces notes", req: web.UpdateTicketRequest{Body: new("# Full\n## Notes\nreplacement")}, want: "# Full\n## Notes\nreplacement"},
		{name: "full body clears", req: web.UpdateTicketRequest{Body: new("")}},
		{name: "mixed fields", req: web.UpdateTicketRequest{Body: new(""), Description: new(""), Pipeline: new("two-stage")}, invalid: true},
		{name: "delimiter", req: web.UpdateTicketRequest{Description: new("new\n \t## Notes \r\n"), Pipeline: new("two-stage")}, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTicket(t, dir, "tst-desc.md", "---\nid: tst-desc\nstatus: open\npipeline: one-stage\ncustom: keep\n---\n"+prefix+tail)
			path := filepath.Join(dir, "tst-desc.md")
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			err = Update(updateTestConfig(dir), "tst-desc", tc.req)
			if tc.invalid {
				require.Error(t, err)
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				return
			}
			require.NoError(t, err)
			stored, err := ticket.ParseFile(path)
			require.NoError(t, err)
			assert.Equal(t, tc.want, stored.Body)
			assert.Equal(t, "one-stage", stored.Pipeline)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Contains(t, string(after), "custom: keep\n")
			if tc.want == prefix+tail {
				assert.Equal(t, before, after)
			}
		})
	}
}

func TestUpdate_ClearsAgentWithEmptyString(t *testing.T) {
	dir := t.TempDir()
	writeTicket(t, dir, "tst-002.md", `---
id: tst-002
status: paused
pipeline: one-stage
path: ~/repo
agent: a1
---
# Ticket
`)

	cfg := updateTestConfig(dir)
	require.NoError(t, Update(cfg, "tst-002", web.UpdateTicketRequest{Agent: new("")}))

	data, err := os.ReadFile(filepath.Join(dir, "tst-002.md"))
	require.NoError(t, err)
	content := string(data)
	assert.Contains(t, content, `agent: ""`)
	// Omitted fields are left intact.
	assert.Contains(t, content, "pipeline: one-stage")
	assert.Contains(t, content, "path: ~/repo")
}

// TestUpdate_NoneClearsFields covers the opt-out sentinel reaching update, so a
// user who learned "none" from kontora new does not get "unknown pipeline" here.
func TestUpdate_NoneClearsFields(t *testing.T) {
	cases := []struct {
		name    string
		req     web.UpdateTicketRequest
		want    string
		removed string
	}{
		{name: "pipeline", req: web.UpdateTicketRequest{Pipeline: new(config.NoneSentinel)}, want: `pipeline: ""`},
		{name: "agent", req: web.UpdateTicketRequest{Agent: new(config.NoneSentinel)}, want: `agent: ""`},
		{name: "notify", req: web.UpdateTicketRequest{Notify: []string{}}, want: "notify: []"},
		{name: "notify channels", req: web.UpdateTicketRequest{NotifyChannels: []string{}}, want: "notify: [done]", removed: "notify_channels:"},
		{name: "both notify fields", req: web.UpdateTicketRequest{Notify: []string{}, NotifyChannels: []string{}}, want: "notify: []", removed: "notify_channels:"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTicket(t, dir, "tst-none.md", `---
id: tst-none
status: open
pipeline: one-stage
path: ~/repo
agent: a1
notify: [done]
notify_channels: [tg]
---
# Body
`)

			cfg := updateTestConfig(dir)
			require.NoError(t, Update(cfg, "tst-none", tc.req))

			data, err := os.ReadFile(filepath.Join(dir, "tst-none.md"))
			require.NoError(t, err)
			assert.Contains(t, string(data), tc.want)
			stored, err := ticket.ParseBytes(data)
			require.NoError(t, err)
			if tc.req.Notify != nil {
				assert.Equal(t, tc.req.Notify, stored.Notify.Statuses)
			}
			if tc.req.NotifyChannels == nil {
				assert.Equal(t, []string{"tg"}, stored.NotifyChannels)
			}
			if tc.removed != "" {
				assert.NotContains(t, string(data), tc.removed)
			}
		})
	}
}

func TestUpdate_RejectsInvalidNotify(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  web.UpdateTicketRequest
		want string
	}{
		{name: "unknown status", req: web.UpdateTicketRequest{Notify: []string{"unknown_status"}}, want: "unknown_status"},
		{name: "none status", req: web.UpdateTicketRequest{Notify: []string{"none"}}, want: "none"},
		{name: "unknown channel", req: web.UpdateTicketRequest{NotifyChannels: []string{"ghost"}}, want: "ghost"},
		{name: "mixed none", req: web.UpdateTicketRequest{NotifyChannels: []string{"none", "tg"}}, want: "cannot be combined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			const original = "---\nid: tst-invalid\nstatus: open\nnotify: [done]\nnotify_channels: [tg]\n---\n# Body\n"
			writeTicket(t, dir, "tst-invalid.md", original)
			tc.req.Pipeline = new("two-stage")
			err := Update(updateTestConfig(dir), "tst-invalid", tc.req)
			require.ErrorIs(t, err, web.ErrInvalidNotify)
			assert.ErrorContains(t, err, tc.want)
			data, err := os.ReadFile(filepath.Join(dir, "tst-invalid.md"))
			require.NoError(t, err)
			assert.Equal(t, original, string(data), "invalid input must not write any fields")
		})
	}
}

func TestUpdate_AgentEpicRepository(t *testing.T) {
	path := initTestRepo(t)
	other := initTestRepo(t)
	for _, id := range []string{"e1", "child"} {
		t.Run(id, func(t *testing.T) {
			dir := t.TempDir()
			writeTicket(t, dir, "e1.md", fmt.Sprintf("---\nid: e1\nkind: epic\nepic_execution: agent\nstatus: open\npath: %q\n---\n# Epic\n", path))
			writeTicket(t, dir, "child.md", fmt.Sprintf("---\nid: child\nparent: e1\nstatus: open\npath: %q\n---\n# Child\n", path))
			cfg := updateTestConfig(dir)
			require.ErrorIs(t, Update(cfg, id, web.UpdateTicketRequest{Path: &other}), app.ErrInvalidState)
			tkt, err := ticket.ParseFile(filepath.Join(dir, id+".md"))
			require.NoError(t, err)
			assert.Equal(t, path, tkt.Path)
			require.NoError(t, Update(cfg, id, web.UpdateTicketRequest{Path: &path}))
		})
	}
}

func TestUpdate_AgentEpicBranchSeparation(t *testing.T) {
	path := initTestRepo(t)
	for _, tc := range []struct {
		name, id, mode string
		req            web.UpdateTicketRequest
		wantErr        bool
	}{
		{name: "child cannot take integration branch", id: "child", mode: "agent", req: web.UpdateTicketRequest{Branch: new("integration")}, wantErr: true},
		{name: "epic cannot take child branch", id: "e1", mode: "agent", req: web.UpdateTicketRequest{Branch: new("child-work")}, wantErr: true},
		{name: "whitespace cannot bypass separation", id: "child", mode: "agent", req: web.UpdateTicketRequest{Branch: new(" integration ")}, wantErr: true},
		{name: "child keeps separate branch and epic base", id: "child", mode: "agent", req: web.UpdateTicketRequest{Branch: new("other-child"), BaseBranch: new("integration")}},
		{name: "epic keeps separate branch", id: "e1", mode: "agent", req: web.UpdateTicketRequest{Branch: new("other-integration")}},
		{name: "passive parent remains grouping only", id: "child", req: web.UpdateTicketRequest{Branch: new("integration")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTicket(t, dir, "e1.md", fmt.Sprintf("---\nid: e1\nkind: epic\nepic_execution: %q\nstatus: paused\npath: %q\nbranch: integration\n---\n# Epic\n", tc.mode, path))
			writeTicket(t, dir, "child.md", fmt.Sprintf("---\nid: child\nparent: e1\nstatus: open\npath: %q\nbranch: child-work\n---\n# Child\n", path))
			file := filepath.Join(dir, tc.id+".md")
			before, err := os.ReadFile(file)
			require.NoError(t, err)
			err = Update(updateTestConfig(dir), tc.id, tc.req)
			if tc.wantErr {
				require.ErrorIs(t, err, app.ErrInvalidState)
				after, err := os.ReadFile(file)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				return
			}
			require.NoError(t, err)
			got, err := ticket.ParseFile(file)
			require.NoError(t, err)
			assert.Equal(t, *tc.req.Branch, got.Branch)
		})
	}
}

func TestUpdate_DanglingGroupingParent(t *testing.T) {
	dir := t.TempDir()
	path := initTestRepo(t)
	writeTicket(t, dir, "child.md", "---\nid: child\nparent: deleted-epic\nstatus: open\npath: old\n---\n# Child\n")
	require.NoError(t, Update(updateTestConfig(dir), "child", web.UpdateTicketRequest{Path: &path, Branch: new("child-work")}))
	got, err := ticket.ParseFile(filepath.Join(dir, "child.md"))
	require.NoError(t, err)
	assert.Equal(t, path, got.Path)
	assert.Equal(t, "deleted-epic", got.Parent)
}

func TestUpdate_AgentEpicRestrictions(t *testing.T) {
	path := initTestRepo(t)
	for _, tc := range []struct {
		name, status string
		req          web.UpdateTicketRequest
		allowed      bool
	}{
		{name: "edit draft", status: "open", req: web.UpdateTicketRequest{Body: new("updated")}, allowed: true},
		{name: "edit paused", status: "paused", req: web.UpdateTicketRequest{Agent: new("a1")}, allowed: true},
		{name: "branch", status: "open", req: web.UpdateTicketRequest{Branch: new("integration"), BaseBranch: new("main")}, allowed: true},
		{name: "no pipeline", status: "open", req: web.UpdateTicketRequest{Pipeline: new("one-stage")}},
		{name: "clear pipeline", status: "open", req: web.UpdateTicketRequest{Pipeline: new("none")}, allowed: true},
		{name: "running", status: "in_progress", req: web.UpdateTicketRequest{Body: new("updated")}},
		{name: "done", status: "done", req: web.UpdateTicketRequest{Body: new("updated")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			original := fmt.Sprintf("---\nid: e1\nkind: epic\nepic_execution: agent\nstatus: %s\npath: %q\n---\n# Epic\n", tc.status, path)
			writeTicket(t, dir, "e1.md", original)
			err := Update(updateTestConfig(dir), "e1", tc.req)
			if tc.allowed {
				require.NoError(t, err)
				tkt, err := ticket.ParseFile(filepath.Join(dir, "e1.md"))
				require.NoError(t, err)
				assert.True(t, tkt.IsAgentEpic())
				return
			}
			require.ErrorIs(t, err, app.ErrInvalidState)
			out, err := os.ReadFile(filepath.Join(dir, "e1.md"))
			require.NoError(t, err)
			assert.Equal(t, original, string(out))
		})
	}
}

func TestUpdate_StateGuard(t *testing.T) {
	cases := []struct {
		name    string
		status  string
		kind    string
		running string
		allowed bool
	}{
		{name: "in_progress", status: "in_progress"},
		{name: "custom active", status: "blocked", running: "running_status: blocked\n"},
		{name: "inherited active", status: "blocked", running: "<<: {running_status: blocked}\n"},
		{name: "custom parked", status: "blocked", allowed: true},
		{name: "stale snapshot", status: "blocked", running: "running_status: other\n", allowed: true},
		{name: "done", status: "done"},
		{name: "cancelled", status: "cancelled"},
		{name: "archived", status: "archived"},
		// An epic is editable in every status it derives. The statuses above
		// are refused because an agent owns the file or the work is over, and
		// an epic has neither: the brief is why the ticket exists.
		{name: "epic in_progress", status: "in_progress", kind: "epic", allowed: true},
		{name: "epic done", status: "done", kind: "epic", allowed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			kindLine := ""
			if tc.kind != "" {
				kindLine = "kind: " + tc.kind + "\n"
			}
			original := `---
id: tst-st
status: ` + tc.status + `
` + kindLine + tc.running + `pipeline: one-stage
path: ~/repo
---
# Body
`
			writeTicket(t, dir, "tst-st.md", original)

			cfg := updateTestConfig(dir)
			err := Update(cfg, "tst-st", web.UpdateTicketRequest{Body: new("changed")})
			data, readErr := os.ReadFile(filepath.Join(dir, "tst-st.md"))
			require.NoError(t, readErr)

			if tc.allowed {
				require.NoError(t, err)
				assert.Contains(t, string(data), "changed")
				return
			}
			require.ErrorIs(t, err, app.ErrInvalidState)
			// File must be untouched.
			assert.Equal(t, original, string(data))
		})
	}
}

func TestUpdate_ActionReservationHoldsCheckoutFields(t *testing.T) {
	for _, tc := range []struct {
		name    string
		req     web.UpdateTicketRequest
		allowed bool
	}{
		{name: "agent", req: web.UpdateTicketRequest{Agent: new("")}},
		{name: "path", req: web.UpdateTicketRequest{Path: new("~/other")}},
		{name: "branch", req: web.UpdateTicketRequest{Branch: new("other")}},
		{name: "base branch", req: web.UpdateTicketRequest{BaseBranch: new("develop")}},
		{name: "pipeline", req: web.UpdateTicketRequest{Pipeline: new("two-stage")}},
		{name: "body", req: web.UpdateTicketRequest{Body: new("changed\n")}, allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			original := `---
id: tst-act
status: open
pipeline: one-stage
path: ~/repo
agent: a1
action_run:
  id: act-1
  template: fix
  agent: a1
  state: running
  instance: other
  invocation: inv-1
  repository: /r
  worktree: /w
  branch: b
  head: h
---
# Body
`
			writeTicket(t, dir, "tst-act.md", original)
			err := Update(updateTestConfig(dir), "tst-act", tc.req)
			data, readErr := os.ReadFile(filepath.Join(dir, "tst-act.md"))
			require.NoError(t, readErr)
			if tc.allowed {
				require.NoError(t, err)
				assert.Contains(t, string(data), "changed")
				return
			}
			require.ErrorIs(t, err, ticket.ErrActionReserved)
			assert.Equal(t, original, string(data))
		})
	}
}

func TestUpdate_AllowsCustomStatus(t *testing.T) {
	dir := t.TempDir()
	writeTicket(t, dir, "tst-cs.md", `---
id: tst-cs
status: blocked
pipeline: one-stage
path: ~/repo
---
# Body
`)

	cfg := updateTestConfig(dir)
	require.NoError(t, Update(cfg, "tst-cs", web.UpdateTicketRequest{Body: new("# Edited\n")}))

	data, err := os.ReadFile(filepath.Join(dir, "tst-cs.md"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "# Edited")
}

func TestUpdate_UnknownPipeline(t *testing.T) {
	dir := t.TempDir()
	writeTicket(t, dir, "tst-up.md", `---
id: tst-up
status: open
path: ~/repo
---
# Body
`)

	cfg := updateTestConfig(dir)
	err := Update(cfg, "tst-up", web.UpdateTicketRequest{Pipeline: new("does-not-exist")})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown pipeline")
}

func TestUpdate_ValidatesPipelineAssignment(t *testing.T) {
	for _, tc := range []struct {
		name, source, target, saved, want string
		uninitialized                     bool
	}{
		{"idle draft to graph", "one-stage", "graph", "", "", false},
		{"same entry is not initialization", "one-stage", "graph", "stage: s1\n", "dashboard initialization form", false},
		{"matching cursor on uninitialized draft", "one-stage", "graph", "stage: s1\n", "kontora init --pipeline", true},
		{"schedule without a cursor", "one-stage", "graph", "scheduled_at: 2090-01-02T03:04:05Z\n", "saved schedule", false},
		{"legacy run without a cursor", "one-stage", "graph", "started_at: 2026-01-02T03:04:05Z\n", "workflow migration guide", false},
		{"missing legacy cursor", "two-stage", "one-stage", "stage: s2\n", "does not exist in the legacy list", false},
		{"legacy cursor to standalone", "two-stage", "none", "stage: s2\n", "standalone run", false},
		{"compatible legacy cursor and schedule", "one-stage", "two-stage", "stage: s1\nscheduled_at: 2090-01-02T03:04:05Z\n", "", false},
		{"branch ticket to pull request workflow", "one-stage", "review-pr", "branch: feature/x\nbase_branch: main\ninputs:\n  target:\n    type: git_branch\n    project: p\n    branch: feature/x\n    source: local\n    sha: " + strings.Repeat("a", 40) + "\n    base: main\n    base_sha: " + strings.Repeat("b", 40) + "\n", `this ticket follows input "target"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := updateTestConfig(dir)
			cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Entry: "s1"}}
			cfg.Pipelines["review-pr"] = config.PipelineDefinition{Legacy: cfg.Pipelines["one-stage"].Legacy,
				Inputs: []config.InputDefinition{{ID: "pull_request", Type: config.InputGitHubPR}}}
			text := fmt.Sprintf("---\nid: tst-pipeline\nstatus: open\nkontora: %t\npipeline: %s\n%s---\n# Original\n", !tc.uninitialized, tc.source, tc.saved)
			writeTicket(t, dir, "tst-pipeline.md", text)
			path := filepath.Join(dir, "tst-pipeline.md")
			body := "# Updated\n"
			err := Update(cfg, "tst-pipeline", web.UpdateTicketRequest{Pipeline: &tc.target, Body: &body})
			if tc.want != "" {
				require.ErrorIs(t, err, app.ErrInvalidState)
				assert.ErrorContains(t, err, tc.want)
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, text, string(data))
				require.NoError(t, Update(cfg, "tst-pipeline", web.UpdateTicketRequest{Pipeline: &tc.source, Body: &body}))
			} else {
				require.NoError(t, err)
			}
			updated, err := ticket.ParseFile(path)
			require.NoError(t, err)
			before, err := ticket.ParseBytes([]byte(text))
			require.NoError(t, err)
			wantPipeline := tc.target
			if tc.want != "" {
				wantPipeline = tc.source
			}
			assert.Equal(t, wantPipeline, updated.Pipeline)
			assert.Equal(t, body, updated.Body)
			assert.Equal(t, before.Stage, updated.Stage)
			assert.Equal(t, before.ScheduledAt, updated.ScheduledAt)
			assert.Equal(t, before.StartedAt, updated.StartedAt)
		})
	}
}

func TestUpdate_UnknownAgent(t *testing.T) {
	dir := t.TempDir()
	writeTicket(t, dir, "tst-ua.md", `---
id: tst-ua
status: open
path: ~/repo
---
# Body
`)

	cfg := updateTestConfig(dir)
	err := Update(cfg, "tst-ua", web.UpdateTicketRequest{Agent: new("ghost")})
	require.ErrorIs(t, err, app.ErrUnknownAgent)
}
