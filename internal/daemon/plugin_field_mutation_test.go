package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

const fieldEditDoc = "---\nid: draft\nstatus: open\n---\n# Draft\n\n## Notes\n\nOriginal\n"

func fieldEditDaemon(t *testing.T) (*testHarness, *Daemon, web.TicketFieldPatch) {
	t.Helper()
	h := newHarness(t)
	h.cfg.TicketFields = pluginwire.TicketFieldCatalog{
		"triage/priority": {
			Identity: "provider", Version: 1,
			TicketField: pluginwire.TicketField{Field: pluginwire.Field{Name: "priority", Type: "string", Enum: []string{"low", "urgent"}}},
		},
		"review/ready": {
			Identity: "review", Version: 1,
			TicketField: pluginwire.TicketField{Field: pluginwire.Field{Name: "ready", Type: "bool"}},
		},
	}
	d := h.newDaemon(h.cfg)
	seedPluginEventTicket(h, d, "draft", fieldEditDoc)
	require.NoError(t, d.openPluginJournal(h.tasksDir))
	s := pluginSubscription{Subscription: "observer/watch", Identity: "observer", name: "observer", kind: event.TicketUpdated}
	d.pluginSubscriptions.Store(&pluginSubscriptions{byID: map[string]pluginSubscription{s.Subscription: s}, durable: []pluginSubscription{s}})
	state, err := d.GetTicketFields("draft")
	require.NoError(t, err)
	require.NotEmpty(t, state.FieldRevision)
	require.Equal(t, h.cfg.TicketFields.Revision(), state.SchemaRevision)
	return h, d, web.TicketFieldPatch{FieldRevision: state.FieldRevision, SchemaRevision: state.SchemaRevision, Set: map[string]any{"triage/priority": "urgent"}}
}

func fieldUpdates(t *testing.T, d *Daemon, count int) []event.Delivery {
	t.Helper()
	rows, err := d.pluginJournal.Snapshot()
	require.NoError(t, err)
	require.Len(t, rows, count)
	return rows
}

func TestPluginFieldPatchAtomic(t *testing.T) {
	h, d, patch := fieldEditDaemon(t)
	original := h.readTask("draft.md")
	// The watcher hasn't seen the new note. The patch must edit the disk copy.
	path := h.writeTicket("draft.md", fieldEditDoc+"\nIntervening note\n")
	patch.Set["review/ready"] = false
	saved, err := d.PatchTicketFields(t.Context(), "draft", patch)
	require.NoError(t, err)
	require.Equal(t, patch.Set, saved.Fields)
	require.NotEqual(t, patch.FieldRevision, saved.FieldRevision)
	stored := h.readTask("draft.md")
	require.Equal(t, stored.PluginFieldRevision(), saved.FieldRevision)
	require.Equal(t, original.EditRevision(), stored.EditRevision())
	require.Equal(t, original.Body+"\nIntervening note\n", stored.Body)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	for _, tc := range []struct {
		name  string
		rev   string
		set   map[string]any
		unset []string
		want  error
	}{
		{"stale", patch.FieldRevision, map[string]any{"triage/priority": "low"}, nil, web.ErrInvalidState},
		{"mixed invalid enum", saved.FieldRevision, map[string]any{"review/ready": true, "triage/priority": "unknown"}, nil, web.ErrInvalidConfig},
		{"clear and invalid type", saved.FieldRevision, map[string]any{"review/ready": "false"}, []string{"triage/priority"}, web.ErrInvalidConfig},
		{"set and clear", saved.FieldRevision, map[string]any{"review/ready": true}, []string{"review/ready"}, web.ErrInvalidConfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := d.PatchTicketFields(t.Context(), "draft", web.TicketFieldPatch{FieldRevision: tc.rev, SchemaRevision: patch.SchemaRevision, Set: tc.set, Unset: tc.unset})
			require.ErrorIs(t, err, tc.want)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, data)
			current, err := d.GetTicketFields("draft")
			require.NoError(t, err)
			require.Equal(t, saved, current)
			fieldUpdates(t, d, 1)
		})
	}
	cleared, err := d.PatchTicketFields(t.Context(), "draft", web.TicketFieldPatch{FieldRevision: saved.FieldRevision, SchemaRevision: saved.SchemaRevision, Unset: []string{"review/ready", "triage/priority"}})
	require.NoError(t, err)
	require.Empty(t, cleared.Fields)
	require.NotEqual(t, saved.FieldRevision, cleared.FieldRevision)
	fieldUpdates(t, d, 2)
}

func TestPluginFieldPatchCombinedSize(t *testing.T) {
	tk, err := ticket.ParseBytes([]byte(fieldEditDoc))
	require.NoError(t, err)
	schema := pluginwire.TicketFieldSchema{Identity: "provider", Version: 1, Name: "text", Type: "string"}
	catalog := pluginwire.TicketFieldCatalog{"a/text": schema, "z/text": schema}
	value := strings.Repeat("x", 1024)
	require.NoError(t, tk.PatchPluginFields("disabled", "other", 1, map[string]any{"data": strings.Repeat("x", 62<<10)}, nil))
	require.NoError(t, tk.PatchPluginFields("z", "provider", 1, map[string]any{"text": value}, nil))
	patch := web.TicketFieldPatch{SchemaRevision: catalog.Revision(), Set: map[string]any{"a/text": value}}
	before := tk.PluginFieldRevision()
	require.ErrorContains(t, applyFieldPatch(tk, catalog, patch), "64 KiB")
	require.Equal(t, before, tk.PluginFieldRevision())
	patch.Unset = []string{"z/text"}
	require.NoError(t, applyFieldPatch(tk, catalog, patch))
	require.Equal(t, patch.Set, fieldState(tk, catalog).Fields)
}

func TestPluginFieldPatchConcurrentEditors(t *testing.T) {
	h, d, patch := fieldEditDaemon(t)
	type outcome struct {
		state web.TicketFieldState
		err   error
	}
	results := make(chan outcome, 2)
	for _, priority := range []string{"urgent", "low"} {
		p := patch
		p.Set = map[string]any{"triage/priority": priority}
		go func() {
			state, err := d.PatchTicketFields(t.Context(), "draft", p)
			results <- outcome{state, err}
		}()
	}
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	require.NoError(t, winner.err)
	require.ErrorIs(t, loser.err, web.ErrInvalidState)
	require.Equal(t, winner.state.FieldRevision, h.readTask("draft.md").PluginFieldRevision())
	fieldUpdates(t, d, 1)
}

func TestPluginFieldPatchEditability(t *testing.T) {
	h, d, patch := fieldEditDaemon(t)
	for _, state := range []string{"status: in_progress", "status: done", "status: open\nmanaged: {}"} {
		// Cached state still says open and unmanaged.
		doc := "---\nid: draft\n" + state + "\n---\n# Draft\n"
		path := h.writeTicket("draft.md", doc)
		_, err := d.PatchTicketFields(t.Context(), "draft", patch)
		require.ErrorIs(t, err, web.ErrInvalidState, state)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, doc, string(data))
	}
	h.writeTicket("draft.md", fieldEditDoc)
	dir := t.TempDir()
	path := filepath.Join(dir, "other.md")
	const secondary = "---\nid: other\nstatus: open\n---\n# Other\n"
	require.NoError(t, os.WriteFile(path, []byte(secondary), 0o600))
	cfg := *d.config()
	cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir}}
	d.cfg.Store(&cfg)
	stop, err := d.startSecondary(t.Context())
	require.NoError(t, err)
	defer stop()
	_, err = d.GetSecondaryTicket(d.ListTicketSources()[0].ID, "other")
	require.NoError(t, err)
	_, err = d.PatchTicketFields(t.Context(), "other", patch)
	require.ErrorIs(t, err, web.ErrTicketNotFound)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, secondary, string(data))
	fieldUpdates(t, d, 0)
}

func TestPluginFieldPatchCatalogRace(t *testing.T) {
	h, d, patch := fieldEditDaemon(t)
	// Stop the in-flight request at admission while reload publishes a new
	// catalog. The proposed value remains valid, but the enum order changed.
	ctx := &deferredPickupClaimBarrier{Context: t.Context(), reached: make(chan struct{}), resume: make(chan struct{})}
	result := make(chan error, 1)
	go func() {
		_, err := d.PatchTicketFields(ctx, "draft", patch)
		result <- err
	}()
	waitForPluginEventSignal(t, ctx.reached, "mutation admission")
	next := *d.config()
	next.TicketFields = next.TicketFields.Clone()
	f := next.TicketFields["triage/priority"]
	f.Enum = []string{"urgent", "low"}
	next.TicketFields["triage/priority"] = f
	d.mu.Lock()
	d.cfg.Store(&next)
	d.mu.Unlock()
	close(ctx.resume)
	require.ErrorIs(t, <-result, web.ErrInvalidState)
	require.Equal(t, patch.FieldRevision, h.readTask("draft.md").PluginFieldRevision())
	fieldUpdates(t, d, 0)
	patch.SchemaRevision = next.TicketFields.Revision()
	_, err := d.PatchTicketFields(t.Context(), "draft", patch)
	require.NoError(t, err)
	fieldUpdates(t, d, 1)
}

func TestPluginFieldUpdateEvents(t *testing.T) {
	h, d, patch := fieldEditDaemon(t)
	out := capturePluginEvents(t, d)
	check := func(count int, writer string) {
		t.Helper()
		e := receivePluginEvent(t, out, "field-only change")
		require.Equal(t, event.TicketUpdated, e.Kind)
		require.Equal(t, "draft", e.TicketID)
		require.Equal(t, writer, e.Plugin)
		require.Equal(t, writer != "", e.ViaPlugin)
		if writer != "" {
			require.Equal(t, []string{"plugin:" + writer}, e.TriggerChain)
			require.False(t, acceptsPluginEvent(writer, e))
		} else {
			require.Empty(t, e.TriggerChain)
		}
		require.Equal(t, pluginTicketRevision(h.readTask("draft.md")), e.Revision)
		require.Empty(t, e.Data)
		data, err := json.Marshal(e)
		require.NoError(t, err)
		for _, text := range []string{"priority", `"urgent"`, `"low"`} {
			require.NotContains(t, string(data), text)
		}
		rows := fieldUpdates(t, d, count)
		require.Equal(t, e, rows[count-1].Event)
	}
	_, err := d.PatchTicketFields(t.Context(), "draft", patch)
	require.NoError(t, err)
	check(1, "")
	// Exercise the common replacement path with plugin ancestry, independently
	// of the registry's permission checks and request receipts.
	ctx, err := (&pluginHost{d: d, name: "triage"}).writeContext(t.Context())
	require.NoError(t, err)
	require.NoError(t, d.mutateTicketContext(ctx, "draft", func(tk *ticket.Ticket) error {
		return tk.PatchPluginFields("triage", "provider", 1, map[string]any{"priority": "low"}, nil)
	}))
	check(2, "triage")
	tk := h.readTask("draft.md")
	require.NoError(t, tk.PatchPluginFields("triage", "provider", 1, nil, []string{"priority"}))
	data, err := tk.Marshal()
	require.NoError(t, err)
	path := h.writeTicket("draft.md", string(data))
	require.NoError(t, d.observeFileChange(path, true))
	check(3, "")
	require.NoError(t, d.observeFileChange(path, true))
	fieldUpdates(t, d, 3)
}
