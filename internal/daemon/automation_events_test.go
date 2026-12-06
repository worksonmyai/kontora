package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/event"
)

func TestAutomationEventQueueDoesNotReplayAcrossChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*automation.Spec)
	}{
		{"pause and resume", func(s *automation.Spec) { s.Enabled = false }},
		{"narrow and restore filter", func(s *automation.Spec) {
			s.On = []automation.Trigger{{Event: string(event.StatusChanged), To: []string{"open"}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d, def, _ := automationFixture(t)
			spec := def.Spec
			spec.On = []automation.Trigger{{Event: string(event.StatusChanged), To: []string{"done"}}}
			def, err := d.UpdateAutomation(def.ID, def.Revision, spec)
			require.NoError(t, err)
			other, err := d.CreateAutomation("second", "second", spec)
			require.NoError(t, err)

			entered, release := make(chan struct{}), make(chan struct{})
			consumer := d.automationEventConsumer()
			prepare := consumer.Prepare
			consumer.Prepare = func(e event.Event) func(context.Context, event.Event) error {
				if e.ID != "block" {
					return prepare(e)
				}
				return func(ctx context.Context, _ event.Event) error {
					close(entered)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
			d.events.SetConsumers([]event.Consumer{consumer})
			d.events.Start(t.Context())
			defer d.events.Stop()
			d.events.Publish(event.Event{ID: "block"})
			waitForPluginEventSignal(t, entered, "automation consumer to block")
			publish := func(id string) {
				d.events.Publish(event.Event{ID: id, Kind: event.StatusChanged, From: "todo", To: "done"})
			}
			publish("before")
			changed := spec
			tc.change(&changed)
			def, err = d.UpdateAutomation(def.ID, def.Revision, changed)
			require.NoError(t, err)
			publish("during")
			def, err = d.UpdateAutomation(def.ID, def.Revision, spec)
			require.NoError(t, err)
			publish("after")
			close(release)

			require.EventuallyWithT(t, func(c *assert.CollectT) {
				runs, err := d.AutomationRuns(other.ID)
				require.NoError(c, err)
				require.Len(c, runs, 3)
			}, 5*time.Second, 10*time.Millisecond)
			for _, want := range []struct {
				id     string
				events []string
			}{{def.ID, []string{"after"}}, {other.ID, []string{"after", "during", "before"}}} {
				runs, err := d.AutomationRuns(want.id)
				require.NoError(t, err)
				var ids []string
				for _, run := range runs {
					var e event.Event
					require.NoError(t, json.Unmarshal(run.Input, &e))
					ids = append(ids, e.ID)
				}
				require.Equal(t, want.events, ids)
			}
		})
	}
}

func TestAutomationEventMatchingOrder(t *testing.T) {
	_, d, def, _ := automationFixture(t)
	def.On = []automation.Trigger{{Event: string(event.TicketCreated)}}
	def, err := d.UpdateAutomation(def.ID, def.Revision, def.Spec)
	require.NoError(t, err)
	first, err := d.CreateAutomation("first", "aardvark", def.Spec)
	require.NoError(t, err)
	e := event.Event{ID: "match-all", Kind: event.TicketCreated}
	handle := d.automationEventConsumer().Prepare(e)
	require.NotNil(t, handle)
	require.NoError(t, handle(t.Context(), e))
	for _, id := range []string{first.ID, def.ID} {
		runs, err := d.AutomationRuns(id)
		require.NoError(t, err)
		require.Len(t, runs, 1)
		require.Equal(t, runs[0].InvocationID, automationTakeJob(t, d).key)
	}
}

func TestAutomationEventReplaceAtLaunchBoundary(t *testing.T) {
	for _, phase := range []string{"queued", "preparing"} {
		t.Run(phase, func(t *testing.T) {
			_, d, def, _ := automationFixture(t)
			def.Overlap = "replace"
			def.On = []automation.Trigger{{Event: string(event.TicketCreated)}}
			def, err := d.UpdateAutomation(def.ID, def.Revision, def.Spec)
			require.NoError(t, err)
			first, err := d.RunAutomation(def.ID, "event:same", nil)
			require.NoError(t, err)
			if phase == "preparing" {
				_, err := d.automationStore.UpdateRun(def.ID, first.N, func(r *automation.Run) error {
					r.Phase, r.StartedAt = phase, time.Now()
					return nil
				})
				require.NoError(t, err)
			}
			e := event.Event{ID: "same", Kind: event.TicketCreated}
			handle := d.automationEventConsumer().Prepare(e)
			require.NotNil(t, handle)
			for range 2 {
				require.NoError(t, handle(t.Context(), e))
			}
			runs, err := d.AutomationRuns(def.ID)
			require.NoError(t, err)
			require.Len(t, runs, 2)
			require.Equal(t, "event", runs[0].Trigger)
			require.Equal(t, "queued", runs[0].Phase)
			require.Equal(t, first.N, runs[1].N)
			require.Equal(t, "stopping", runs[1].Phase)
			require.Equal(t, "replaced by a newer run", runs[1].StopReason)
			require.ErrorIs(t, d.automationExecutions[def.ID].ctx.Err(), context.Canceled)
		})
	}
}

func TestAutomationEventAdmission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      event.Kind
		from, to  string
		disabled  bool
		occupied  bool
		wantEvent bool
	}{
		{name: "duplicate matching clauses and event replay", kind: event.StatusChanged, from: "todo", to: "done", wantEvent: true},
		{name: "wrong kind", kind: event.TicketCreated, to: "done"},
		{name: "wrong prior status", kind: event.StatusChanged, from: "open", to: "done"},
		{name: "wrong destination", kind: event.StatusChanged, from: "todo", to: "paused"},
		{name: "disabled", kind: event.StatusChanged, from: "todo", to: "done", disabled: true},
		{name: "skip overlapping run", kind: event.StatusChanged, from: "todo", to: "done", occupied: true, wantEvent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d, def, _ := automationFixture(t)
			spec := def.Spec
			spec.Enabled = !tc.disabled
			spec.Schedule = ""
			match := automation.Trigger{Event: string(event.StatusChanged), From: []string{"todo"}, To: []string{"done"}}
			spec.On = []automation.Trigger{match, match}
			def, err := d.UpdateAutomation(def.ID, def.Revision, spec)
			require.NoError(t, err)
			require.True(t, def.Next.IsZero())
			count := 0
			if tc.occupied {
				_, err := d.RunAutomation(def.ID, "manual-1", nil)
				require.NoError(t, err)
				count++
			}
			e := event.Event{ID: "unique-1", Kind: tc.kind, TicketID: "tst-trigger", From: tc.from, To: tc.to}
			handle := d.automationEventConsumer().Prepare(e)
			if tc.wantEvent {
				require.NotNil(t, handle)
				for range 2 {
					require.NoError(t, handle(t.Context(), e))
				}
			} else {
				require.Nil(t, handle)
			}
			if tc.wantEvent {
				count++
			}
			runs, err := d.AutomationRuns(def.ID)
			require.NoError(t, err)
			require.Len(t, runs, count)
			if tc.wantEvent {
				require.Equal(t, "event", runs[0].Trigger)
				var input event.Event
				require.NoError(t, json.Unmarshal(runs[0].Input, &input))
				require.Equal(t, e, input)
				if tc.occupied {
					require.Equal(t, "skipped", runs[0].Outcome)
				}
			}
		})
	}
}
