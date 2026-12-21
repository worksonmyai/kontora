package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/watcher"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func TestPluginEventAttributionOverlap(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const epic, child, other = "tst-epic", "tst-child", "tst-other"
	const createdAt = "2026-01-02T00:00:00Z"
	for id, content := range map[string]string{
		epic:  h.epicMD(epic, "in_progress"),
		child: h.epicChildMD(child, "in_progress", epic, createdAt),
		other: h.taskMD(other, "open", "one-stage"),
	} {
		seedPluginEventTicket(h, d, id, content)
	}
	out := capturePluginEvents(t, d)

	const branch = "kontora/tst-other"
	wtPath := filepath.Join(h.wtDir, "other")
	cmd := exec.Command("git", "worktree", "add", "-b", branch, wtPath, "main")
	cmd.Dir = h.repoDir
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	common, err := worktree.CommonDir(h.repoDir)
	require.NoError(t, err)
	checkout := worktree.Checkout{Repository: common, Path: launchWorktreePath(wtPath), Branch: branch}

	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	d.running[child] = func() {
		close(entered)
		<-release
	}
	done := make(chan error, 1)
	go func() { done <- d.pluginHost("writer").MoveTicket(t.Context(), child, "done") }()
	waitForPluginEventSignal(t, entered, "cancel callback after the move")

	path := h.writeTicket(other+".md", h.taskMD(other, "human_review", "one-stage"))
	d.handleEvent(watcher.Event{Op: watcher.OpChanged, Path: path})
	removed, err := d.removeTicketWorktree(h.cfg, h.readTask(other+".md"), h.repoDir, checkout)
	require.NoError(t, err)
	require.True(t, removed)
	unblock()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("plugin move did not return")
	}

	for _, want := range []struct {
		id   string
		kind event.Kind
		via  bool
	}{
		{child, event.StatusChanged, true},
		{epic, event.StatusChanged, true},
		{other, event.StatusChanged, false},
		{other, event.WorktreeRemoved, false},
	} {
		got := receivePluginEvent(t, out, fmt.Sprintf("%s for %s", want.kind, want.id))
		assert.Equal(t, want.id, got.TicketID)
		assert.Equal(t, want.kind, got.Kind)
		assert.Equal(t, want.via, got.ViaPlugin, "%s %s via_plugin", got.TicketID, got.Kind)
		if want.via {
			assert.Equal(t, "writer", got.Plugin)
		} else {
			assert.Empty(t, got.Plugin)
		}
	}
}

func TestPluginEventAttributionStatusWrites(t *testing.T) {
	const id = "tst-status"
	for _, tc := range []struct {
		name     string
		observed string
		disk     string
		call     func(context.Context, pluginwire.Host) error
		readonly bool
		kind     event.Kind
		from, to string
		plugin   string
	}{
		{
			name: "note preserves unseen status", observed: "open", disk: "human_review",
			call: func(ctx context.Context, host pluginwire.Host) error { return host.AddNote(ctx, id, "Update") },
			kind: event.StatusChanged, from: "open", to: "human_review",
		},
		{
			name: "move before first observation", disk: "open",
			call: func(ctx context.Context, host pluginwire.Host) error { return host.MoveTicket(ctx, id, "done") },
			kind: event.TicketCreated, to: "done",
		},
		{
			name: "run queues an open ticket", observed: "open",
			call: func(ctx context.Context, host pluginwire.Host) error { return host.RunTicket(ctx, id) },
			kind: event.StatusChanged, from: "open", to: "todo", plugin: "writer",
		},
		{
			name: "run already queued ticket", observed: "todo",
			call: func(ctx context.Context, host pluginwire.Host) error { return host.RunTicket(ctx, id) },
		},
		{
			name: "run fails to save", observed: "open", readonly: true,
			call: func(ctx context.Context, host pluginwire.Host) error { return host.RunTicket(ctx, id) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			if tc.observed != "" {
				seedPluginEventTicket(h, d, id, h.taskMD(id, tc.observed, "one-stage"))
			}
			if tc.disk != "" {
				h.writeTicket(id+".md", h.taskMD(id, tc.disk, "one-stage"))
			}
			if tc.readonly {
				path := h.taskPath(id + ".md")
				require.NoError(t, os.Chmod(path, 0o444))
				t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0o644)) })
			}
			out := capturePluginEvents(t, d)
			err := tc.call(t.Context(), d.pluginHost("writer"))
			if tc.readonly {
				require.ErrorIs(t, err, os.ErrPermission)
			} else {
				require.NoError(t, err)
			}
			d.events.Publish(event.Event{ID: "end"})
			if tc.kind != "" {
				got := receivePluginEvent(t, out, fmt.Sprintf("%s for %s", tc.kind, id))
				assert.Equal(t, id, got.TicketID)
				assert.Equal(t, tc.kind, got.Kind)
				assert.Equal(t, tc.from, got.From)
				assert.Equal(t, tc.to, got.To)
				assert.Equal(t, tc.plugin, got.Plugin)
				assert.Equal(t, tc.plugin != "", got.ViaPlugin)
			}
			require.Equal(t, "end", receivePluginEvent(t, out, "sentinel end").ID)
		})
	}
}

func TestPluginEventAttributionPassiveEpic(t *testing.T) {
	const (
		oldParent = "tst-old"
		newParent = "tst-new"
		child     = "tst-child"
		sibling   = "tst-sibling"
		createdAt = "2026-01-02T00:00:00Z"
	)
	for _, tc := range []struct {
		name       string
		diskParent string
		diskStatus string
		moveTo     string
		want       []event.Event
	}{
		{
			name: "unseen disk status already explains derivation", diskParent: oldParent, diskStatus: "done", moveTo: "cancelled",
			want: []event.Event{{TicketID: oldParent, From: "in_progress", To: "done"}},
		},
		{
			name: "unseen reparent leaves former parent unmarked", diskParent: newParent, diskStatus: "open", moveTo: "done",
			want: []event.Event{
				{TicketID: newParent, From: "open", To: "done", Plugin: "writer", ViaPlugin: true},
				{TicketID: oldParent, From: "in_progress", To: "done"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d := h.newDaemon(h.cfg)
			seedPluginEventTicket(h, d, oldParent, h.epicMD(oldParent, "in_progress"))
			seedPluginEventTicket(h, d, newParent, h.epicMD(newParent, "open"))
			seedPluginEventTicket(h, d, child, h.epicChildMD(child, "in_progress", oldParent, createdAt))
			seedPluginEventTicket(h, d, sibling, h.epicChildMD(sibling, "done", oldParent, createdAt))
			h.writeTicket(child+".md", h.epicChildMD(child, tc.diskStatus, tc.diskParent, createdAt))
			out := capturePluginEvents(t, d)

			require.NoError(t, d.pluginHost("writer").MoveTicket(t.Context(), child, tc.moveTo))
			d.events.Publish(event.Event{ID: "end"})
			got := receivePluginEvent(t, out, "status_changed for "+child)
			require.Equal(t, child, got.TicketID)
			require.Equal(t, "writer", got.Plugin)
			for _, want := range tc.want {
				got := receivePluginEvent(t, out, "status_changed for "+want.TicketID)
				assert.Equal(t, event.StatusChanged, got.Kind)
				assert.Equal(t, want.TicketID, got.TicketID)
				assert.Equal(t, want.From, got.From)
				assert.Equal(t, want.To, got.To)
				assert.Equal(t, want.Plugin, got.Plugin)
				assert.Equal(t, want.ViaPlugin, got.ViaPlugin)
			}
			require.Equal(t, "end", receivePluginEvent(t, out, "sentinel end").ID)
		})
	}
}

func TestPluginEventAttributionCreateChild(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const parent = "tst-parent"
	seedPluginEventTicket(h, d, parent, h.epicMD(parent, "open"))
	out := capturePluginEvents(t, d)

	req := web.CreateTicketRequest{Title: "Queued child", Path: h.repoDir, Parent: parent, Pipeline: "one-stage", Status: "todo"}
	data, err := json.Marshal(req)
	require.NoError(t, err)
	_, err = d.pluginHost("writer").CreateTicket(t.Context(), data)
	require.NoError(t, err)

	created := receivePluginEvent(t, out, "ticket_created for the child")
	require.Equal(t, event.TicketCreated, created.Kind)
	require.Equal(t, "writer", created.Plugin)
	derived := receivePluginEvent(t, out, "status_changed for "+parent)
	require.Equal(t, event.StatusChanged, derived.Kind)
	require.Equal(t, parent, derived.TicketID)
	require.Equal(t, "in_progress", derived.To)
	require.True(t, derived.ViaPlugin)
	require.Equal(t, "writer", derived.Plugin)
}

func seedPluginEventTicket(h *testHarness, d *Daemon, id, content string) {
	path := h.writeTicket(id+".md", content)
	tk := h.readTask(id + ".md")
	d.installTicketLocked(id, newTicketState(tk, path))
	d.events.Seed(id, string(tk.Status))
}

func capturePluginEvents(t *testing.T, d *Daemon) <-chan event.Event {
	t.Helper()
	out := make(chan event.Event, 16)
	d.events.SetConsumers([]event.Consumer{{Name: "capture", Handle: func(ctx context.Context, e event.Event) error {
		select {
		case out <- e:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}})
	d.events.Start(t.Context())
	t.Cleanup(d.events.Stop)
	return out
}

func receivePluginEvent(t *testing.T, out <-chan event.Event, want string) event.Event {
	t.Helper()
	select {
	case e := <-out:
		return e
	case <-time.After(5 * time.Second):
		t.Fatalf("waiting for %s", want)
		return event.Event{}
	}
}

func TestPluginEventsOverflowStatus(t *testing.T) {
	blocked := startBlockedPluginEvent(t, newReloadHarness(t))
	d := blocked.daemon
	before := d.ListPlugins()
	require.Len(t, before, 1)
	require.Equal(t, []string{"status_changed"}, before[0].Events)
	require.Zero(t, before[0].EventsDropped)

	// The first callback is still running, so none of these events can leave the queue.
	const capacity, overflow = 64, 3
	for range capacity {
		d.events.Publish(event.Event{Kind: event.StatusChanged, TicketID: "queued"})
	}
	for range overflow {
		d.events.Publish(event.Event{Kind: event.StatusChanged, TicketID: "dropped"})
	}
	d.events.Publish(event.Event{Kind: event.TicketCreated, TicketID: "not-subscribed"})

	after := d.ListPlugins()
	require.Len(t, after, 1)
	require.Equal(t, "subscriber", after[0].Name)
	require.Equal(t, "loaded", after[0].State)
	require.EqualValues(t, overflow, after[0].EventsDropped)
	require.NotNil(t, before[0].LastEventQueueDelayMS)
	require.Equal(t, before[0].LastEventQueueDelayMS, after[0].LastEventQueueDelayMS)
	require.Zero(t, after[0].CallbackFailures)

	blocked.release()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		page, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: "queued", Limit: 100})
		require.NoError(c, err)
		require.Len(c, page.Attempts, capacity)
	}, 5*time.Second, 10*time.Millisecond)
	page, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: "dropped"})
	require.NoError(t, err)
	require.Empty(t, page.Attempts)
}

func TestPluginEventsSubscriptionReload(t *testing.T) {
	h := newReloadHarness(t)
	const source = `local k=require('kontora')
return k.plugin{name='provider',api_version=2,subscriptions={%s}}`
	const watch = `{id='watch',event='worktree_removed',durable=false,handle=function(i)
  if i.attempt==1 then error(k.retry_after('1h','private retry')) end
  error(k.permanent('private failure'))
end}`
	path := writePluginEventScript(t, fmt.Sprintf(source, watch))
	other := writePluginEventScript(t, `return require('kontora').plugin{name='other',api_version=2,
 on={status_changed=function() end},subscriptions={
  {id='watch',event='note_added',handle=function() end},
  {id='index',event='ticket_created',handle=function() end}
 }}`)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf(`plugins_dir: %q
plugins:
  ci: {package: %q}
  ci-extra: {package: %q}
`, t.TempDir(), path, other)}))
	startScheduleRegistry(t, d)
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	overflowPluginQueues(t, d, map[string]int{
		"subscription:ci/watch": 2, "plugin:ci-extra": 1,
		"subscription:ci-extra/watch": 2, "subscription:ci-extra/index": 1,
	})
	bestEffort := []registry.SubscriptionStatus{{ID: "ci/watch", Event: "worktree_removed"}}
	durable := []registry.SubscriptionStatus{{ID: "ci/watch", Event: "worktree_removed", Durable: true}}
	check := func(wantSubscriptions []registry.SubscriptionStatus) {
		t.Helper()
		listed := d.ListPlugins()
		inspected, err := d.PluginDiagnostics(t.Context())
		require.NoError(t, err)
		require.Len(t, listed, 2)
		require.Len(t, inspected.Plugins, 2)
		for i, want := range []int64{2, 4} {
			require.Equal(t, listed[i].Name, inspected.Plugins[i].Name)
			assert.Equal(t, want, listed[i].EventsDropped, listed[i].Name)
			assert.Equal(t, want, inspected.Plugins[i].EventsDropped, listed[i].Name)
		}
		require.Equal(t, wantSubscriptions, listed[0].Subscriptions)
		require.EqualValues(t, 2, d.events.QueueStatsSnapshot()["subscription:ci/watch"].Dropped)
		require.Empty(t, listed[0].Events)
		require.Nil(t, listed[0].LastEventQueueDelayMS)
		require.NotNil(t, listed[1].LastEventQueueDelayMS)
	}
	check(bestEffort)
	reload := func(sub string) error {
		t.Helper()
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, source, sub), 0o600))
		return d.ReloadPlugin(t.Context(), "ci")
	}
	require.Error(t, reload("invalid syntax"))
	require.NotNil(t, d.ListPlugins()[0].ReloadError)
	check(bestEffort)
	require.NoError(t, reload(""))
	check(nil)
	require.NoError(t, reload(watch))
	check(bestEffort)
	require.NoError(t, reload(strings.Replace(watch, "durable=false", "durable=true", 1)))
	check(durable)
	require.NoError(t, d.publishPluginObservation(event.Event{Kind: event.WorktreeRemoved, TicketID: "tst-retry", Title: "private title"}))
	for i, now := range []time.Time{time.Now(), time.Now().Add(2 * time.Hour)} {
		item, ok, err := d.pluginJournal.Claim(now)
		require.NoError(t, err)
		require.True(t, ok)
		d.deliverPluginEvent(t.Context(), item)
		check(durable)

		page, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: "tst-retry"})
		require.NoError(t, err)
		require.Len(t, page.Attempts, i+1)
		a := page.Attempts[0]
		require.Equal(t, item.Event.ID, a.EventID)
		require.Equal(t, i+1, a.Attempt)
		require.Equal(t, pluginwire.Error, a.Outcome)
		trace, err := d.pluginHistory.Trace(a.TraceID)
		require.NoError(t, err)
		data, err := json.Marshal(trace)
		require.NoError(t, err)
		require.NotContains(t, string(data), "private")
		if i == 0 {
			rows, err := d.PluginDeliveries(t.Context())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, pluginwire.Retry, a.Decision)
			require.Equal(t, rows[0].Next, a.RetryAt)
			require.GreaterOrEqual(t, a.RetryAt.Sub(a.StartedAt), time.Hour)
		} else {
			require.NotEqual(t, page.Attempts[1].TraceID, a.TraceID)
			require.Equal(t, pluginwire.Exhausted, a.Decision)
			require.Zero(t, a.RetryAt)
		}
	}
	out, err := d.PluginDiagnostics(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, out.Plugins[0].Retries)
	require.EqualValues(t, 1, out.Plugins[0].Failed)
}

func TestPluginEventsDeliveryRecovery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		outcome  pluginwire.Reason
		decision pluginwire.Reason
		replay   bool
	}{
		{"before-ack", pluginwire.OK, pluginwire.SaveFailed, true},
		{"after-ack", pluginwire.OK, pluginwire.SaveFailed, false},
		{"cancel", pluginwire.Canceled, pluginwire.Canceled, true},
		{"reload", pluginwire.Unavailable, pluginwire.Quarantined, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReloadHarness(t)
			path := writePluginEventScript(t, `return require('kontora').plugin{name='provider',api_version=2,
 subscriptions={{id='save',event='worktree_removed',durable=true,handle=function() end}}}`)
			d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {package: %q}}\n", t.TempDir(), path)}))
			startScheduleRegistry(t, d)
			require.NoError(t, d.openPluginJournal(h.tasksDir))
			query := pluginwire.HistoryQuery{TicketID: "tst-recovery"}
			d.pluginJournal.Checkpoint = func(point string) error {
				if point == tc.name {
					page, err := d.pluginHistory.History(query)
					require.NoError(t, err)
					require.Empty(t, page.Attempts, "the journal has not confirmed the save")
					return os.ErrPermission
				}
				return nil
			}
			require.NoError(t, d.publishPluginObservation(event.Event{ID: "one", Kind: event.WorktreeRemoved, TicketID: query.TicketID}))
			item, ok, err := d.pluginJournal.Claim(time.Now())
			require.NoError(t, err)
			require.True(t, ok)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch tc.name {
			case "cancel":
				cancel()
			case "reload":
				h.writeConfig(t, h.yaml(configOpts{}))
				require.NoError(t, d.ReloadPlugin(ctx, "ci"))
			}
			d.deliverPluginEvent(ctx, item)
			page, err := d.pluginHistory.History(query)
			require.NoError(t, err)
			require.Len(t, page.Attempts, 1)
			first := page.Attempts[0]
			require.Equal(t, tc.outcome, first.Outcome)
			require.Equal(t, tc.decision, first.Decision)
			require.True(t, first.Failed)
			require.Zero(t, first.RetryAt)
			require.Equal(t, "ci", first.Plugin)
			require.Equal(t, "ci/save", first.Callback)
			require.Equal(t, 1, first.Attempt)

			require.NoError(t, d.openPluginJournal(h.tasksDir))
			next, ok, err := d.pluginJournal.Claim(time.Now())
			require.NoError(t, err)
			require.Equal(t, tc.replay, ok)
			if ok {
				d.deliverPluginEvent(t.Context(), next)
				page, err = d.pluginHistory.History(query)
				require.NoError(t, err)
				require.Len(t, page.Attempts, 2)
				replay := page.Attempts[0]
				require.Equal(t, first.EventID, replay.EventID)
				require.NotEqual(t, first.TraceID, replay.TraceID)
				require.Equal(t, 2, replay.Attempt)
				require.Equal(t, pluginwire.Acknowledged, replay.Decision)
			}
		})
	}
}

func TestPluginEventsMixedDeclarations(t *testing.T) {
	h := newReloadHarness(t)
	path := writePluginEventScript(t, `return require('kontora').plugin{name='provider',api_version=2,
 on={worktree_removed=function(e) assert(e.id=='one') end},
 subscriptions={
  {id='observe',event='worktree_removed',handle=function(i) assert(i.event.id=='one') end},
  {id='save',event='worktree_removed',durable=true,handle=function(i) assert(i.event.id=='one') end}
 }}`)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {package: %q}}\n", t.TempDir(), path)}))
	startScheduleRegistry(t, d)
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	results := make(chan string, 4)
	d.events = event.New(event.Options{OnResult: func(name, result string, _ int64) { results <- name + ":" + result }})
	d.applyEventConsumers(d.config())
	d.events.Start(t.Context())
	t.Cleanup(d.events.Stop)
	require.NoError(t, d.publishPluginObservation(event.Event{
		ID: "one", Kind: event.WorktreeRemoved, TicketID: "tst-source", Pipeline: "deploy",
		ExecutionID: "exec", Stage: "build", InvocationID: "run", WaitID: "wait",
	}))
	item, ok, err := d.pluginJournal.Claim(time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	d.deliverPluginEvent(t.Context(), item)
	rows, err := d.PluginDeliveries(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "ci/save", rows[0].Subscription)
	require.Equal(t, "acked", rows[0].State)
	var got []string
	for range 2 {
		select {
		case result := <-results:
			got = append(got, result)
		case <-time.After(5 * time.Second):
			t.Fatalf("waiting for event callbacks, got %v", got)
		}
	}
	require.ElementsMatch(t, []string{"plugin:ci:ok", "subscription:ci/observe:ok"}, got)
	status := d.ListPlugins()[0]
	page, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: "tst-source"})
	require.NoError(t, err)
	require.Len(t, page.Attempts, 3)
	var callbacks []string
	for _, a := range page.Attempts {
		callbacks = append(callbacks, a.Callback)
		kind, policy, decision := "subscription", "best_effort", pluginwire.Accepted
		switch a.Callback {
		case "ci/worktree_removed":
			kind = "event"
		case "ci/save":
			policy, decision = "durable", pluginwire.Acknowledged
		}
		require.Equal(t, pluginwire.Trigger{
			Plugin: "ci", Kind: kind, Callback: a.Callback, EventID: "one", Attempt: 1,
			TicketID: "tst-source", Workflow: "deploy", ExecutionID: "exec", NodeID: "build", InvocationID: "run", WaitID: "wait",
		}, a.Trigger)
		require.Equal(t, pluginwire.Resolution{Decision: decision, Policy: policy}, a.Resolution)
		require.Equal(t, status.ActiveRuntime.InstallID, a.InstallID)
		require.Equal(t, pluginwire.OK, a.Outcome)
	}
	require.ElementsMatch(t, []string{"ci/worktree_removed", "ci/observe", "ci/save"}, callbacks)
	require.EqualValues(t, 3, status.Calls)
	require.Equal(t, []string{"worktree_removed"}, status.Events)
	require.ElementsMatch(t, []registry.SubscriptionStatus{
		{ID: "ci/observe", Event: "worktree_removed"},
		{ID: "ci/save", Event: "worktree_removed", Durable: true},
	}, status.Subscriptions)
}

func TestPluginEventsReloadRemovesSubscription(t *testing.T) {
	blocked := startBlockedPluginEvent(t, newReloadHarness(t))
	d := blocked.daemon
	before := d.ListPlugins()
	require.Len(t, before, 1)
	require.Equal(t, []string{"status_changed"}, before[0].Events)

	d.events.Publish(event.Event{Kind: event.StatusChanged, TicketID: "pending-at-reload"})
	require.NoError(t, atomicWriteFile(blocked.path, []byte(`return require('kontora').plugin {name = 'subscriber'}`), 0o600))
	require.NoError(t, d.ReloadPlugin(t.Context(), "subscriber"))
	waitForPluginEventSignal(t, blocked.canceled, "reload to cancel the event callback")
	after := d.ListPlugins()
	require.Len(t, after, 1)
	require.Equal(t, "loaded", after[0].State)
	require.Empty(t, after[0].Events)
	require.Equal(t, before[0].LastEventQueueDelayMS, after[0].LastEventQueueDelayMS)
}

func TestPluginEventsQueueDelayAfterDequeue(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale=%t", stale), func(t *testing.T) {
			h := newReloadHarness(t)
			blocked := startBlockedPluginEvent(t, h)
			d := blocked.daemon
			before := d.ListPlugins()[0]
			d.events.Publish(event.Event{Kind: event.StatusChanged, TicketID: "queued-error"})
			if stale {
				// Keep the subscription so the worker dequeues the event for the retired runtime.
				require.NoError(t, atomicWriteFile(blocked.path, []byte(`return require('kontora').plugin {
  name = 'subscriber', on = {status_changed = function() error('replacement should not run') end},
}`), 0o600))
				require.NoError(t, d.ReloadPlugin(t.Context(), "subscriber"))
				require.NotEqual(t, before.ActiveRuntime.InstallID, d.ListPlugins()[0].ActiveRuntime.InstallID)
			}
			const queued = 20 * time.Millisecond
			time.Sleep(queued)
			require.Equal(t, before.LastEventQueueDelayMS, d.ListPlugins()[0].LastEventQueueDelayMS)
			blocked.release()

			wantCalls, wantFailures := int64(2), int64(1)
			message := "queued handler error"
			if stale {
				wantCalls, wantFailures = 1, 0
				message = "changed since the call was scheduled"
			}
			require.Eventually(t, func() bool { return strings.Contains(h.logBuf.String(), message) }, 5*time.Second, 10*time.Millisecond)
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				status := d.ListPlugins()[0]
				if assert.NotNil(c, status.LastEventQueueDelayMS) {
					assert.GreaterOrEqual(c, *status.LastEventQueueDelayMS, float64(queued.Milliseconds()))
					assert.NotEqual(c, before.LastEventQueueDelayMS, status.LastEventQueueDelayMS)
				}
				assert.Equal(c, wantCalls, status.Calls)
				assert.Equal(c, wantFailures, status.CallbackFailures)
				assert.Nil(c, status.LastRegistryQueueDelayMS)
				assert.Zero(c, status.EventsDropped)
			}, 5*time.Second, 10*time.Millisecond)
			page, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: "queued-error"})
			require.NoError(t, err)
			require.Len(t, page.Attempts, 1)
			attempt := page.Attempts[0]
			require.Equal(t, before.ActiveRuntime.InstallID, attempt.InstallID)
			require.Equal(t, pluginwire.Stopped, attempt.Decision)
			if stale {
				require.Equal(t, pluginwire.Unavailable, attempt.Outcome)
			} else {
				require.Equal(t, pluginwire.Error, attempt.Outcome)
			}
		})
	}
}

type blockedPluginEvent struct {
	daemon   *Daemon
	path     string
	canceled <-chan struct{}
	release  func()
}

func startBlockedPluginEvent(t *testing.T, h *reloadHarness) blockedPluginEvent {
	t.Helper()
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	path := writePluginEventScript(t, fmt.Sprintf(`
local k = require('kontora')
return k.plugin {name = 'subscriber', on = {status_changed = function(e)
  if e.ticket_id == 'hold' then k.http.request {url = %q} end
  if e.ticket_id == 'queued-error' then error('queued handler error') end
end}}
`, srv.URL))
	cfg := h.yaml(configOpts{extra: fmt.Sprintf("auto_pick_up: false\nplugins: {subscriber: {path: %q}}\n", path)})
	// Let the explicit reload run before the file watcher applies the edit.
	d := h.newDaemonWithConfig(t, cfg, WithDebounce(10*time.Second))
	startPluginHostTestDaemon(t, h, d)
	d.events.Publish(event.Event{Kind: event.StatusChanged, TicketID: "hold"})
	waitForPluginEventSignal(t, started, "event callback to start")
	return blockedPluginEvent{d, path, canceled, func() { close(release) }}
}

func waitForPluginEventSignal(t *testing.T, signal <-chan struct{}, want string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("waiting for %s", want)
	}
}

func TestPluginEventsHostWritesSkipOnlyWriter(t *testing.T) {
	h := newReloadHarness(t)
	const source = "tst-source"
	h.writeTicket(source+".md", h.taskMD(source, "open", "one-stage"))
	const subscriber = `
local k = require('kontora')
local rows = {}
local function record(e)
  assert(e.id ~= '' and e.at ~= '' and type(e.via_plugin) == 'boolean')
  %s
  table.insert(rows, {level = 'ok', name = e.ticket_id,
    detail = table.concat({e.kind, e.from, e.to, tostring(e.via_plugin)}, '|')})
end
return k.plugin {name = 'subscriber', %s on = {
  ticket_created = record,
  status_changed = function(e)
    record(e)
    %s
  end,
}, doctor = function() return rows end}
`
	writer := writePluginEventScript(t, fmt.Sprintf(subscriber, `
  assert(e.plugin.api_version == 1 and e.plugin.name == 'writer')
  assert(e.plugin.settings.enabled == false and e.plugin.settings.label == 'default')`, `
  api_version = 1, settings = {
    {name = 'enabled', type = 'bool', default = true},
    {name = 'label', type = 'string', default = 'default'},
  },`, `
    if e.ticket_id == 'tst-source' and e.from == 'open' and e.to == 'human_review' then
      local followup = k.tickets.create {title = 'Event follow-up', path = e.repo_path, status = 'open'}
      k.tickets.move(followup.id, 'done')
    end`))
	observer := writePluginEventScript(t, fmt.Sprintf(subscriber, `assert(e.plugin == nil)`, "", ""))
	hookLog := filepath.Join(t.TempDir(), "events.log")
	hook := fmt.Sprintf(`printf '%%s|%%s|%%s|%%s\n' "$KONTORA_EVENT" "$KONTORA_TICKET_ID" "$KONTORA_FROM_STATUS" "$KONTORA_TO_STATUS" >> %s`, shellQuote(hookLog))
	cfg := h.yaml(configOpts{extra: fmt.Sprintf(`auto_pick_up: false
plugins:
  writer: {path: %q, with: {enabled: false}}
  observer: {path: %q}
hooks:
  ticket_created: [{name: created, run: %q}]
  status_changed: [{name: changed, run: %q}]
automations:
  follow-up:
    name: Follow-up
    prompt: Check the ticket.
    path: %q
    agent: agent1
    enabled: true
    on:
      - {event: ticket_created}
      - {event: status_changed, from: [open], to: [human_review, done]}
`, writer, observer, hook, hook, h.repoDir)})
	d := h.newDaemonWithConfig(t, cfg)
	startPluginHostTestDaemon(t, h, d)
	defs, err := d.ListAutomations()
	require.NoError(t, err)
	require.Len(t, defs, 1)

	require.NoError(t, d.MoveTicket(source, "human_review"))
	var runs []automation.Run
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var err error
		runs, err = d.AutomationRuns(defs[0].ID)
		require.NoError(c, err)
		require.Len(c, runs, 3)
	}, 5*time.Second, 10*time.Millisecond)

	var created event.Event
	require.NoError(t, json.Unmarshal(runs[1].Input, &created))
	require.NotEmpty(t, created.TicketID)
	require.NotEqual(t, source, created.TicketID)
	for _, tc := range []struct {
		run      automation.Run
		kind     event.Kind
		id       string
		from, to string
		via      bool
	}{
		{runs[2], event.StatusChanged, source, "open", "human_review", false},
		{runs[1], event.TicketCreated, created.TicketID, "", "open", true},
		{runs[0], event.StatusChanged, created.TicketID, "open", "done", true},
	} {
		var input map[string]any
		require.NoError(t, json.Unmarshal(tc.run.Input, &input))
		require.Equal(t, "event", tc.run.Trigger)
		require.Equal(t, string(tc.kind), input["kind"])
		require.Equal(t, tc.id, input["ticket_id"])
		require.Equal(t, tc.from, input["from"])
		require.Equal(t, tc.to, input["to"])
		require.Equal(t, tc.via, input["via_plugin"])
		require.NotContains(t, input, "Plugin")
		require.NotContains(t, input, "plugin")
	}
	require.Equal(t, []string{
		"status_changed|" + source + "|open|human_review",
		"ticket_created|" + created.TicketID + "||open",
		"status_changed|" + created.TicketID + "|open|done",
	}, waitForLines(t, hookLog, 3))

	// Both subscribers must acknowledge the later operator move before we check
	// which earlier events each worker delivered.
	require.NoError(t, d.MoveTicket(created.TicketID, "human_review"))
	start := pluginwire.DoctorRow{Level: "ok", Name: source, Detail: "status_changed|open|human_review|false"}
	end := pluginwire.DoctorRow{Level: "ok", Name: created.TicketID, Detail: "status_changed|done|human_review|false"}
	for name, want := range map[string][]pluginwire.DoctorRow{
		"writer": {start, end},
		"observer": {
			start,
			{Level: "ok", Name: created.TicketID, Detail: "ticket_created||open|true"},
			{Level: "ok", Name: created.TicketID, Detail: "status_changed|open|done|true"},
			end,
		},
	} {
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			rows, err := d.plugins().Doctor(t.Context(), name)
			require.NoError(c, err)
			require.Equal(c, want, rows, "plugin %s", name)
		}, 5*time.Second, 10*time.Millisecond)
	}

	// Let the admitted automation finish before daemon shutdown cancels its Git commands.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		runs, err := d.AutomationRuns(defs[0].ID)
		require.NoError(c, err)
		require.Len(c, runs, 3)
		for _, run := range runs {
			require.Equal(c, "terminal", run.Phase)
		}
	}, 5*time.Second, 10*time.Millisecond)
}

func writePluginEventScript(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin.lua")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o600))
	return path
}
