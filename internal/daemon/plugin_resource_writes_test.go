package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func pluginWriteInput(id, revision, request, fields string) json.RawMessage {
	if fields != "" {
		fields = "," + fields
	}
	return json.RawMessage(fmt.Sprintf(`{"id":%q,"source":"primary","revision":%q,"request_id":%q%s}`, id, revision, request, fields))
}

func requirePluginWriteError(t *testing.T, err error, code string) {
	t.Helper()
	var failure *pluginwire.ResourceError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, code, failure.Code, failure.Message)
}

func TestPluginWriteDraftAndExplicitRun(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(true)
	d := h.newDaemon(h.cfg)
	host := &pluginHost{d: d, name: "reviewer"}
	input := json.RawMessage(fmt.Sprintf(`{"request_id":"draft","title":"Draft","path":%q}`, h.repoDir))
	raw, err := host.Resource(t.Context(), "tickets.create", input)
	require.NoError(t, err)
	requirePluginResourceResponse(t, "tickets.create", raw)
	var draft pluginwire.TicketChange
	require.NoError(t, json.Unmarshal(raw, &draft))
	require.Equal(t, "open", draft.Status)
	require.Equal(t, "primary", draft.Source)
	onDisk := h.readTask(draft.ID + ".md")
	require.Empty(t, onDisk.ScheduledAt)
	require.Equal(t, pluginTicketRevision(onDisk), draft.Revision)
	require.Empty(t, d.queued)

	note := pluginWriteInput(draft.ID, draft.Revision, "note", `"body":"Ready"`)
	raw, err = host.Resource(t.Context(), "tickets.note", note)
	require.NoError(t, err)
	requirePluginResourceResponse(t, "tickets.note", raw)
	var saved pluginwire.TicketChange
	require.NoError(t, json.Unmarshal(raw, &saved))
	require.NotEqual(t, draft.Revision, saved.Revision)
	replayed, err := host.Resource(t.Context(), "tickets.note", note)
	require.NoError(t, err)
	require.JSONEq(t, string(raw), string(replayed))
	info, err := d.GetTicket(draft.ID)
	require.NoError(t, err)
	require.Len(t, info.Notes, 1)
	require.Equal(t, "plugin:reviewer", info.Notes[0].Author)
	_, err = host.Resource(t.Context(), "tickets.run", pluginWriteInput(draft.ID, draft.Revision, "stale", ""))
	requirePluginWriteError(t, err, "conflict")
	require.Empty(t, d.queued)
	raw, err = host.Resource(t.Context(), "tickets.run", pluginWriteInput(draft.ID, saved.Revision, "start", ""))
	require.NoError(t, err)
	requirePluginResourceResponse(t, "tickets.run", raw)
	require.True(t, d.queued[draft.ID])
	require.Equal(t, ticket.StatusTodo, h.readTask(draft.ID+".md").Status)
}

func failTicketJournal(t *testing.T, d *Daemon, point string, kind event.Kind) {
	t.Helper()
	j, err := event.OpenJournal(filepath.Join(t.TempDir(), "events"), d.config().TicketsDir)
	require.NoError(t, err)
	j.Checkpoint = func(p string) error {
		if p == point {
			return fmt.Errorf("storage failure at %s", point)
		}
		return nil
	}
	d.pluginJournal = j
	if kind != "" {
		s := pluginSubscription{Subscription: "ci/watch", Identity: "current", name: "ci", kind: kind}
		d.pluginSubscriptions.Store(&pluginSubscriptions{byID: map[string]pluginSubscription{s.Subscription: s}, durable: []pluginSubscription{s}})
	}
}

func TestPluginWriteUncertainReceipt(t *testing.T) {
	for _, tc := range []struct {
		op, point string
		kind      event.Kind
	}{
		{"tickets.create", "before-commit", event.TicketCreated},
		{"tickets.note", "after-replace", ""},
		{"tickets.note", "after-replace", event.TicketCreated},
		{"tickets.note", "after-commit", event.NoteAdded},
	} {
		t.Run(tc.op+"/"+tc.point+"/"+string(tc.kind), func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			host := &pluginHost{d: d, name: "reviewer"}
			input := json.RawMessage(fmt.Sprintf(`{"request_id":"draft","title":"Draft","path":%q}`, h.repoDir))
			if tc.op == "tickets.note" {
				const id = "tst-target"
				seedPluginEventTicket(h, d, id, h.taskMD(id, "open", "one-stage"))
				input = pluginWriteInput(id, pluginTicketRevision(h.readTask(id+".md")), "note", `"text":"once"`)
			}
			failTicketJournal(t, d, tc.point, tc.kind)
			for range 2 {
				_, err := host.Resource(t.Context(), tc.op, input)
				requirePluginWriteError(t, err, "uncertain")
			}
			files := boardTickets(t, h.tasksDir)
			require.Len(t, files, 1)
			if tc.op == "tickets.note" {
				require.Len(t, ticket.ParseNotes(h.readTask(filepath.Base(files[0])).Body), 1)
			}
		})
	}
}

func TestPluginWriteRefusals(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	host := &pluginHost{d: d, name: "reviewer"}
	id := "tst-target"
	seedPluginEventTicket(h, d, id, h.taskMD(id, "open", "one-stage"))
	rev := pluginTicketRevision(h.readTask(id + ".md"))
	for _, tc := range []struct{ op, input, code string }{
		{"tickets.update", `{"id":"tst-target","source":"primary","revision":"old"}`, "invalid"},
		{"tickets.update", `{"id":"tst-target","revision":"old","request_id":"source"}`, "invalid"},
		{"tickets.update", `{"id":"tst-target","source":"other","revision":"old","request_id":"secondary"}`, "denied"},
		{"tickets.update", `{"id":"tst-target","source":"primary","revision":1,"request_id":"number"}`, "invalid"},
		{"tickets.update", `{"id":"tst-target","source":"primary","request_id":"revision"}`, "invalid"},
		{"tickets.create", fmt.Sprintf(`{"path":%q,"title":"Bypass","scheduled_at":"2040-01-01T10:00:00Z","request_id":"schedule"}`, h.repoDir), "invalid"},
		{"tickets.update", string(pluginWriteInput(id, rev, "move", `"status":"done"`)), "invalid"},
		{"tickets.update", string(pluginWriteInput(id, rev, "case", `"Body":"other"`)), "invalid"},
		{"tickets.update", string(pluginWriteInput(id, rev, "duplicate", `"body":"a","body":"b"`)), "invalid"},
		{"tickets.parent", string(pluginWriteInput(id, rev, "null", `"parent":null`)), "invalid"},
		{"tickets.note", string(pluginWriteInput(id, rev, "spoof", `"text":"hello","author":"someone"`)), "invalid"},
		{"tickets.note", `{"id":"tst-target","source":"primary","text":"ok","request_id":"missing-revision"}`, "invalid"},
		{"tickets.note", string(pluginWriteInput(id, rev, "neither", "")), "invalid"},
		{"tickets.note", string(pluginWriteInput(id, rev, "blank", `"body":" "`)), "invalid"},
		{"tickets.note", string(pluginWriteInput(id, rev, "both", `"body":"","text":"ok"`)), "invalid"},
		{"tickets.note", string(pluginWriteInput(id, rev, "null-text", `"text":null`)), "invalid"},
		{"tickets.note", string(pluginWriteInput(id, "old", "stale-note", `"body":"old"`)), "conflict"},
		{"tickets.run", string(pluginWriteInput(id, rev, "override", `"status":"done"`)), "invalid"},
		{"tickets.complete_review", string(pluginWriteInput(id, rev, "not_review", "")), "conflict"},
	} {
		_, err := host.Resource(t.Context(), tc.op, json.RawMessage(tc.input))
		requirePluginWriteError(t, err, tc.code)
	}
	ctx := pluginwire.WithScope(t.Context(), pluginwire.Scope{Ticket: strings.ToUpper(id)})
	for _, op := range []string{"tickets.run", "tickets.update", "tickets.pause", "tickets.retry", "tickets.schedule", "tickets.complete_review", "workflows.release"} {
		_, err := host.Resource(ctx, op, pluginWriteInput(id, rev, "self-"+op, ""))
		requirePluginWriteError(t, err, "denied")
	}
	require.Equal(t, rev, pluginTicketRevision(h.readTask(id+".md")))
	require.Len(t, d.ListTickets(web.ListTicketsOptions{}), 1)
	require.Empty(t, d.queued)
}

func TestPluginWriteChecksDiskAtSave(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const id = "tst-race"
	seedPluginEventTicket(h, d, id, h.taskMD(id, "open", "one-stage"))
	tk := h.readTask(id + ".md")
	guard := &pluginTicketWrite{revisions: map[string]string{id: pluginTicketRevision(tk)}}
	ctx := context.WithValue(t.Context(), pluginTicketWriteKey{}, guard)
	err := d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		require.NoError(t, err)
		st.Ticket.SetBody("Plugin edit")
		tk.SetBody("External edit")
		data, err := tk.Marshal()
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(st.FilePath, data, 0o600))
		return repo.Save(st)
	})
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.Contains(t, h.readTask(id+".md").Body, "External edit")
}

func TestPluginWriteRelationsAndSchedule(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	host := &pluginHost{d: d, name: "reviewer"}
	const id, related = "tst-a", "tst-b"
	for _, key := range []string{id, related} {
		seedPluginEventTicket(h, d, key, h.taskMD(key, "open", "one-stage"))
	}
	epic, err := d.CreateTicket(web.CreateTicketRequest{Title: "Epic", Kind: "epic", Status: "open", Path: h.repoDir})
	require.NoError(t, err)
	change := func(request, op, fields string) *ticket.Ticket {
		t.Helper()
		input := pluginWriteInput(id, pluginTicketRevision(h.readTask(id+".md")), request, fields)
		raw, err := host.Resource(t.Context(), "tickets."+op, input)
		require.NoError(t, err)
		requirePluginResourceResponse(t, "tickets."+op, raw)
		return h.readTask(id + ".md")
	}
	require.Contains(t, change("edit", "update", `"body":"Updated"`).Body, "Updated")
	const rel = `"related":["tst-b"]`
	require.Equal(t, []string{related}, change("depend", "depend", rel).Deps)
	require.Empty(t, change("undepend", "undepend", rel).Deps)
	require.Equal(t, []string{related}, change("link", "link", rel).Links)
	require.Equal(t, []string{id}, h.readTask(related+".md").Links)
	require.Empty(t, change("unlink", "unlink", rel).Links)
	require.Empty(t, h.readTask(related+".md").Links)
	require.Equal(t, epic.ID, change("parent", "parent", fmt.Sprintf(`"parent":%q`, epic.ID)).Parent)
	require.Empty(t, change("detach", "parent", `"parent":""`).Parent)
	at := ticket.FormatSchedule(time.Now().Add(time.Hour))
	scheduled := change("schedule", "schedule", fmt.Sprintf(`"scheduled_at":%q`, at))
	require.NotEmpty(t, scheduled.ScheduledAt)
	require.Equal(t, []string{"plugin:reviewer"}, scheduled.ScheduleTriggerChain())
	cleared := change("clear", "schedule", `"clear":true`)
	require.Empty(t, cleared.ScheduledAt)
	require.Empty(t, cleared.ScheduleTriggerChain())

	other := h.readTask(related + ".md")
	require.NoError(t, other.SetField("claimed_by", "other-machine"))
	saveWorkflowWaitTestTicket(t, h.taskPath(related+".md"), other)
	_, err = host.Resource(t.Context(), "tickets.link", pluginWriteInput(id, pluginTicketRevision(h.readTask(id+".md")), "owned", rel))
	requirePluginWriteError(t, err, "conflict")
	require.Empty(t, h.readTask(id+".md").Links)
}

func TestPluginWritePauseRetryAndReview(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	host := &pluginHost{d: d, name: "reviewer"}
	seedPluginEventTicket(h, d, "tst-run", h.taskMD("tst-run", "in_progress", "one-stage"))
	seedPluginEventTicket(h, d, reviewTestID, reviewTestTicket(h, "human_review", "final_summary: Inspected result\n"))
	for _, tc := range []struct {
		id, op string
		status ticket.Status
	}{
		{"tst-run", "tickets.pause", ticket.StatusPaused},
		{"tst-run", "tickets.retry", ticket.StatusTodo},
		{reviewTestID, "tickets.complete_review", ticket.StatusDone},
	} {
		revision := pluginTicketRevision(h.readTask(tc.id + ".md"))
		raw, err := host.Resource(t.Context(), tc.op, pluginWriteInput(tc.id, revision, tc.op, ""))
		require.NoError(t, err)
		requirePluginResourceResponse(t, tc.op, raw)
		require.Equal(t, tc.status, h.readTask(tc.id+".md").Status)
	}
	d.background.Wait()
}

func TestPluginWriteWorkflowRelease(t *testing.T) {
	f := workflowEventFixture(t, "human", true)
	host := &pluginHost{d: f.d, name: "reviewer"}
	const release = `"execution_id":"execution-release","wait_id":"wait-release","reason":"Reviewed"`
	id := f.tkt.ID
	revision := pluginTicketRevision(f.h.readTask(id + ".md"))
	require.NoError(t, f.d.AddNote(id, web.AddNoteRequest{Text: "Changed without advancing the graph"}))
	_, err := host.Resource(t.Context(), "workflows.release", pluginWriteInput(id, revision, "stale", release))
	requirePluginWriteError(t, err, "conflict")
	fresh := f.h.readTask(id + ".md")
	require.NotNil(t, fresh.GraphState.Wait)
	out := capturePluginEvents(t, f.d)
	ctx := subscriptionContext(t.Context(), "reviewer", event.Event{TriggerChain: []string{"plugin:origin"}})
	raw, err := host.Resource(ctx, "workflows.release", pluginWriteInput(id, pluginTicketRevision(fresh), "release", release))
	require.NoError(t, err)
	requirePluginResourceResponse(t, "workflows.release", raw)
	changed := receivePluginEvent(t, out, "workflow release")
	require.Equal(t, event.StatusChanged, changed.Kind)
	require.Equal(t, "reviewer", changed.Plugin)
	require.Equal(t, []string{"plugin:origin", "plugin:reviewer"}, changed.TriggerChain)
	after := f.h.readTask(id + ".md")
	require.Equal(t, ticket.StatusDone, after.Status)
	require.Len(t, after.GraphState.WaitHistory, 1)
	require.Equal(t, "plugin:reviewer", after.GraphState.WaitHistory[0].Receipt.Operator)
	require.Equal(t, "plugin:reviewer:release", after.GraphState.WaitHistory[0].Receipt.RequestID)
}

func TestPluginPeerWorkflowReleaseIDs(t *testing.T) {
	f := workflowEventFixture(t, "human", true)
	other := f.tkt.Clone()
	require.NoError(t, other.SetField("id", "tst-second"))
	path := f.h.taskPath(other.ID + ".md")
	saveWorkflowWaitTestTicket(t, path, other)
	f.d.installTicketLocked(other.ID, newTicketState(other, path))
	loadPeerCommandPlugin(t, f.d, `
return k.plugin{name='ci',api_version=2,permissions={'workflows.release'},commands={
 {id='release',label='Release',scope='ticket',run=function(i)
   k.workflows.release{id=i.ticket_id,source=i.source,revision=i.revision,request_id='literal',
     execution_id='execution-release',wait_id='wait-release',reason='Reviewed'}
   return {}
 end}
}}`, "workflows.release")
	base := startPluginCommandPeer(t, f.d)
	var ids []string
	for _, tc := range []struct{ client, ticket string }{{"first", f.tkt.ID}, {"second", other.ID}} {
		catalog, err := f.d.PluginCatalog(t.Context(), tc.ticket)
		require.NoError(t, err)
		req := pluginwire.CommandRequest{Command: "ci/release", Board: catalog.Board, Source: "primary", Ticket: tc.ticket, Revision: catalog.Revision, TargetRevision: catalog.TargetRevision, RequestID: "shared"}
		out := runPeerPluginCommand(t, base, tc.client, req)
		require.Equal(t, "complete", out.Status, "%v", out.Error)
		after := f.h.readTask(tc.ticket + ".md")
		require.Len(t, after.GraphState.WaitHistory, 1)
		receipt := after.GraphState.WaitHistory[0].Receipt
		require.Equal(t, "plugin:ci", receipt.Operator)
		require.NotEqual(t, "plugin:ci:literal", receipt.RequestID)
		ids = append(ids, receipt.RequestID)
	}
	require.NotEqual(t, ids[0], ids[1])
}

func TestPluginPeerAutomationStartIDs(t *testing.T) {
	h, d, def, _ := automationFixture(t)
	seedPluginEventTicket(h, d, "tst-start", h.taskMD("tst-start", "open", "one-stage"))
	loadPeerCommandPlugin(t, d, fmt.Sprintf(`
return k.plugin{name='ci',api_version=2,permissions={'automations.run'},commands={
 {id='start',label='Start',scope='ticket',result={{name='invocation',type='string'},{name='key',type='string'}},
 run=function(i)
   local r=k.automations.run{id=%q,source=i.source,revision='%d',request_id='literal'}
   return {invocation=r.invocation_id,key=i.request_id}
 end}
}}`, def.ID, def.Revision), "automations.run")
	base := startPluginCommandPeer(t, d)
	catalog, err := d.PluginCatalog(t.Context(), "tst-start")
	require.NoError(t, err)
	req := pluginwire.CommandRequest{Command: "ci/start", Board: catalog.Board, Source: "primary", Ticket: "tst-start", Revision: catalog.Revision, TargetRevision: catalog.TargetRevision, RequestID: "shared"}
	type result struct{ Invocation, Key string }
	decode := func(out pluginwire.CommandResponse) result {
		t.Helper()
		require.Equal(t, "complete", out.Status, "%v", out.Error)
		require.Equal(t, req.RequestID, out.RequestID)
		var r result
		require.NoError(t, json.Unmarshal(out.Result, &r))
		require.NotEmpty(t, r.Invocation)
		require.NotEmpty(t, r.Key)
		return r
	}
	local, err := d.RunPlugin(t.Context(), req)
	require.NoError(t, err)
	original := decode(local)
	require.Equal(t, req.RequestID, original.Key)
	first := decode(runPeerPluginCommand(t, base, "first", req))
	second := decode(runPeerPluginCommand(t, base, "second", req))
	require.NotEqual(t, first.Key, second.Key)
	require.NotEqual(t, first.Invocation, second.Invocation)
	require.NotEqual(t, original.Invocation, first.Invocation)
	require.NotEqual(t, original.Invocation, second.Invocation)

	// A new command from the same caller still replays the literal resource ID.
	req.RequestID = "another"
	retried := decode(runPeerPluginCommand(t, base, "first", req))
	require.Equal(t, first.Invocation, retried.Invocation)
	require.NotEqual(t, first.Key, retried.Key)
	runs, err := d.AutomationRuns(def.ID)
	require.NoError(t, err)
	require.Len(t, runs, 3)
}

func TestPluginWriteAutomationRunAndStop(t *testing.T) {
	_, d, def, _ := automationFixture(t)
	events := watchLaunchObservations(t, d)
	host := &pluginHost{d: d, name: "reviewer"}
	_, err := host.Resource(t.Context(), "automations.run", pluginWriteInput(def.ID, "900", "stale", ""))
	requirePluginWriteError(t, err, "conflict")
	raw, err := host.Resource(t.Context(), "automations.run", pluginWriteInput(def.ID, strconv.FormatUint(def.Revision, 10), "start", `"input":{"text":"private"}`))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private")
	requirePluginResourceResponse(t, "automations.run", raw)
	var run pluginwire.AutomationRun
	require.NoError(t, json.Unmarshal(raw, &run))
	require.NotZero(t, run.N)
	n := fmt.Sprintf(`"n":%d`, run.N)
	_, err = host.Resource(t.Context(), "automations.stop", pluginWriteInput(def.ID, "900", "stale-stop", n))
	requirePluginWriteError(t, err, "conflict")
	stopper := &pluginHost{d: d, name: "stopper"}
	stopped, err := stopper.Resource(t.Context(), "automations.stop", pluginWriteInput(def.ID, run.Revision, "stop", n))
	require.NoError(t, err)
	requirePluginResourceResponse(t, "automations.stop", stopped)
	require.Contains(t, string(stopped), `"phase":"stopping"`)
	require.True(t, automationTakeJob(t, d).run(t.Context()))
	runs, err := d.AutomationRuns(def.ID)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	require.Equal(t, "terminal", runs[0].Phase)
	require.Equal(t, "skipped", runs[0].Outcome)
	got := events()
	require.Len(t, got, 1)
	require.False(t, acceptsPluginEvent("stopper", got[0]))
	require.False(t, acceptsPluginEvent("reviewer", got[0]))
	require.True(t, acceptsPluginEvent("observer", got[0]))
}
