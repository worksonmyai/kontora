package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func remoteActionHarnesses(t *testing.T) (laptop, studio *testHarness) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(config.PathEnvVar, "")
	t.Setenv(config.TicketsDirEnvVar, "")
	t.Setenv(config.LegacyTicketsDirEnvVar, "")
	laptop, studio = remoteHarness(t, "laptop"), remoteHarness(t, "studio")
	laptop.cfg.AttachmentsDir, studio.cfg.AttachmentsDir = t.TempDir(), t.TempDir()
	studio.cfg.TmuxSession += "-studio"
	return laptop, studio
}

func startRemoteActions(t *testing.T, laptop, studio *testHarness, opts ...Option) (*Daemon, *Daemon, remoteActionAPI) {
	t.Helper()
	// Studio needs the client token at startup. Only the laptop needs Studio's assigned port.
	connectRemote(t, laptop, studio, "")
	owner := studio.newDaemon(studio.cfg, opts...)
	runDaemon(t, owner)
	require.NotNil(t, owner.webAddr.Load())
	laptop.cfg.RemoteServers[0].URL = "http://" + *owner.webAddr.Load()
	board := laptop.newDaemon(laptop.cfg)
	runDaemon(t, board)
	require.NotNil(t, board.webAddr.Load())
	return board, owner, remoteActionAPI{
		base:  "http://" + *board.webAddr.Load() + "/api/servers/server-studio/",
		token: laptop.cfg.Web.Token.Literal,
	}
}

func waitForStudioCard(t *testing.T, board *Daemon, studio *testHarness, status ticket.Status) {
	t.Helper()
	require.Eventually(t, func() bool {
		cards, live := board.RemoteCards("server-studio")
		return live && slices.ContainsFunc(cards, func(card web.TicketInfo) bool {
			return card.ID == "same" && card.Status == string(status)
		})
	}, 5*time.Second, 20*time.Millisecond, "waiting for the Studio card to show %s", status)
	require.Equal(t, status, studio.readTask("same.md").Status)
}

func TestRemoteServerActions(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	laptop.cfg.DefaultPipeline = "laptop-only"
	laptop.cfg.Pipelines["laptop-only"] = laptop.cfg.Pipelines["one-stage"]
	studio.cfg.DefaultPipeline = "studio-build"
	studio.cfg.Projects = map[string]config.Project{"studio-project": {Path: studio.repoDir}}
	studio.cfg.Agents["builder"] = config.Agent{Binary: "studio-builder"}
	studio.cfg.Pipelines["studio-build"] = config.PipelineDefinition{Legacy: config.Pipeline{
		{Stage: "step2", Agent: "builder", OnSuccess: "done", OnFailure: "pause"},
	}}
	studio.cfg.Templates = map[string]config.TicketTemplate{
		"implement-handoff": {
			Name: "Implement handoff", Pipeline: "studio-build",
			Title: "Implement {{ inputs.handoff.name }}", Body: "Digest: {{ inputs.handoff.sha256 }}",
			Inputs: []config.InputDefinition{{ID: "handoff", Label: "Design", Type: config.InputFile, Required: true}},
		},
	}

	started := make(chan RunnerParams, 2)
	finish := make(chan struct{})
	runner := func(ctx context.Context, p RunnerParams) (process.Result, error) {
		now := time.Now()
		started <- p
		select {
		case <-ctx.Done():
			return process.Result{StartedAt: now, ExitedAt: time.Now(), ExitCode: -1, Termination: process.TerminationProcessGroupGone}, ctx.Err()
		case <-finish:
			return process.Result{StartedAt: now, ExitedAt: time.Now()}, nil
		}
	}

	board, owner, api := startRemoteActions(t, laptop, studio, WithRunner(runner))
	request := api.request
	waitForStudioCard(t, board, studio, ticket.StatusOpen)

	localCards := board.PrimaryCards()
	require.Len(t, localCards, 1)
	require.Equal(t, "laptop same", localCards[0].Title)
	localPath := filepath.Join(laptop.tasksDir, "same.md")
	original, err := os.ReadFile(localPath)
	require.NoError(t, err)
	checkLaptop := func(t *testing.T) {
		t.Helper()
		require.Equal(t, localCards, board.PrimaryCards())
		require.Equal(t, []string{localPath}, boardTickets(t, laptop.tasksDir))
		data, err := os.ReadFile(localPath)
		require.NoError(t, err)
		require.Equal(t, original, data)
		require.Empty(t, boardFiles(t, laptop.cfg.AttachmentsDir))
		require.Empty(t, boardFiles(t, laptop.wtDir))
		require.Zero(t, board.RunningAgents())
	}

	t.Run("create with owner defaults", func(t *testing.T) {
		var cfg web.ConfigInfo
		request(t, "GET", "config", nil, http.StatusOK, &cfg)
		require.Equal(t, "studio", cfg.InstanceName)
		require.Equal(t, "studio-build", cfg.DefaultPipeline)
		require.Contains(t, cfg.Pipelines, "studio-build")
		require.NotContains(t, cfg.Pipelines, "laptop-only")
		require.Contains(t, cfg.Agents, "builder")
		require.Len(t, cfg.Projects, 1)
		require.Equal(t, studio.repoDir, cfg.Projects[0].Path)

		before := boardTickets(t, studio.tasksDir)
		draft := web.CreateTicketRequest{Title: "Studio draft", Path: cfg.Projects[0].Path, Status: "open", Pipeline: "laptop-only"}
		request(t, "POST", "tickets", draft, http.StatusBadRequest, nil)
		require.Equal(t, before, boardTickets(t, studio.tasksDir))
		checkLaptop(t)

		draft.Pipeline = ""
		var created web.TicketInfo
		request(t, "POST", "tickets", draft, http.StatusCreated, &created)
		require.Len(t, boardTickets(t, studio.tasksDir), len(before)+1)
		stored := studio.readTask(created.ID + ".md")
		require.Equal(t, "Studio draft", stored.Title())
		require.Equal(t, "studio-build", stored.Pipeline)
		require.Equal(t, studio.repoDir, stored.Path)
		checkLaptop(t)
	})

	t.Run("preview and create with attachment", func(t *testing.T) {
		before := boardTickets(t, studio.tasksDir)
		meta := fileMetaOf("studio design.zip", handoffZip)
		var preview web.TemplateTicketPreview
		request(t, "POST", "templates/preview", fileRequest(studio, meta, ""), http.StatusOK, &preview)
		require.Equal(t, "studio", preview.Instance)
		require.Equal(t, "studio-build", preview.Pipeline)
		require.Equal(t, "Implement studio design.zip", preview.Title)
		require.Equal(t, "Digest: "+meta.SHA256, preview.Body)
		require.NotEmpty(t, preview.PreviewToken)
		require.Equal(t, before, boardTickets(t, studio.tasksDir))
		require.Empty(t, boardFiles(t, studio.cfg.AttachmentsDir))

		q := url.Values{"name": {meta.Name}, "size": {strconv.FormatInt(meta.Size, 10)}, "sha256": {meta.SHA256}}
		var staged attachments.Staged
		request(t, "POST", "attachments?"+q.Encode(), handoffZip, http.StatusCreated, &staged)
		require.NotEmpty(t, staged.UploadID)
		draft := fileRequest(studio, meta, staged.UploadID)
		draft.PreviewToken = preview.PreviewToken
		var created web.TicketInfo
		request(t, "POST", "templates/create", draft, http.StatusCreated, &created)
		require.Len(t, boardTickets(t, studio.tasksDir), len(before)+1)
		stored := studio.readTask(created.ID + ".md")
		require.Equal(t, preview.Title, stored.Title())
		require.Contains(t, stored.Body, preview.Body)
		require.Equal(t, preview.Pipeline, stored.Pipeline)
		require.Equal(t, draft.Template, stored.Template)
		require.Equal(t, stored.Inputs, created.Inputs)
		file := stored.Inputs.Files()["handoff"]
		require.NotEmpty(t, file.ID)
		path, got, err := owner.OpenTicketAttachment(t.Context(), created.ID, file.ID)
		require.NoError(t, err)
		require.Equal(t, meta, got)
		require.FileExists(t, path)
		downloaded := request(t, "GET", "tickets/"+created.ID+"/files/"+file.ID, nil, http.StatusOK, nil)
		require.Equal(t, handoffZip, downloaded)
		checkLaptop(t)
	})

	t.Run("edit, run, pause and retry with matching IDs", func(t *testing.T) {
		var detail web.TicketInfo
		request(t, "GET", "tickets/same", nil, http.StatusOK, &detail)
		require.Equal(t, "studio same", detail.Title)
		require.True(t, detail.CanControl)
		require.True(t, detail.CanEdit)
		require.False(t, detail.CanClaim)
		require.NotEmpty(t, detail.EditRevision)
		edit := web.EditTicketRequest{
			ExpectedEditRevision: detail.EditRevision, Description: new("# Studio build"), Pipeline: new("studio-build"),
		}
		var saved web.TicketInfo
		request(t, "PUT", "tickets/same/edit", edit, http.StatusOK, &saved)
		require.NotEqual(t, detail.EditRevision, saved.EditRevision)
		edit.Description = new("# Stale edit")
		conflict := request(t, "PUT", "tickets/same/edit", edit, http.StatusConflict, nil)
		require.Contains(t, string(conflict), "ticket changed")
		stored := studio.readTask("same.md")
		require.Equal(t, "Studio build", stored.Title())
		require.Equal(t, saved.EditRevision, stored.EditRevision())
		var updated web.TicketInfo
		request(t, "GET", "tickets/same", nil, http.StatusOK, &updated)
		require.NotNil(t, updated.RunPreview)
		require.Equal(t, "builder", updated.RunPreview.Agent)
		require.Equal(t, studio.repoDir, updated.RunPreview.Repo)
		checkLaptop(t)

		launch := func(action string) {
			t.Helper()
			var result web.TicketInfo
			request(t, "POST", "tickets/same/"+action, nil, http.StatusOK, &result)
			require.Equal(t, "same", result.ID)
			require.Equal(t, "studio-build", result.Pipeline)
			select {
			case p := <-started:
				require.Equal(t, "same", p.TicketID)
				require.Equal(t, "studio-builder", p.Binary)
				require.Equal(t, mustEvalDir(t, filepath.Join(studio.wtDir, studio.repoName, "same")), mustEvalDir(t, p.Dir))
				require.Equal(t, mustEvalDir(t, studio.tasksDir), p.Env[config.TicketsDirEnvVar])
				require.FileExists(t, filepath.Join(p.Dir, ".git"))
			case <-time.After(5 * time.Second):
				t.Fatalf("Studio did not start the agent after %s", action)
			}
			waitForStudioCard(t, board, studio, ticket.StatusInProgress)
			checkLaptop(t)
		}
		launch("run")
		var paused web.TicketInfo
		request(t, "POST", "tickets/same/pause", nil, http.StatusOK, &paused)
		require.Equal(t, "paused", paused.Status)
		require.Eventually(t, func() bool { return owner.RunningAgents() == 0 }, 5*time.Second, 20*time.Millisecond)
		waitForStudioCard(t, board, studio, ticket.StatusPaused)
		checkLaptop(t)
		launch("retry")
		close(finish)
		waitForStudioCard(t, board, studio, ticket.StatusDone)
		require.Eventually(t, func() bool { return owner.RunningAgents() == 0 }, 5*time.Second, 20*time.Millisecond)
		checkLaptop(t)
	})
}

func seedRemoteReview(t *testing.T, h *testHarness, pipeline string) {
	t.Helper()
	name := h.cfg.InstanceName
	mustGit(t, h.repoDir, "branch", "review")
	writeFileOnBranch(t, h.repoDir, "review", name+".txt", name+"\n")
	md := h.taskMD("same", "human_review", pipeline)
	fields := `stage: step1
branch: review
base_branch: main
final_summary: ` + name + ` outcome
history:
  - stage: step1
  - stage: step1
    run: 1
    raw_log_id: retry
`
	md = strings.Replace(md, "\n---\n", "\n"+fields+"---\n", 1)
	h.writeTicket("same.md", strings.Replace(md, "Test ticket", name, 1))
	writeSidecar(t, h.logsDir, "same", "step1", 1, logfmt.Tape{Version: logfmt.TapeVersion, Events: []logfmt.Event{
		{Kind: "text", Text: name + " start"}, {Kind: "text", Text: name + " finish"},
	}})
	raw := session.RawLogPath(h.logsDir, "same", "retry", "step1")
	require.NoError(t, os.MkdirAll(filepath.Dir(raw), 0o700))
	require.NoError(t, os.WriteFile(raw, []byte(name+" raw log\n"), 0o600))
}

func TestRemoteServerOutputAndReview(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	seedRemoteReview(t, laptop, "one-stage")
	seedRemoteReview(t, studio, "retry-stage")
	board, owner, api := startRemoteActions(t, laptop, studio)
	waitForStudioCard(t, board, studio, ticket.StatusHumanReview)
	ticketBytes := func(h *testHarness) []byte {
		t.Helper()
		data, err := os.ReadFile(h.taskPath("same.md"))
		require.NoError(t, err)
		return data
	}
	original := ticketBytes(laptop)
	localCards := board.PrimaryCards()

	t.Run("page and revalidate the owner's transcript", func(t *testing.T) {
		const path = "tickets/same/activity?stage=step1&run=1&limit=1"
		var latest web.ActivityInfo
		_, headers := api.requestWithHeaders(t, "GET", path, nil, nil, http.StatusOK, &latest)
		tag := headers.Get("ETag")
		require.NotEmpty(t, tag)
		require.Equal(t, "events", latest.Source)
		require.Equal(t, "step1", latest.Stage)
		require.Equal(t, 1, latest.Run)
		require.Equal(t, 1, latest.Offset)
		require.NotNil(t, latest.Tape)
		require.Equal(t, []logfmt.Event{{Kind: "text", Text: "studio finish"}}, latest.Tape.Events)
		body, headers := api.requestWithHeaders(t, "GET", path, nil, http.Header{"If-None-Match": {tag}}, http.StatusNotModified, nil)
		require.Empty(t, body)
		require.Equal(t, tag, headers.Get("ETag"))

		before := path + "&before=" + strconv.Itoa(latest.Offset)
		var prior web.ActivityInfo
		api.requestWithHeaders(t, "GET", before, nil, http.Header{"If-Match": {tag}}, http.StatusOK, &prior)
		require.Zero(t, prior.Offset)
		require.NotNil(t, prior.Tape)
		require.Equal(t, []logfmt.Event{{Kind: "text", Text: "studio start"}}, prior.Tape.Events)

		local, err := board.GetActivity(web.ActivityQuery{ID: "same", Stage: "step1", Run: 1, Limit: 1})
		require.NoError(t, err)
		require.NotEmpty(t, local.ETag)
		api.requestWithHeaders(t, "GET", before, nil, http.Header{"If-Match": {local.ETag}}, http.StatusPreconditionFailed, nil)
	})

	t.Run("read the owner's raw run and branch", func(t *testing.T) {
		log := api.request(t, "GET", "tickets/same/logs?stage=step1&run=1", nil, http.StatusOK, nil)
		require.JSONEq(t, `{"stage":"step1","run":1,"content":"studio raw log\n"}`, string(log))
		var changes web.OpeningChanges
		api.request(t, "GET", "tickets/same/changes?view=opening", nil, http.StatusOK, &changes)
		require.Equal(t, "same", changes.ID)
		require.Equal(t, studio.repoDir, changes.Path)
		require.Equal(t, "review", changes.Branch)
		require.Equal(t, []web.FileChangeInfo{{Path: "studio.txt", Added: 1}}, changes.Files)
		require.Len(t, changes.Commits, 1)
		require.Equal(t, "add studio.txt", changes.Commits[0].Subject)
		var refreshed web.ChangesInfo
		api.request(t, "GET", "tickets/same/changes", nil, http.StatusOK, &refreshed)
		require.Equal(t, changes.ChangesInfo, refreshed)
	})

	outcome := func() web.TicketInfo {
		t.Helper()
		var info web.TicketInfo
		api.request(t, "GET", "tickets/same/review-outcome", nil, http.StatusOK, &info)
		require.Equal(t, "same", info.ID)
		require.Equal(t, "studio same", info.Title)
		require.Equal(t, "human_review", info.Status)
		require.Equal(t, "studio outcome", info.FinalSummary)
		require.NotEmpty(t, info.ReviewRevision)
		return info
	}
	opened := outcome()
	var detail web.TicketInfo
	api.request(t, "GET", "tickets/same", nil, http.StatusOK, &detail)
	require.Equal(t, opened.ReviewRevision, detail.ReviewRevision)
	// A note changes the reviewed document without changing the displayed outcome.
	require.NoError(t, owner.AddNote("same", web.AddNoteRequest{Author: "reviewer", Text: "Checked on Studio"}))
	edited := ticketBytes(studio)
	require.Contains(t, string(edited), "Checked on Studio")
	const complete = "tickets/same/review-complete"
	for _, tc := range []struct {
		path string
		body any
		want string
	}{
		{complete, web.ReviewCompleteRequest{ReviewRevision: opened.ReviewRevision}, "ticket same changed"},
		{"tickets/same/move", map[string]string{"status": "done"}, "review-complete"},
		{"tickets/same/skip", nil, "review-complete"},
	} {
		conflict, headers := api.requestWithHeaders(t, "POST", tc.path, tc.body, nil, http.StatusConflict, nil)
		require.Contains(t, string(conflict), tc.want, tc.path)
		require.Empty(t, headers.Get("X-Kontora-Not-Sent"), tc.path)
		require.Equal(t, edited, ticketBytes(studio), tc.path)
		require.Equal(t, original, ticketBytes(laptop), tc.path)
	}

	fresh := outcome()
	require.NotEqual(t, opened.ReviewRevision, fresh.ReviewRevision)
	var done web.TicketInfo
	api.request(t, "POST", complete, web.ReviewCompleteRequest{ReviewRevision: fresh.ReviewRevision}, http.StatusOK, &done)
	require.Equal(t, "same", done.ID)
	require.Equal(t, "done", done.Status)
	require.Equal(t, "studio outcome", done.FinalSummary)
	require.Empty(t, done.ReviewRevision)
	waitForStudioCard(t, board, studio, ticket.StatusDone)
	require.Contains(t, studio.readTask("same.md").Body, "Checked on Studio")
	require.Equal(t, original, ticketBytes(laptop))
	require.Equal(t, localCards, board.PrimaryCards())
}

func TestRemoteServerWorkflow(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	studio.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "approval",
		Nodes: []config.WorkflowNode{{ID: "approval", Type: "wait", Mode: "human"}, {ID: "done", Type: "end", Status: "done"}},
		Edges: []config.WorkflowEdge{cardProgressEdge("approval", "released", "done")}}}
	for _, h := range []*testHarness{laptop, studio} {
		md := h.taskMD("same", "open", "one-stage")
		if h == studio {
			md = h.taskMD("same", "open", "graph")
		}
		h.writeTicket("same.md", strings.Replace(md, "Test ticket", h.cfg.InstanceName, 1))
	}
	original, err := os.ReadFile(laptop.taskPath("same.md"))
	require.NoError(t, err)
	board, _, api := startRemoteActions(t, laptop, studio)
	waitForStudioCard(t, board, studio, ticket.StatusOpen)
	waiting := func() web.WorkflowReleaseRequest {
		t.Helper()
		waitForStudioCard(t, board, studio, ticket.StatusPaused)
		state := studio.readTask("same.md").GraphState
		require.NotNil(t, state.Wait)
		return web.WorkflowReleaseRequest{ExecutionID: state.ExecutionID, WaitID: state.Wait.ID, Revision: state.Revision, Reason: "Checked"}
	}
	api.request(t, "POST", "tickets/same/run", nil, http.StatusOK, nil)
	first := waiting()
	first.RequestID = "first"
	var receipt ticket.WorkflowReceipt
	api.request(t, "POST", "tickets/same/workflow-release", first, http.StatusOK, &receipt)
	require.Equal(t, "first", receipt.RequestID)
	waitForStudioCard(t, board, studio, ticket.StatusDone)
	stored, err := os.ReadFile(studio.taskPath("same.md"))
	require.NoError(t, err)
	require.Contains(t, string(stored), "operator: laptop")

	stale := first
	stale.RequestID = "stale"
	api.request(t, "POST", "tickets/same/workflow-release", stale, http.StatusConflict, nil)

	var preview web.WorkflowRestartPreview
	api.request(t, "GET", "tickets/same/workflow-restart-preview?node=approval", nil, http.StatusOK, &preview)
	restart := web.WorkflowRestartFromRequest{Node: "approval", PreviewToken: preview.PreviewToken}
	var restarted web.TicketInfo
	api.request(t, "POST", "tickets/same/workflow-restart-from", restart, http.StatusOK, &restarted)
	second := waiting()
	require.NotEqual(t, first.ExecutionID, second.ExecutionID)
	api.request(t, "POST", "tickets/same/workflow-restart-from", restart, http.StatusConflict, nil)

	api.request(t, "POST", "tickets/same/move", map[string]string{"status": "cancelled"}, http.StatusOK, nil)
	waitForStudioCard(t, board, studio, ticket.StatusCancelled)
	api.request(t, "POST", "tickets/same/workflow-restart", nil, http.StatusOK, nil)
	require.NotEqual(t, second.ExecutionID, waiting().ExecutionID)
	api.request(t, "POST", "tickets/same/move", map[string]string{"status": "cancelled"}, http.StatusOK, nil)
	waitForStudioCard(t, board, studio, ticket.StatusCancelled)

	var archived, detail, restored web.TicketInfo
	api.request(t, "POST", "tickets/same/archive", map[string]string{"note": "Shipped"}, http.StatusOK, &archived)
	require.Equal(t, "archived", archived.Status)
	require.Eventually(t, func() bool {
		cards, _ := board.RemoteCards("server-studio")
		return len(cards) == 0
	}, 5*time.Second, 20*time.Millisecond, "an archived ticket leaves the board")
	api.request(t, "GET", "tickets/same", nil, http.StatusOK, &detail)
	require.Equal(t, "archived", detail.Status)
	require.True(t, detail.CanControl)
	api.request(t, "POST", "tickets/same/restore", nil, http.StatusOK, &restored)
	require.Equal(t, "cancelled", restored.Status)
	waitForStudioCard(t, board, studio, ticket.StatusCancelled)

	api.request(t, "DELETE", "tickets/same", nil, http.StatusBadRequest, nil)
	api.requestWithHeaders(t, "DELETE", "tickets/same", nil, http.Header{"X-Kontora-Confirm": {"delete-ticket-file"}}, http.StatusNoContent, nil)
	require.NoFileExists(t, studio.taskPath("same.md"))
	kept, err := os.ReadFile(laptop.taskPath("same.md"))
	require.NoError(t, err)
	require.Equal(t, original, kept)
}

func TestRemoteServerOperationsKeepReviewCheck(t *testing.T) {
	laptop, studio := remoteActionHarnesses(t)
	// Both restarts would reach Done in a single save.
	studio.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "again",
		Nodes: []config.WorkflowNode{{ID: "again", Type: "loop", Max: 1}, {ID: "done", Type: "end", Status: "done"}, {ID: "stop", Type: "end", Status: "paused"}},
		Edges: []config.WorkflowEdge{cardProgressEdge("again", "repeat", "done"), cardProgressEdge("again", "exhausted", "stop")}}}
	seedRemoteReview(t, studio, "graph")
	board, owner, api := startRemoteActions(t, laptop, studio)
	waitForStudioCard(t, board, studio, ticket.StatusHumanReview)
	require.NoError(t, owner.WorkflowRestart("same"), "Studio's own board can restart it")
	require.Equal(t, ticket.StatusDone, studio.readTask("same.md").Status)
	require.NoError(t, owner.MoveTicket("same", "human_review"))
	var preview web.WorkflowRestartPreview
	api.request(t, "GET", "tickets/same/workflow-restart-preview?node=again", nil, http.StatusOK, &preview)
	restart := web.WorkflowRestartFromRequest{Node: "again", PreviewToken: preview.PreviewToken}
	for _, tc := range []struct {
		action string
		body   any
		want   string
	}{
		{"workflow-release", web.WorkflowReleaseRequest{ExecutionID: "e", WaitID: "w", RequestID: "r", Reason: "Checked"}, ""},
		{"workflow-restart", nil, "use review-complete"},
		{"workflow-restart-from", restart, "use review-complete"},
		{"archive", map[string]string{"note": "Shipped"}, "cannot archive"},
		{"restore", nil, "not archived"},
	} {
		reply := api.request(t, "POST", "tickets/same/"+tc.action, tc.body, http.StatusConflict, nil)
		require.Contains(t, string(reply), tc.want, tc.action)
		require.Equal(t, ticket.StatusHumanReview, studio.readTask("same.md").Status, tc.action)
	}
}

func TestPeerTransitionsUseOwnerStatusOnDisk(t *testing.T) {
	for _, tc := range []struct {
		pipeline, stage string
		final           bool
	}{
		{"two-stage", "step1", false},
		{"two-stage", "step2", true},
		{"graph", "finish", true},
	} {
		t.Run(tc.pipeline+"/"+tc.stage, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: cardProgressGraph()}
			d := h.newDaemon(h.cfg)
			path := h.writeTicket("same.md", h.taskMD("same", "open", tc.pipeline))
			require.NoError(t, d.SetStage("same", tc.stage))

			// The file changed before the owner's watcher could update the Open card.
			stored := h.readTask("same.md")
			require.NoError(t, stored.SetField("status", "human_review"))
			before, err := stored.Marshal()
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, before, 0o600))
			require.ErrorIs(t, d.MovePeerTicket(t.Context(), "same", "done"), web.ErrInvalidState)
			result, err := d.SkipPeerStage(t.Context(), "same", "")
			if !tc.final {
				require.NoError(t, err)
				require.Equal(t, "todo", result.Status)
				require.Equal(t, "step2", result.Stage)
				require.NoError(t, d.MovePeerTicket(t.Context(), "same", "done"))
				return
			}
			require.ErrorIs(t, err, web.ErrInvalidState)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Empty(t, d.queued)
			require.NoError(t, d.SkipStage("same"))
			require.Equal(t, ticket.StatusDone, h.readTask("same.md").Status)
		})
	}
}

type remoteActionAPI struct {
	base, token string
}

func (api remoteActionAPI) request(t *testing.T, method, path string, body any, status int, out any) []byte {
	t.Helper()
	data, _ := api.requestWithHeaders(t, method, path, body, nil, status, out)
	return data
}

func (api remoteActionAPI) requestWithHeaders(t *testing.T, method, path string, body any, headers http.Header, status int, out any) ([]byte, http.Header) {
	t.Helper()
	var input io.Reader
	var contentType string
	switch v := body.(type) {
	case nil:
	case []byte:
		input, contentType = bytes.NewReader(v), "application/octet-stream"
	default:
		data, err := json.Marshal(v)
		require.NoError(t, err)
		input, contentType = bytes.NewReader(data), "application/json"
	}
	req, err := http.NewRequestWithContext(t.Context(), method, api.base+path, input)
	require.NoError(t, err)
	if headers != nil {
		req.Header = headers.Clone()
	}
	req.Header.Set("Authorization", "Bearer "+api.token)
	if input != nil {
		req.Header.Set("Content-Type", contentType)
	}
	client := http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, status, resp.StatusCode, "%s %s: %s", method, path, data)
	if out != nil {
		require.NoError(t, json.Unmarshal(data, out), "%s %s: %s", method, path, data)
		if info, ok := out.(*web.TicketInfo); ok {
			require.Equal(t, "server-studio", info.Source)
		}
	}
	return data, resp.Header
}
