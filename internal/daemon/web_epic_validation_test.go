package daemon

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestDaemon_UpdateEpicExecutionSettings(t *testing.T) {
	for _, tc := range []struct {
		name, id, branch    string
		wantErr, pathUpdate bool
	}{
		{name: "child follows fresh parent repository", id: "epc-child", branch: "child-work", pathUpdate: true},
		{name: "child takes integration branch", id: "epc-child", branch: "integration", wantErr: true},
		{name: "epic takes child branch", id: "epc-a", branch: "child-work", wantErr: true},
		{name: "child keeps independent branch", id: "epc-child", branch: "other-child"},
		{name: "epic keeps independent branch", id: "epc-a", branch: "other-integration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEpicAgentHarness(t)
			h.cfg.AutoPickUp = new(false)
			d := h.newDaemon(h.cfg)
			for id, md := range map[string]string{
				"epc-a":     h.agentEpicMD("epc-a", "paused"),
				"epc-child": h.epicChildMD("epc-child", "open", "epc-a", "2026-01-02T00:00:00Z"),
			} {
				path := h.writeTicket(id+".md", md)
				tkt, err := ticket.ParseFile(path)
				require.NoError(t, err)
				branch := "integration"
				if id == "epc-child" {
					branch = "child-work"
				}
				require.NoError(t, tkt.SetField("branch", branch))
				data, err := tkt.Marshal()
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, data, 0o644))
				d.installTicketLocked(id, newTicketState(tkt, path))
			}
			file := filepath.Join(h.tasksDir, tc.id+".md")
			before, err := os.ReadFile(file)
			require.NoError(t, err)
			req := web.UpdateTicketRequest{Branch: &tc.branch, BaseBranch: new("integration")}
			if tc.pathUpdate {
				other := initRepo(t)
				parentPath := filepath.Join(h.tasksDir, "epc-a.md")
				parent, err := ticket.ParseFile(parentPath)
				require.NoError(t, err)
				require.NoError(t, parent.SetField("path", other))
				data, err := parent.Marshal()
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(parentPath, data, 0o644))
				req.Path = &other
			}
			err = d.UpdateTicket(tc.id, req)
			if tc.wantErr {
				require.ErrorIs(t, err, web.ErrInvalidState)
				after, err := os.ReadFile(file)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.branch, h.readTask(tc.id+".md").Branch)
		})
	}
}

func TestDaemon_EpicActivationReadsCurrentFiles(t *testing.T) {
	for _, entry := range []string{"run", "init", "run active", "retry"} {
		for _, tc := range []struct {
			name, childEdit, unrelatedMarkdown string
			wantErr, unset                     bool
			stageOnly, annotation              bool
		}{
			{name: "unset child pipeline", wantErr: true, unset: true},
			{name: "child repository changed", childEdit: "repository", wantErr: true},
			{name: "new child", childEdit: "new", wantErr: true},
			{name: "malformed known child", childEdit: "malformed", wantErr: true},
			{name: "clean store"},
			{name: "stage-only reset", stageOnly: true},
			{name: "preserve queued annotation", annotation: true},
			{name: "unrelated notes", unrelatedMarkdown: "# Unrelated notes\n"},
			{name: "unrelated invalid YAML", unrelatedMarkdown: "---\nid: unrelated\nstatus: [\n---\n# Invalid\n"},
		} {
			t.Run(entry+"/"+tc.name, func(t *testing.T) {
				h := newEpicAgentHarness(t)
				h.cfg.AutoPickUp = new(false)
				if tc.unset {
					h.cfg.Projects["repo"] = config.Project{Path: h.repoDir, Pipeline: "two-stage"}
				}
				if tc.annotation {
					h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: workflowTestGraph()}
					h.cfg.Projects["repo"] = config.Project{Path: h.repoDir, EpicChildPipeline: "graph"}
				}
				d := h.newDaemon(h.cfg)
				epic := h.epicMD("epc-a", "open")
				switch entry {
				case "run active":
					epic = h.agentEpicMD("epc-a", "open")
				case "retry":
					epic = h.agentEpicMD("epc-a", "paused")
				}
				childStatus, childPipeline := "open", "two-stage"
				if tc.stageOnly {
					childPipeline = "one-stage"
				}
				childFields := "pipeline: " + childPipeline + "\nstage: step2\n"
				if tc.annotation {
					childStatus = "todo"
					childFields += "annotation_return_status: open\n"
				}
				child := strings.Replace(h.epicChildMD("epc-child", childStatus, "epc-a", "2026-01-02T00:00:00Z"), "pipeline: one-stage\n", childFields, 1)
				for id, md := range map[string]string{
					"epc-a":     epic,
					"epc-child": child,
				} {
					path := h.writeTicket(id+".md", md)
					tkt, err := ticket.ParseFile(path)
					require.NoError(t, err)
					d.installTicketLocked(id, newTicketState(tkt, path))
				}
				if tc.unrelatedMarkdown != "" {
					h.writeTicket("unrelated-notes.md", tc.unrelatedMarkdown)
				}
				ids := []string{"epc-a", "epc-child"}
				childID := "epc-child"
				switch tc.childEdit {
				case "new":
					childID = "epc-new"
					h.writeTicket(childID+".md", fmt.Sprintf("---\nid: %s\nparent: epc-a\nstatus: open\npath: %q\n---\n# New child\n", childID, initRepo(t)))
					assert.NotContains(t, d.tickets, childID)
					ids = append(ids, childID)
				case "repository":
					other := initRepo(t)
					h.writeTicket(childID+".md", strings.Replace(child, "path: "+h.repoDir, "path: "+other, 1))
					assert.Equal(t, h.repoDir, d.tickets[childID].ticket.Path, "the watcher has not adopted the local edit")
				case "malformed":
					h.writeTicket(childID+".md", "# Broken child\n")
				}
				if tc.annotation {
					d.enqueue(d.tickets[childID].ticket)
					require.True(t, d.queued[childID])
				}
				before := make(map[string]string, len(ids))
				for _, id := range ids {
					file := filepath.Join(h.tasksDir, id+".md")
					data, err := os.ReadFile(file)
					require.NoError(t, err)
					before[file] = string(data)
				}
				var err error
				switch entry {
				case "init":
					err = d.InitTicket("epc-a", web.InitTicketRequest{Status: "todo"})
				case "retry":
					err = d.RetryTicket("epc-a")
				default:
					err = d.RunTicket("epc-a")
				}
				if tc.wantErr {
					switch {
					case tc.unset:
						require.ErrorIs(t, err, web.ErrInvalidState)
						assert.ErrorContains(t, err, "epic_child_pipeline")
						assert.ErrorContains(t, err, h.repoDir)
						assert.ErrorContains(t, err, "add or update the matching project entry")
						assert.ErrorContains(t, err, "non-publishing pipeline")
					case tc.childEdit == "malformed":
						require.ErrorContains(t, err, "no frontmatter found")
					default:
						require.ErrorIs(t, err, web.ErrInvalidState)
						assert.ErrorContains(t, err, "child "+childID+" must use the same repository as epic epc-a")
					}
					for file, data := range before {
						after, readErr := os.ReadFile(file)
						require.NoError(t, readErr)
						assert.Equal(t, data, string(after), file)
					}
					assert.Empty(t, d.queue)
					assert.Empty(t, d.queued)
					return
				}
				require.NoError(t, err)
				assert.True(t, h.readTask("epc-a.md").IsAgentEpic())
				assert.True(t, d.queued["epc-a"])
				got := h.readTask("epc-child.md")
				if tc.annotation {
					assert.True(t, d.queued["epc-child"])
					assert.Len(t, d.queue, 2)
					file := filepath.Join(h.tasksDir, "epc-child.md")
					after, err := os.ReadFile(file)
					require.NoError(t, err)
					assert.Equal(t, before[file], string(after))
					assert.Equal(t, ticket.StatusTodo, got.Status)
					assert.Equal(t, ticket.StatusOpen, got.AnnotationReturnStatus)
					return
				}
				assert.Len(t, d.queue, 1)
				assert.Equal(t, ticket.StatusOpen, got.Status)
				assert.Equal(t, "one-stage", got.Pipeline)
				assert.Equal(t, "step1", got.Stage)
				notes := ticket.ParseNotes(got.Body)
				require.Len(t, notes, 1)
				assert.Equal(t, ticket.SystemAuthor, notes[0].Author)
				if tc.stageOnly {
					assert.Contains(t, got.Body, "stage reset from step2 to step1 for epic epc-a")
				} else {
					assert.Contains(t, got.Body, "pipeline changed from two-stage to one-stage for epic epc-a")
				}
			})
		}
	}
}

func TestDaemon_RunActiveEpicRejectsChangedSnapshot(t *testing.T) {
	h := newEpicAgentHarness(t)
	h.cfg.AutoPickUp = new(false)
	d := h.newDaemon(h.cfg)
	epic := h.agentEpicMD("epc-a", "open")
	child := strings.Replace(h.epicChildMD("epc-child", "open", "epc-a", "2026-01-02T00:00:00Z"), "pipeline: one-stage\n", "pipeline: two-stage\nstage: step2\n", 1)
	for id, md := range map[string]string{"epc-a": epic, "epc-child": child} {
		file := h.writeTicket(id+".md", md)
		tkt, err := ticket.ParseFile(file)
		require.NoError(t, err)
		d.installTicketLocked(id, newTicketState(tkt, file))
	}
	other := initRepo(t)
	edited := strings.Replace(child, "path: "+h.repoDir, "path: "+other, 1)
	bin := t.TempDir()
	pending := filepath.Join(bin, "edited-child.md")
	require.NoError(t, os.WriteFile(pending, []byte(edited), 0o644))
	git, err := exec.LookPath("git")
	require.NoError(t, err)
	childFile := filepath.Join(h.tasksDir, "epc-child.md")
	// Change the file after the initial participant read, while Git resolves the
	// old paths. Only validation against the scoped repository sees the change.
	script := fmt.Sprintf("#!/bin/sh\nif test -f %q; then mv %q %q || exit 1; fi\nexec %q \"$@\"\n", pending, pending, childFile, git)
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	err = d.RunTicket("epc-a")
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.ErrorContains(t, err, "execution settings changed for epc-a")
	for file, want := range map[string]string{"epc-a.md": epic, "epc-child.md": edited} {
		got, err := os.ReadFile(filepath.Join(h.tasksDir, file))
		require.NoError(t, err)
		assert.Equal(t, want, string(got), file)
	}
	assert.Empty(t, d.queue)
	assert.Empty(t, d.queued)
}

func TestDaemon_LocalEpicInitQueuesWithoutAutoPickup(t *testing.T) {
	h := newEpicAgentHarness(t)
	h.cfg.AutoPickUp = new(false)
	calls := make(chan RunnerParams, 1)
	d := h.newDaemon(h.cfg, WithRunner(epicBlockingRunner(calls)))
	h.writeTicket("epc-a.md", h.epicMD("epc-a", "open"))
	child := h.epicChildMD("epc-child", "open", "epc-a", "2026-01-02T00:00:00Z")
	h.writeTicket("epc-child.md", child)
	stop := startDaemon(t, d)
	defer stop()
	waitEpicIndexed(t, d, "epc-a")

	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, d.tmuxSession, testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	defer func() { require.NoError(t, srv.Shutdown(context.Background())) }()
	cfg := *h.cfg
	host, port, err := net.SplitHostPort(srv.Addr())
	require.NoError(t, err)
	cfg.Web.Host = host
	cfg.Web.Port, err = strconv.Atoi(port)
	require.NoError(t, err)
	require.NoError(t, cli.Enable(&cfg, "epc-a", cli.EnableOpts{Status: "todo"}, io.Discard))
	p := awaitEpicAgent(t, calls)
	assert.Equal(t, "epc-a", p.TicketID)
	got := h.waitForStatus("epc-a.md", ticket.StatusInProgress, 5*time.Second)
	assert.True(t, got.IsAgentEpic())
	assert.Equal(t, "step1", h.readTask("epc-child.md").Stage)
	require.NoError(t, d.PauseTicket("epc-a"))
	waitForAgentsDone(t, d, 5*time.Second)
}

func TestDaemon_InitGroupingChildDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, parent, pipeline, stored string
		cached, finalPath, unset       bool
		wantPipeline                   string
		wantErr                        bool
	}{
		{name: "missing uncached parent", wantPipeline: "two-stage"},
		{name: "deleted cached parent", parent: "deleted", cached: true, wantPipeline: "two-stage"},
		{name: "uncached passive parent", parent: "epic", wantPipeline: "one-stage"},
		{name: "uncached active parent", parent: "agent", wantPipeline: "one-stage"},
		{name: "cached passive parent", parent: "epic", cached: true, wantPipeline: "one-stage"},
		{name: "ordinary parent", parent: "ordinary", wantPipeline: "two-stage"},
		{name: "malformed uncached parent", parent: "malformed", wantErr: true},
		{name: "malformed cached parent", parent: "malformed", cached: true, wantErr: true},
		{name: "uncached parent id mismatch", parent: "mismatch", wantErr: true},
		{name: "cached parent id mismatch", parent: "mismatch", cached: true, wantErr: true},
		{name: "explicit named pipeline", parent: "epic", pipeline: "two-stage", wantPipeline: "two-stage"},
		{name: "stored pipeline wins", parent: "epic", stored: "two-stage", wantPipeline: "two-stage"},
		{name: "request overrides stored pipeline", parent: "epic", stored: "two-stage", pipeline: "retry-stage", wantPipeline: "retry-stage"},
		{name: "standalone keeps independent agent", parent: "epic", pipeline: "none"},
		{name: "explicit pipeline skips extra lookup", parent: "malformed", pipeline: "two-stage", wantPipeline: "two-stage"},
		{name: "standalone skips extra lookup", parent: "malformed", pipeline: "none"},
		{name: "unset child default skips extra lookup", parent: "malformed", unset: true, wantPipeline: "two-stage"},
		{name: "request final path controls defaults", parent: "epic", finalPath: true, wantPipeline: "retry-stage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			project := config.Project{Path: h.repoDir, Pipeline: "two-stage", EpicChildPipeline: "one-stage", Agent: "agent2"}
			if tc.unset {
				project.EpicChildPipeline = ""
			}
			h.cfg.Projects = map[string]config.Project{"repo": project}
			reqPath := ""
			if tc.finalPath {
				reqPath = initRepo(t)
				h.cfg.Projects["other"] = config.Project{Path: reqPath, Pipeline: "retry-stage", Agent: "agent2"}
			}
			d := h.newDaemon(h.cfg)
			if tc.parent != "" {
				md := h.epicMD("epc-parent", "open")
				if tc.parent == "agent" {
					md = h.agentEpicMD("epc-parent", "open")
				}
				path := h.writeTicket("epc-parent.md", md)
				if tc.cached {
					parent, err := ticket.ParseFile(path)
					require.NoError(t, err)
					d.installTicketLocked(parent.ID, newTicketState(parent, path))
				}
				switch tc.parent {
				case "deleted":
					require.NoError(t, os.Remove(path))
				case "malformed":
					h.writeTicket("epc-parent.md", "---\nid: [\n---\n")
				case "mismatch":
					h.writeTicket("epc-parent.md", h.epicMD("different-id", "open"))
				case "ordinary":
					h.writeTicket("epc-parent.md", "---\nid: epc-parent\nstatus: open\n---\n# Ordinary\n")
				}
			}
			path := h.writeTicket("child.md", fmt.Sprintf("---\nid: child\nparent: epc-parent\nstatus: open\npath: %q\npipeline: %q\n---\n# Child\n", h.repoDir, tc.stored))
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			tkt, err := ticket.ParseFile(path)
			require.NoError(t, err)
			d.installTicketLocked("child", newTicketState(tkt, path))
			err = d.InitTicket("child", web.InitTicketRequest{Status: "todo", Pipeline: tc.pipeline, Path: reqPath})
			if tc.wantErr {
				require.Error(t, err)
				after, readErr := os.ReadFile(path)
				require.NoError(t, readErr)
				assert.Equal(t, before, after)
				assert.False(t, d.tickets["child"].ticket.Kontora)
				assert.Empty(t, d.queue)
				return
			}
			require.NoError(t, err)
			got := h.readTask("child.md")
			assert.Equal(t, ticket.StatusTodo, got.Status)
			assert.Equal(t, tc.wantPipeline, got.Pipeline)
			assert.Equal(t, "agent2", got.Agent)
			if reqPath != "" {
				assert.Equal(t, reqPath, got.Path)
			}
			assert.Len(t, d.queue, 1)
		})
	}
}
