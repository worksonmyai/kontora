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
		acked                 bool
	}{
		{name: "journal write failed", identity: "v1", state: "pending"},
		{name: "journal already acknowledged", identity: "v1", state: "acked", acked: true},
		{name: "subscriber replaced", identity: "v2", state: "quarantined"},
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
			automationClose(t, d)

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
			require.NoError(t, restarted.automationStore.FlushCompletions(func([]event.Delivery) error { return interrupted }))
		})
	}
}
