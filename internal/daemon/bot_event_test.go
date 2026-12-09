package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestBotTriggerChainTicketWrites(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind event.Kind
	}{
		{"ticket.create", event.TicketCreated},
		{"ticket.queue", event.StatusChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d, a, _ := automationFixture(t)
			a.On = []automation.Trigger{{Event: string(tc.kind)}}
			a, err := d.UpdateAutomation(a.ID, a.Revision, a.Spec)
			require.NoError(t, err)
			b, err := d.CreateAutomation("second", "second", a.Spec)
			require.NoError(t, err)
			root, err := d.RunAutomation(a.ID, "root", nil)
			require.NoError(t, err)
			ids := []string{"tst-first", "tst-second", "tst-third"}
			if tc.kind == event.StatusChanged {
				for _, id := range ids {
					seedPluginEventTicket(h, d, id, h.taskMD(id, "open", "one-stage"))
				}
			}

			// Report after routing on the same worker, including when no automation
			// matched, so assertions don't race asynchronous event delivery.
			type handled struct {
				e   event.Event
				err error
			}
			done := make(chan handled, 3)
			consumer := d.automationEventConsumer()
			prepare := consumer.Prepare
			consumer.Prepare = func(e event.Event) func(context.Context, event.Event) error {
				handle := prepare(e)
				return func(ctx context.Context, e event.Event) error {
					var err error
					if handle != nil {
						err = handle(ctx, e)
					}
					select {
					case done <- handled{e, err}:
					case <-ctx.Done():
					}
					return err
				}
			}
			d.events.SetConsumers([]event.Consumer{consumer})
			d.events.Start(t.Context())
			defer d.events.Stop()

			write := func(ctx context.Context, id string, chain []string) event.Event {
				t.Helper()
				args := map[string]string{"id": id}
				if tc.kind == event.TicketCreated {
					args = map[string]string{"title": id, "path": h.repoDir, "status": "open"}
				}
				raw, err := json.Marshal(args)
				require.NoError(t, err)
				action, err := d.prepareBotBoardAction(tc.name, raw)
				require.NoError(t, err)
				result, err := action.apply(ctx, id)
				require.NoError(t, err)
				if tc.kind == event.TicketCreated {
					id = result.(web.TicketInfo).ID
				}
				select {
				case result := <-done:
					require.NoError(t, result.err)
					require.Equal(t, id, result.e.TicketID)
					require.Equal(t, tc.kind, result.e.Kind)
					if tc.kind == event.StatusChanged {
						require.Equal(t, "open", result.e.From)
						require.Equal(t, "todo", result.e.To)
					}
					require.Equal(t, chain, result.e.TriggerChain)
					return result.e
				case <-time.After(5 * time.Second):
					t.Fatal("ticket lifecycle event was not handled")
					return event.Event{}
				}
			}
			first := write(withBotTriggerChain(t.Context(), root), ids[0], []string{a.ID})
			runs, err := d.AutomationRuns(a.ID)
			require.NoError(t, err)
			require.Len(t, runs, 1, "A must not trigger itself from its ticket write")
			runs, err = d.AutomationRuns(b.ID)
			require.NoError(t, err)
			require.Len(t, runs, 1, "A can still trigger B")
			require.Equal(t, []string{a.ID}, runs[0].TriggerChain)
			input, err := json.Marshal(first)
			require.NoError(t, err)
			require.JSONEq(t, string(input), string(runs[0].Input))

			write(withBotTriggerChain(t.Context(), runs[0]), ids[1], []string{a.ID, b.ID})
			for _, id := range []string{a.ID, b.ID} {
				runs, err := d.AutomationRuns(id)
				require.NoError(t, err)
				require.Len(t, runs, 1, "B cannot trigger itself or ancestor A")
			}

			write(t.Context(), ids[2], nil)
			for _, id := range []string{a.ID, b.ID} {
				runs, err := d.AutomationRuns(id)
				require.NoError(t, err)
				require.Len(t, runs, 2, "ordinary writes still trigger automations")
				require.Empty(t, runs[0].TriggerChain)
			}
		})
	}
}

func TestBotTriggerChainDerivedEpic(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const parent = "tst-parent"
	seedPluginEventTicket(h, d, parent, h.epicMD(parent, "open"))
	out := capturePluginEvents(t, d)

	run := automation.Run{AutomationID: "aut-0123456789abcdef0123456789abcdef"}
	ctx := withBotTriggerChain(t.Context(), run)
	_, err := d.createTicket(ctx, web.CreateTicketRequest{
		Title: "Queued child", Path: h.repoDir, Parent: parent, Pipeline: "one-stage", Status: "todo",
	})
	require.NoError(t, err)
	require.Equal(t, event.TicketCreated, receivePluginEvent(t, out, "child creation").Kind)
	derived := receivePluginEvent(t, out, "epic derivation")
	require.Equal(t, event.StatusChanged, derived.Kind)
	require.Equal(t, parent, derived.TicketID)
	require.Equal(t, "in_progress", derived.To)
	require.Equal(t, []string{run.AutomationID}, derived.TriggerChain)
}

func TestBotTriggerChainDirectReceiptsAndRestart(t *testing.T) {
	h, d, a, _ := automationFixture(t)
	b, err := d.CreateAutomation("second", "second", a.Spec)
	require.NoError(t, err)
	root, err := d.RunAutomation(a.ID, "root", nil)
	require.NoError(t, err)
	ctx := withBotTriggerChain(t.Context(), root)

	_, err = d.runBotAutomation(ctx, a.ID, "root", nil)
	require.ErrorIs(t, err, web.ErrBotConflict, "self-trigger is refused even with an existing receipt")
	input := json.RawMessage(`{"trigger_chain":["` + b.ID + `"],"operator":"hello"}`)
	child, err := d.runBotAutomation(ctx, b.ID, "child", input)
	require.NoError(t, err)
	require.Equal(t, input, child.Input, "a reserved-looking key is still operator data")
	require.Equal(t, []string{a.ID}, child.TriggerChain)

	automationClose(t, d)
	t.Cleanup(d.startAutomations(h.tasksDir))
	require.NoError(t, d.automationErr)
	replayed, err := d.runBotAutomation(ctx, b.ID, "child", input)
	require.NoError(t, err)
	require.Equal(t, child.N, replayed.N)
	require.Equal(t, input, replayed.Input)
	require.Equal(t, []string{a.ID}, replayed.TriggerChain)
	_, err = d.runBotAutomation(ctx, b.ID, "child", json.RawMessage(`null`))
	require.ErrorIs(t, err, automation.ErrConflict, "changing the receipt input still conflicts")

	_, err = d.runBotAutomation(withBotTriggerChain(t.Context(), replayed), a.ID, "back-to-a", nil)
	require.ErrorIs(t, err, web.ErrBotConflict, "reopened ancestry still prevents A → B → A")
	for _, id := range []string{a.ID, b.ID} {
		runs, err := d.AutomationRuns(id)
		require.NoError(t, err)
		require.Len(t, runs, 1)
	}
}
