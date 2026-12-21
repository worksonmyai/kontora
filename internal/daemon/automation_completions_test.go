package daemon

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/event"
)

func TestAutomationCompletionRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, identity, state string
		acked, resolve        bool
	}{
		{name: "journal write failed", identity: "v1", state: "pending"},
		{name: "journal already acknowledged", identity: "v1", state: "acked", acked: true},
		{name: "subscriber replaced", identity: "v2", state: "quarantined"},
		{name: "resolve after recovery", identity: "v2", state: "quarantined", resolve: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d, def, _ := automationFixture(t)
			subscribe := func(d *Daemon, identity string) {
				routes := &pluginSubscriptions{byID: make(map[string]pluginSubscription)}
				for _, name := range []string{"audit", "starter", "stopper"} {
					s := pluginSubscription{Subscription: name + "/done", Identity: identity, name: name, kind: event.AutomationCompleted}
					routes.byID[s.Subscription] = s
					routes.durable = append(routes.durable, s)
				}
				d.pluginSubscriptions.Store(routes)
			}
			subscribe(d, "v1")
			// The missing parent prevents the first journal write.
			var err error
			d.pluginJournal, err = event.OpenJournal(filepath.Join(t.TempDir(), "missing", "events"), h.tasksDir)
			require.NoError(t, err)
			run, _, err := d.automationStore.AllocateWithOptions(def.ID, "manual", "first", time.Time{}, time.Time{}, time.Now(), automation.AllocationOptions{
				TriggerChain: []string{"plugin:starter"},
			})
			require.NoError(t, err)
			d.automationMu.Lock()
			saved, err := d.stopAutomationLocked(def.ID, run.N, "stopped by plugin:stopper")
			d.automationMu.Unlock()
			require.NoError(t, err)
			require.Equal(t, "terminal", saved.Phase)
			_, err = d.pluginJournal.Snapshot()
			require.Error(t, err)

			path := filepath.Join(t.TempDir(), "events")
			journal, err := event.OpenJournal(path, h.tasksDir)
			require.NoError(t, err)
			var original event.Event
			interrupted := errors.New("stopped before clearing the pending completion")
			err = d.automationStore.FlushCompletions(func(rows []event.Delivery) error {
				require.Len(t, rows, 1)
				original = rows[0].Event
				if tc.resolve {
					require.NoError(t, journal.Record(rows))
					require.NoError(t, journal.Reconcile(nil))
				}
				if tc.acked {
					require.NoError(t, journal.Record(rows))
					item, ok, err := journal.Claim(time.Now())
					require.NoError(t, err)
					require.True(t, ok)
					require.NoError(t, journal.Finish(item, time.Now(), event.Outcome{}))
				}
				return interrupted
			})
			require.ErrorIs(t, err, interrupted)
			require.NotEmpty(t, original.ID)
			require.Equal(t, "stopper", original.Plugin)
			require.Equal(t, []string{"plugin:starter", def.ID}, original.TriggerChain)
			require.Equal(t, strconv.FormatUint(saved.Revision, 10), original.Revision)
			if tc.resolve {
				d.pluginJournal = journal
				resolve := func() error { return d.ResolvePluginDelivery(t.Context(), "audit/done", original.ID, "v1") }
				require.ErrorContains(t, resolve(), "conflict")
				d.automationErr = automation.ErrUnavailable
				require.ErrorContains(t, resolve(), "conflict")
			}
			automationClose(t, d)

			if tc.resolve {
				other := h.newDaemon(h.cfg, WithConfigPath(filepath.Join(filepath.Dir(d.configPath), "other.yaml")))
				other.pluginJournal, err = event.OpenJournal(path, h.tasksDir)
				require.NoError(t, err)
				closeOther := other.startAutomations(h.tasksDir)
				require.NoError(t, other.automationErr)
				err = other.ResolvePluginDelivery(t.Context(), "audit/done", original.ID, "v1")
				closeOther()
				require.ErrorContains(t, err, "conflict")
			}

			h.cfg.Automations = nil
			restarted := h.newDaemon(h.cfg, WithConfigPath(d.configPath))
			restarted.pluginJournal, err = event.OpenJournal(path, h.tasksDir)
			require.NoError(t, err)
			subscribe(restarted, tc.identity)
			t.Cleanup(restarted.startAutomations(h.tasksDir))
			require.NoError(t, restarted.automationErr)
			restarted.recoverAutomationRuns()
			rows, err := restarted.pluginJournal.Snapshot()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, "audit/done", rows[0].Subscription)
			require.Equal(t, "v1", rows[0].Identity)
			require.Equal(t, tc.state, rows[0].State)
			require.Equal(t, original, rows[0].Event)
			require.Empty(t, restarted.automationJobs)
			if tc.resolve {
				require.NoError(t, restarted.ResolvePluginDelivery(t.Context(), "audit/done", original.ID, "v1"))
				require.NoError(t, restarted.recoverAutomationCompletions())
				rows, err = restarted.pluginJournal.Snapshot()
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, "cancelled", rows[0].State)
			}
			require.NoError(t, restarted.automationStore.FlushCompletions(func([]event.Delivery) error { return interrupted }))
		})
	}
}
