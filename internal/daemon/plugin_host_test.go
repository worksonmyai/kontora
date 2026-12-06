package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestPluginHostTicketCallsFromLua(t *testing.T) {
	h := newReloadHarness(t)
	const source = "tst-source"
	const hidden = "tst-hidden"
	h.writeTicket(source+".md", h.taskMD(source, "open", "one-stage"))
	h.writeTicket(hidden+".md", h.taskMD(hidden, "archived", "one-stage"))
	path := filepath.Join(t.TempDir(), "host.lua")
	require.NoError(t, os.WriteFile(path, []byte(`
local k = require('kontora')
local function has_ticket(rows, id)
  for _, row in ipairs(rows) do
    if row.id == id then return true end
  end
  return false
end
return k.plugin {
  name = 'host-test',
  waits = {{mode = 'board', ports = {'pass'}, default_poll = '1m', probe = function(input)
    local id = input.ticket_id
    local source = k.tickets.get(id)
    assert(source.id == id and source.body:find('Test ticket tst-source', 1, true))
    local visible = k.tickets.list()
    assert(has_ticket(visible, id) and not has_ticket(visible, 'tst-hidden'))
    assert(has_ticket(k.tickets.list {include_hidden = true}, 'tst-hidden'))
    local ok, err = pcall(k.tickets.move, id, 'done')
    assert(not ok and tostring(err):find('own ticket', 1, true))
    ok, err = pcall(k.tickets.run, string.upper(id))
    assert(not ok and tostring(err):find('own ticket', 1, true))
    local followup = k.tickets.create {
      title = 'Plugin follow-up', path = source.path, pipeline = 'one-stage', status = 'open',
      body = 'Created from a plugin callback',
    }
    k.tickets.note(followup.id, 'Created for ' .. id)
    k.tickets.move(followup.id, 'human_review')
    assert(k.tickets.get(followup.id).status == 'human_review')
    k.tickets.move(followup.id, 'open')
    k.tickets.run(followup.id)
    return {port = 'pass', output = followup.id}
  end}},
}
`), 0o600))
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("auto_pick_up: false\nplugins: {reviewer: {path: %q}}\n", path)}))
	startPluginHostTestDaemon(t, h, d)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res, err := d.plugins().Probe(ctx, pluginwire.ProbeInput{Mode: "reviewer/board", TicketID: source})
	require.NoError(t, err)
	require.Equal(t, "pass", res.Port)
	require.NotEmpty(t, res.Output)

	file := h.waitForStatus(res.Output+".md", ticket.StatusDone, 10*time.Second)
	require.Contains(t, file.Body, "Created from a plugin callback")
	original, err := d.GetTicket(source)
	require.NoError(t, err)
	require.Equal(t, "open", original.Status)
	followup, err := d.GetTicket(res.Output)
	require.NoError(t, err)
	require.Len(t, followup.Notes, 1)
	require.Equal(t, "plugin:reviewer", followup.Notes[0].Author)
	require.Equal(t, "Created for "+source, followup.Notes[0].Text)
}

func TestPluginHostLifecycleWritesDoNotReenterPlugin(t *testing.T) {
	h := newReloadHarness(t)
	path := filepath.Join(t.TempDir(), "events.lua")
	require.NoError(t, os.WriteFile(path, []byte(`
local k = require('kontora')
return k.plugin {
  name = 'host-event-test',
  on = {
    ticket_created = function(e)
      assert(e.kind == 'ticket_created' and e.id ~= '' and e.to == 'open')
      if e.title == 'Plugin follow-up' then
        k.tickets.note(e.ticket_id, 'Received plugin-created event')
        return
      end
      assert(e.title == 'Source ticket')
      local followup = k.tickets.create {title = 'Plugin follow-up', path = e.repo_path, status = 'open'}
      k.tickets.move(followup.id, 'human_review')
      k.tickets.note(e.ticket_id, followup.id)
    end,
    status_changed = function(e)
      k.tickets.note(e.ticket_id, e.from .. ' -> ' .. e.to)
    end,
  },
}
`), 0o600))
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("auto_pick_up: false\nplugins: {reviewer: {path: %q}}\n", path)}))
	startPluginHostTestDaemon(t, h, d)
	source, err := d.CreateTicket(web.CreateTicketRequest{Title: "Source ticket", Path: h.repoDir, Status: "open"})
	require.NoError(t, err)
	note := waitForPluginHostNote(t, d, source.ID, func(web.NoteInfo) bool { return true })
	require.Equal(t, "plugin:reviewer", note.Author)
	followup, err := d.GetTicket(note.Text)
	require.NoError(t, err)
	require.Equal(t, "Plugin follow-up", followup.Title)
	require.Equal(t, "human_review", followup.Status)

	// Wait until the callback has returned before writing as the operator.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = d.plugins().Doctor(ctx, "reviewer")
	require.NoError(t, err)
	require.NoError(t, d.MoveTicket(followup.ID, "done"))
	note = waitForPluginHostNote(t, d, followup.ID, func(n web.NoteInfo) bool { return n.Text == "human_review -> done" })
	require.Equal(t, "plugin:reviewer", note.Author)
	// The plugin receives events in order. Any earlier callback for either
	// plugin write would have added another note before the operator event.
	followup, err = d.GetTicket(followup.ID)
	require.NoError(t, err)
	require.Len(t, followup.Notes, 1)
}

func startPluginHostTestDaemon(t *testing.T, h *reloadHarness, d *Daemon) {
	t.Helper()
	runDaemon(t, d)
	require.Eventually(t, func() bool {
		return strings.Contains(h.logBuf.String(), "daemon started")
	}, 5*time.Second, 10*time.Millisecond)
}

func waitForPluginHostNote(t *testing.T, d *Daemon, id string, match func(web.NoteInfo) bool) web.NoteInfo {
	t.Helper()
	var note web.NoteInfo
	require.Eventually(t, func() bool {
		info, err := d.GetTicket(id)
		if err != nil {
			return false
		}
		for _, n := range info.Notes {
			if match(n) {
				note = n
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "waiting for a plugin note on %s", id)
	return note
}

func TestPluginHostTicketScope(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	host := d.pluginHost("reviewer")
	created, err := d.CreateTicket(web.CreateTicketRequest{
		Title: "Source ticket", Path: h.repoDir, Pipeline: "one-stage", Status: "open",
	})
	require.NoError(t, err)
	scoped := pluginwire.WithScope(t.Context(), pluginwire.Scope{Ticket: created.ID})

	for _, tc := range []struct{ name, id string }{
		{"exact", created.ID},
		{"different case", strings.ToUpper(created.ID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, err := range []error{
				host.MoveTicket(scoped, tc.id, "done"),
				host.RunTicket(scoped, tc.id),
			} {
				require.ErrorIs(t, err, web.ErrInvalidState)
				require.ErrorContains(t, err, "own ticket")
			}
		})
	}
	prefix := created.ID[:len(created.ID)-1]
	require.ErrorIs(t, host.MoveTicket(scoped, prefix, "done"), web.ErrTicketNotFound)
	require.ErrorIs(t, host.RunTicket(scoped, prefix), web.ErrTicketNotFound)
	got := h.readTask(created.ID + ".md")
	require.Equal(t, ticket.StatusOpen, got.Status)

	ctx, cancel := context.WithCancel(scoped)
	cancel()
	require.ErrorIs(t, host.AddNote(ctx, created.ID, "Do not save this"), context.Canceled)
	require.Equal(t, got.Body, h.readTask(created.ID+".md").Body)
}

func TestPluginHostTicketWritesCancelUnderContention(t *testing.T) {
	for _, lock := range []string{"board", "daemon"} {
		for _, action := range []struct {
			name string
			run  func(context.Context, pluginwire.Host, string, string) error
		}{
			{"create", func(ctx context.Context, host pluginwire.Host, _, repo string) error {
				_, err := host.CreateTicket(ctx, json.RawMessage(fmt.Sprintf(`{"title":"Late ticket","status":"open","path":%q}`, repo)))
				return err
			}},
			{"note", func(ctx context.Context, host pluginwire.Host, id, _ string) error {
				return host.AddNote(ctx, id, "late note")
			}},
			{"move", func(ctx context.Context, host pluginwire.Host, id, _ string) error {
				return host.MoveTicket(ctx, id, "done")
			}},
			{"move to todo", func(ctx context.Context, host pluginwire.Host, id, _ string) error {
				return host.MoveTicket(ctx, id, "todo")
			}},
			{"run", func(ctx context.Context, host pluginwire.Host, id, _ string) error {
				return host.RunTicket(ctx, id)
			}},
		} {
			t.Run(lock+"/"+action.name, func(t *testing.T) {
				h := newHarness(t)
				d := h.newDaemon(h.cfg)
				created, err := d.CreateTicket(web.CreateTicketRequest{Title: "Source ticket", Path: h.repoDir, Pipeline: "one-stage", Status: "open"})
				require.NoError(t, err)
				path := filepath.Join(h.tasksDir, created.ID+".md")
				before, err := os.ReadFile(path)
				require.NoError(t, err)
				host := d.pluginHost("reviewer")
				done := make(chan error, 1)
				invoke := func() error {
					go func() {
						ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
						defer cancel()
						done <- action.run(ctx, host, created.ID, h.repoDir)
					}()
					select {
					case err := <-done:
						return err
					case <-time.After(2 * time.Second):
						return fmt.Errorf("host write did not return while the %s lock was held", lock)
					}
				}
				if lock == "board" {
					err = ticket.WithBoardMutation(h.tasksDir, invoke)
				} else {
					d.mu.Lock()
					err = invoke()
					d.mu.Unlock()
				}
				require.ErrorIs(t, err, context.DeadlineExceeded)
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, before, after)
				files, err := ticket.ListFiles(h.tasksDir)
				require.NoError(t, err)
				require.Equal(t, []string{path}, files)
				require.Empty(t, d.queued)
			})
		}
	}
}

func TestPluginHostUploadIsReadableWhenPublished(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	host := d.pluginHost("reviewer")
	registered := make(chan bool, 1)
	read := make(chan error, 1)
	d.events.SetConsumers([]event.Consumer{{
		Name: "reader",
		Accept: func(e event.Event) bool {
			if e.Kind != event.TicketCreated {
				return false
			}
			// Accept runs during publication, before the worker can acquire d.mu.
			registered <- d.tickets[e.TicketID] != nil
			return true
		},
		Handle: func(ctx context.Context, e event.Event) error {
			_, err := host.GetTicket(ctx, e.TicketID)
			read <- err
			return err
		},
	}})
	d.events.Start(t.Context())
	t.Cleanup(d.events.Stop)
	_, err := d.UploadTicket([]byte(h.taskMD("existing", "open", "one-stage")))
	require.NoError(t, err)
	select {
	case ok := <-registered:
		require.True(t, ok, "creation must be published after registration")
	default:
		t.Fatal("missing creation event")
	}
	select {
	case err := <-read:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("plugin host did not read the uploaded ticket")
	}
}

func TestPluginHostRunAutomationByKey(t *testing.T) {
	_, d, def, _ := automationFixture(t)
	host := d.pluginHost("reviewer")
	ctx := t.Context()
	options := json.RawMessage(`{"request_id":"receipt-1","input":{"ticket":"source"}}`)
	raw, err := host.RunAutomation(ctx, def.Key, options)
	require.NoError(t, err)
	var run automation.Run
	require.NoError(t, json.Unmarshal(raw, &run))
	require.Equal(t, def.ID, run.AutomationID)
	require.Equal(t, def.Key, run.Key)
	require.Equal(t, "plugin", run.Trigger)
	require.JSONEq(t, `{"ticket":"source"}`, string(run.Input))

	replayed, err := host.RunAutomation(ctx, def.Key, options)
	require.NoError(t, err)
	var same automation.Run
	require.NoError(t, json.Unmarshal(replayed, &same))
	require.Equal(t, run.InvocationID, same.InvocationID)
	_, err = host.RunAutomation(ctx, def.Key, json.RawMessage(`{"request_id":"receipt-1","input":{"ticket":"other"}}`))
	require.ErrorIs(t, err, automation.ErrConflict)
	_, err = host.RunAutomation(ctx, "missing-key", nil)
	require.ErrorIs(t, err, automation.ErrNotFound)
	_, err = host.RunAutomation(ctx, def.Key, nil)
	require.NoError(t, err)

	d.automationMu.Lock()
	deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	done := make(chan error, 1)
	go func() {
		_, err := host.RunAutomation(deadline, def.Key, nil)
		done <- err
	}()
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		err = fmt.Errorf("host write did not return while the automation lock was held")
	}
	cancel()
	d.automationMu.Unlock()
	require.ErrorIs(t, err, context.DeadlineExceeded)

	runs, err := d.AutomationRuns(def.ID)
	require.NoError(t, err)
	require.Len(t, runs, 2)
}
