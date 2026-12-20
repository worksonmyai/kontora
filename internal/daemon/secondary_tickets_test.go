package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestSecondaryObservation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		secondary bool
	}{
		{name: "primary aliases only"},
		{name: "primary aliases and secondaries", secondary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			dir := t.TempDir()
			missing := filepath.Join(t.TempDir(), "missing")
			cfg := h.cfg
			primaryLink := filepath.Join(t.TempDir(), "primary-link")
			require.NoError(t, os.Symlink(h.tasksDir, primaryLink))
			cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: h.tasksDir}, {Path: primaryLink}}
			wantSources := 0
			if tc.secondary {
				cfg.SecondaryTicketsDirs = append(cfg.SecondaryTicketsDirs, config.SecondaryTicketsDir{Path: dir}, config.SecondaryTicketsDir{Path: missing})
				wantSources = 2
			}
			h.writeTicket("primary.md", h.taskMD("primary", "open", "one-stage"))
			contents := map[string][]byte{}
			for _, tc := range []struct{ id, status, extra string }{
				{"queued", "todo", ""},
				{"running", "in_progress", "claimed_by: test-instance\n"},
				{"scheduled", "open", "scheduled_at: 2020-01-01T00:00:00Z\n"},
				{"epic", "in_progress", "kind: epic\nepic_execution: agent\n"},
				{"archived", "archived", ""},
				{"foreign", "outside", "kontora: false\n"},
			} {
				path := filepath.Join(dir, tc.id+".md")
				enrollment := "kontora: true\n"
				if tc.id == "foreign" {
					enrollment = ""
				}
				data := []byte(fmt.Sprintf("---\nid: %s\nstatus: %s\n%spipeline: one-stage\n%s---\n# %s\n", tc.id, tc.status, enrollment, tc.extra, tc.id))
				require.NoError(t, os.WriteFile(path, data, 0o644))
				contents[path] = data
			}
			var launches atomic.Int32
			d := h.newDaemon(cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				launches.Add(1)
				return process.Result{}, nil
			}))
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			require.Eventually(t, func() bool {
				sources := d.ListTicketSources()
				if len(sources) != wantSources || len(d.ListTickets(web.ListTicketsOptions{})) != 1 {
					return false
				}
				for _, source := range sources {
					if !source.Available && source.Error == "" {
						return false
					}
				}
				return true
			}, 5*time.Second, 10*time.Millisecond)
			sources := d.ListTicketSources()
			listedPrimary := d.ListTickets(web.ListTicketsOptions{})
			require.Len(t, listedPrimary, 1)
			assert.Equal(t, "primary", listedPrimary[0].ID)
			var source string
			for _, s := range sources {
				primary, err := config.DirectoryIdentity(h.tasksDir)
				require.NoError(t, err)
				assert.NotEqual(t, primary, s.Path, "primary must not appear in secondary inventory")
				if same, _ := config.SameDirectory(s.Path, dir); same {
					source = s.ID
					assert.True(t, s.Available)
				} else {
					assert.False(t, s.Available)
					assert.NotEmpty(t, s.Error)
					assert.Equal(t, "missing", s.Name)
				}
			}
			if tc.secondary {
				require.NotEmpty(t, source)
				listed, err := d.ListSecondaryTickets(source)
				require.NoError(t, err)
				assert.Len(t, listed, 6)
				require.Eventually(t, func() bool { d.mu.Lock(); defer d.mu.Unlock(); return len(d.tickets) == 1 }, time.Second, 10*time.Millisecond)
				for path, data := range contents {
					actual, err := os.ReadFile(path)
					require.NoError(t, err)
					assert.Equal(t, data, actual)
				}
				path := filepath.Join(dir, "queued.md")
				require.NoError(t, os.WriteFile(path, []byte("---\nid: queued\nstatus: paused\n---\n# Changed\n"), 0o644))
				require.Eventually(t, func() bool {
					d.secondaryMu.Lock()
					defer d.secondaryMu.Unlock()
					c := d.secondary[source]
					return c != nil && c.tickets["queued"] != nil && c.tickets["queued"].ticket.Status == ticket.StatusPaused
				}, 5*time.Second, 10*time.Millisecond)
				require.NoError(t, os.Remove(path))
				require.Eventually(t, func() bool {
					d.secondaryMu.Lock()
					defer d.secondaryMu.Unlock()
					return d.secondary[source].tickets["queued"] == nil
				}, 5*time.Second, 10*time.Millisecond)
			}
			cancel()
			require.NoError(t, <-errCh)
			assert.Zero(t, launches.Load())
			_, err := os.Stat(missing)
			assert.True(t, os.IsNotExist(err))
			entries, err := os.ReadDir(h.wtDir)
			require.NoError(t, err)
			assert.Empty(t, entries)
		})
	}
	for _, tc := range []struct {
		label, explicit, want, color string
		claims                       []string
		changes                      bool
	}{
		{label: "config wins", explicit: "box", want: "box", color: "mauve", claims: []string{"studio", "studio"}},
		{label: "most claims wins", want: "studio", color: "cyan", claims: []string{"frost", "studio", "studio"}, changes: true},
		{label: "ignore local claims", want: "studio", claims: []string{"test-instance", "test-instance", "studio"}},
		{label: "tie breaks by name", want: "frost", claims: []string{"studio", "frost"}},
		{label: "no remote claims", want: "tickets", claims: []string{"test-instance", ""}},
		{label: "empty folder", want: "tickets"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			h := newHarness(t)
			dir := filepath.Join(t.TempDir(), "tickets")
			require.NoError(t, os.Mkdir(dir, 0o755))
			h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir, Name: tc.explicit, Color: tc.color}}
			write := func(i int, claim string) {
				id := fmt.Sprintf("test-%d", i)
				body := fmt.Sprintf("---\nid: %s\nstatus: open\nclaimed_by: %q\n---\n# Ticket\n", id, claim)
				require.NoError(t, os.WriteFile(filepath.Join(dir, id+".md"), []byte(body), 0o644))
			}
			for i, claim := range tc.claims {
				write(i, claim)
			}
			d := h.newDaemon(h.cfg)
			stop, err := d.startSecondary(context.Background())
			require.NoError(t, err)
			stop()
			sources := d.ListTicketSources()
			require.Len(t, sources, 1)
			assert.Equal(t, tc.want, sources[0].Name)
			assert.Equal(t, tc.color, sources[0].InstanceColor)
			if !tc.changes {
				return
			}
			events, unsubscribe := d.Subscribe()
			defer unsubscribe()
			write(1, "frost")
			d.refreshSecondary(sources[0].ID)
			assert.Equal(t, "frost", d.ListTicketSources()[0].Name)
			select {
			case event := <-events:
				assert.Equal(t, "ticket_sources_changed", event.Type)
			default:
				t.Fatal("missing ticket_sources_changed event after rename")
			}
			d.setSecondaryUnavailable(sources[0].ID, os.ErrNotExist)
			assert.Equal(t, "frost", d.ListTicketSources()[0].Name)
			assert.Equal(t, tc.color, d.ListTicketSources()[0].InstanceColor)
		})
	}
}

func TestSecondaryEditingIsSourceLocal(t *testing.T) {
	for _, status := range []string{"open", "todo", "in_progress", "done", "archived", "custom"} {
		t.Run(status, func(t *testing.T) {
			h := newHarness(t)
			dir := t.TempDir()
			h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir}}
			primary := h.writeTicket("same.md", "---\nid: same\nstatus: open\n---\n# Primary\n")
			primaryBefore, err := os.ReadFile(primary)
			require.NoError(t, err)
			path := filepath.Join(dir, "same.md")
			require.NoError(t, os.WriteFile(path, []byte(fmt.Sprintf("---\nid: same\nstatus: %s\nstage: step1\nattempt: 3\ninvocation_id: retained\nscheduled_at: 2020-01-01T00:00:00Z\nhistory:\n - {stage: step1, summary: preserved}\n---\n# Secondary\n", status)), 0o644))
			d := h.newDaemon(h.cfg)
			stop, err := d.startSecondary(context.Background())
			require.NoError(t, err)
			defer stop()
			source := d.ListTicketSources()[0].ID
			description := "# Edited secondary\n"
			updated, err := d.UpdateSecondaryTicket(source, "same", web.UpdateTicketRequest{Description: &description})
			require.NoError(t, err)
			assert.Equal(t, "Edited secondary", updated.Title)
			noted, err := d.MutateSecondaryTicket(source, "same", web.SecondaryMutation{Action: web.SecondaryAddNote, Text: "Source-only note", Author: "person"})
			require.NoError(t, err)
			require.Len(t, noted.Notes, 1)
			assert.Equal(t, "Source-only note", noted.Notes[0].Text)
			st, err := ticket.ParseFile(path)
			require.NoError(t, err)
			assert.Equal(t, ticket.Status(status), st.Status)
			assert.Equal(t, "step1", st.Stage)
			assert.Equal(t, 3, st.Attempt)
			assert.Equal(t, "retained", st.InvocationID)
			assert.Equal(t, "2020-01-01T00:00:00Z", st.ScheduledAt)
			require.Len(t, st.History, 1)
			assert.Equal(t, "preserved", st.History[0].Summary)
			assert.Contains(t, st.Body, "Source-only note")
			primaryAfter, err := os.ReadFile(primary)
			require.NoError(t, err)
			assert.Equal(t, primaryBefore, primaryAfter)
			info, err := d.GetSecondaryTicket(source, "same")
			require.NoError(t, err)
			assert.Equal(t, source, info.Source)
			assert.True(t, info.CanEdit)
			assert.False(t, info.CanControl)
			assert.False(t, info.CanClaim)
			assert.Empty(t, d.ListTickets(web.ListTicketsOptions{}))
		})
	}
}

func TestBugHuntE2SecondaryNamesakesDoNotEnterPrimaryLifecycle(t *testing.T) {
	h := newHarness(t)
	first, second := t.TempDir(), t.TempDir()
	h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: first, Name: "first"}, {Path: second, Name: "second"}}
	const id = "tst-namesake"
	h.writeTicket(id+".md", h.taskMD(id, "open", "one-stage"))
	for _, dir := range []string{first, second} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, id+".md"), []byte(h.taskMD(id, "open", "one-stage")), 0o644))
	}
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	stop, err := d.startSecondary(t.Context())
	require.NoError(t, err)
	t.Cleanup(stop)
	events := make(chan event.Event, 8)
	d.events.SetConsumers([]event.Consumer{{Name: "capture", Accept: func(e event.Event) bool {
		events <- e
		return false
	}}})
	d.events.Start(t.Context())
	t.Cleanup(d.events.Stop)
	sources := make(map[string]string)
	for _, source := range d.ListTicketSources() {
		sources[source.Name] = source.ID
	}
	moved, err := d.MutateSecondaryTicket(sources["first"], id, web.SecondaryMutation{Action: web.SecondaryMove, Status: "done"})
	require.NoError(t, err)
	assert.Equal(t, sources["first"], moved.Source)
	assert.Equal(t, "done", moved.Status)
	require.NoError(t, os.WriteFile(filepath.Join(second, id+".md"), []byte(h.taskMD(id, "human_review", "one-stage")), 0o644))
	other, err := d.GetSecondaryTicket(sources["second"], id)
	require.NoError(t, err)
	assert.Equal(t, sources["second"], other.Source)
	assert.Equal(t, "human_review", other.Status)
	require.Empty(t, events)

	require.NoError(t, d.MoveTicket(id, "done"))
	require.Len(t, events, 1)
	e := <-events
	assert.Equal(t, event.StatusChanged, e.Kind)
	assert.Equal(t, id, e.TicketID)
	assert.Equal(t, "open", e.From)
	assert.Equal(t, "done", e.To)
}

func TestSecondaryStatusMove(t *testing.T) {
	for _, tc := range []struct {
		name, from, to, fields string
		wantErr                error
	}{
		{name: "finish a scheduled draft", from: "open", to: "done"},
		{name: "reopen without bringing back a schedule", from: "paused", to: "open"},
		{name: "request human review", from: "open", to: "human_review"},
		{name: "cancel queued work", from: "todo", to: "cancelled"},
		{name: "park in a custom status", from: "open", to: "research", fields: "running_status: research\n"},
		{name: "queue", from: "open", to: "todo", wantErr: web.ErrInvalidState},
		{name: "run", from: "open", to: "in_progress", wantErr: web.ErrInvalidState},
		{name: "pause", from: "open", to: "paused", wantErr: web.ErrInvalidState},
		{name: "archive", from: "done", to: "archived", wantErr: web.ErrInvalidState},
		{name: "unknown", from: "open", to: "unknown", wantErr: web.ErrInvalidState},
		{name: "same status", from: "open", to: "open", wantErr: web.ErrInvalidState},
		{name: "running", from: "in_progress", to: "done", wantErr: web.ErrInvalidState},
		{name: "custom running", from: "research", to: "done", fields: "running_status: research\n", wantErr: web.ErrInvalidState},
		{name: "archived", from: "archived", to: "done", wantErr: web.ErrInvalidState},
		{name: "passive epic", from: "open", to: "done", fields: "kind: epic\n", wantErr: web.ErrInvalidState},
		{name: "invocation", from: "paused", to: "done", fields: "invocation_id: live\n", wantErr: web.ErrInvalidState},
		{name: "annotations", from: "human_review", to: "done", fields: "annotation_return_status: open\n", wantErr: web.ErrInvalidState},
		{name: "workflow wait", from: "human_review", to: "done", fields: "graph_state: {wait: {id: wait}}\n", wantErr: web.ErrInvalidState},
		{name: "managed", from: "open", to: "done", fields: "managed: {}\n", wantErr: ticket.ErrManaged},
		{name: "protected alias", from: "&state open", to: "done", fields: "external_state: *state\n", wantErr: web.ErrInvalidState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			dir := t.TempDir()
			h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir}}
			h.cfg.Statuses = []string{"research"}
			primary := h.writeTicket("same.md", "---\nid: same\nstatus: open\n---\n# Primary\n")
			path := filepath.Join(dir, "same.md")
			before := fmt.Sprintf("---\nid: same\nstatus: %s\n%sstage: step1\nattempt: 3\nclaimed_by: other-machine\nscheduled_at: 2099-01-01T00:00:00Z\nhistory:\n - {stage: step1, summary: preserved}\n---\n# Secondary\n", tc.from, tc.fields)
			require.NoError(t, os.WriteFile(path, []byte(before), 0o644))
			d := h.newDaemon(h.cfg)
			stop, err := d.startSecondary(context.Background())
			require.NoError(t, err)
			defer stop()
			source := d.ListTicketSources()[0].ID
			info, err := d.GetSecondaryTicket(source, "same")
			require.NoError(t, err)
			assert.False(t, info.CanClaim, "a primary namesake or protected state blocks transfer")
			updated, err := d.MutateSecondaryTicket(source, "same", web.SecondaryMutation{Action: web.SecondaryMove, Status: tc.to})
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, before, string(data))
				return
			}
			require.NoError(t, err)
			assert.Contains(t, info.MoveStatuses, tc.to)
			assert.NotContains(t, updated.MoveStatuses, tc.to)
			assert.Equal(t, source, updated.Source)
			assert.Equal(t, tc.to, updated.Status)
			assert.False(t, updated.ExecutionActive)
			assert.False(t, updated.CanControl)
			st, err := ticket.ParseFile(path)
			require.NoError(t, err)
			assert.Equal(t, ticket.Status(tc.to), st.Status)
			assert.False(t, st.Kontora, "moving a ticket must not enroll it")
			assert.Empty(t, st.ScheduledAt)
			assert.Empty(t, st.RunningStatus)
			assert.Equal(t, tc.to == "done", st.CompletedAt != nil)
			assert.Equal(t, "other-machine", st.ClaimedBy)
			assert.Equal(t, "step1", st.Stage)
			assert.Equal(t, 3, st.Attempt)
			require.Len(t, st.History, 1)
			assert.Equal(t, "preserved", st.History[0].Summary)
			assert.Equal(t, "# Secondary\n", st.Body)
			local, err := ticket.ParseFile(primary)
			require.NoError(t, err)
			assert.Equal(t, ticket.StatusOpen, local.Status)
			assert.Empty(t, d.ListTickets(web.ListTicketsOptions{}))
		})
	}
}

func TestSecondaryClaim(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		conflict    bool
	}{
		{name: "idle"},
		{name: "running", extra: "status: in_progress\n", conflict: true},
		{name: "invocation", extra: "invocation_id: active\n", conflict: true},
		{name: "annotation", extra: "annotation_return_status: open\n", conflict: true},
		{name: "stale claim", extra: "claimed_by: old-daemon\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			dir := t.TempDir()
			h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir}}
			status := "status: open\n"
			if tc.name == "running" {
				status = ""
			}
			path := filepath.Join(dir, "claim.md")
			data := []byte("---\nid: claim\nkontora: true\npipeline: two-stage\npath: " + h.repoDir + "\ndeps: [missing-dep]\n" + status + tc.extra + "stage: step2\nattempt: 4\nscheduled_at: 2020-01-01T00:00:00Z\nstarted_at: 2020-01-01T00:00:00Z\nhistory:\n - {stage: step1, summary: imported}\ncustom: kept\n---\n# Claim me\n")
			require.NoError(t, os.WriteFile(path, data, 0o644))
			d := h.newDaemon(h.cfg)
			stop, err := d.startSecondary(context.Background())
			require.NoError(t, err)
			defer stop()
			source := d.ListTicketSources()[0].ID
			info, err := d.GetSecondaryTicket(source, "claim")
			require.NoError(t, err)
			got, err := d.ClaimSecondaryTicket(source, "claim", web.SecondaryClaimRequest{Revision: info.Revision})
			assertTicketIndexesMatchScan(t, d)
			if tc.conflict {
				require.Error(t, err)
				assert.Nil(t, info.RunPreview)
				actual, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, data, actual)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, info.RunPreview)
			assert.Equal(t, "step2", info.Stage)
			assert.Equal(t, []string{"step1", "step2"}, info.RunPreview.Stages)
			assert.Equal(t, []string{"missing-dep"}, info.Blockers)
			local, err := d.GetTicket("claim")
			require.NoError(t, err)
			assert.Equal(t, local.RunPreview, info.RunPreview)
			assert.Equal(t, local.Blockers, info.Blockers)
			assert.Empty(t, got.Source)
			assert.Nil(t, got.RunPreview)
			assert.Equal(t, "open", got.Status)
			assert.Empty(t, got.Stage)
			assert.Empty(t, got.ClaimedBy)
			assert.Empty(t, got.ScheduledAt)
			assert.Nil(t, got.StartedAt)
			assert.Zero(t, got.Attempt)
			require.Len(t, got.History, 1)
			assert.True(t, got.History[0].Imported)
			_, err = os.Stat(path)
			assert.True(t, os.IsNotExist(err))
			d.mu.Lock()
			assert.Empty(t, d.running)
			assert.Empty(t, d.queue)
			assert.Equal(t, []string{"claim"}, d.dependentsLocked("missing-dep"))
			d.mu.Unlock()
		})
	}
}

func TestBugHuntT1StrayTransferFileDoesNotBlockPrimaryBoard(t *testing.T) {
	h := newHarness(t)
	root := filepath.Join(h.tasksDir, ".kontora-transfers")
	require.NoError(t, os.Mkdir(root, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".DS_Store"), []byte("metadata"), 0o600))
	h.writeTicket("tst-start.md", h.taskMD("tst-start", "open", "one-stage"))
	d := h.newDaemon(h.cfg)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	errCh := make(chan error, 1)
	go func() { errCh <- d.Run(ctx) }()
	require.Eventually(t, func() bool {
		_, err := d.GetTicket("tst-start")
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
	h.writeTicket("tst-watch.md", h.taskMD("tst-watch", "open", "one-stage"))
	require.Eventually(t, func() bool {
		_, err := d.GetTicket("tst-watch")
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, d.MoveTicket("tst-watch", "done"))
	cancel()
	require.NoError(t, <-errCh)
}

func TestBugHuntT3FailedClaimDoesNotRecoverUnrelatedTransfer(t *testing.T) {
	h := newHarness(t)
	claimSource, otherSource := t.TempDir(), t.TempDir()
	h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: claimSource}}
	const claim, other = "tst-claim-fail", "tst-claim-pending"
	otherData := []byte(h.taskMD(other, "open", "one-stage"))
	otherDestination := filepath.Join(h.tasksDir, other+".md")
	require.NoError(t, os.WriteFile(filepath.Join(otherSource, other+".md"), otherData, 0o644))
	revision, err := store.Revision(otherSource, other)
	require.NoError(t, err)
	_, err = store.Transfer(store.TransferRequest{
		SourceDir: otherSource, DestinationDir: h.tasksDir, ID: other, Revision: revision,
		Validate: func(*ticket.Ticket) error { return os.WriteFile(otherDestination, otherData, 0o644) },
	})
	require.ErrorContains(t, err, "destination collision")
	blocked, err := store.RecoverTransfers(h.tasksDir)
	require.ErrorContains(t, err, "destination collision")
	require.Equal(t, map[string]bool{other: true}, blocked)
	require.NoError(t, os.Remove(otherDestination))

	require.NoError(t, os.WriteFile(filepath.Join(claimSource, claim+".md"), []byte(h.taskMD(claim, "open", "one-stage")), 0o644))
	capturePath := filepath.Join(claimSource, ".kontora-transfer-captures")
	require.NoError(t, os.WriteFile(capturePath, nil, 0o600))
	d := h.newDaemon(h.cfg)
	d.transferBlocked = blocked
	stop, err := d.startSecondary(t.Context())
	require.NoError(t, err)
	t.Cleanup(stop)
	source := d.ListTicketSources()[0].ID
	info, err := d.GetSecondaryTicket(source, claim)
	require.NoError(t, err)
	_, err = d.ClaimSecondaryTicket(source, claim, web.SecondaryClaimRequest{Revision: info.Revision})
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.ErrorContains(t, err, "unsafe transfer directory")

	pending, err := store.HasPendingTransfer(h.tasksDir, other)
	require.NoError(t, err)
	require.True(t, pending)
	_, err = os.Lstat(otherDestination)
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, os.Remove(capturePath))
	claimed, err := d.ClaimSecondaryTicket(source, claim, web.SecondaryClaimRequest{Revision: info.Revision})
	require.NoError(t, err)
	assert.Equal(t, claim, claimed.ID)
}

func TestSecondaryClaimSeedsLifecycleWithoutCreatingTicket(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir}}
	const id = "tst-claim"
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".md"), []byte(h.taskMD(id, "human_review", "one-stage")), 0o644))
	d := h.newDaemon(h.cfg)
	// No primary watcher: this models the watcher skipping the still-blocked destination.
	stop, err := d.startSecondary(t.Context())
	require.NoError(t, err)
	t.Cleanup(stop)
	var events []event.Event
	d.events.SetConsumers([]event.Consumer{{
		Name: "capture",
		Accept: func(e event.Event) bool {
			if e.TicketID == id {
				events = append(events, e)
			}
			return false
		},
	}})
	d.events.Start(t.Context())
	t.Cleanup(d.events.Stop)
	source := d.ListTicketSources()[0].ID
	info, err := d.GetSecondaryTicket(source, id)
	require.NoError(t, err)
	claimed, err := d.ClaimSecondaryTicket(source, id, web.SecondaryClaimRequest{Revision: info.Revision})
	require.NoError(t, err)
	require.Equal(t, "open", claimed.Status)
	require.Empty(t, events)

	require.NoError(t, d.MoveTicket(id, "done"))
	require.Len(t, events, 1)
	require.Equal(t, event.StatusChanged, events[0].Kind)
	require.Equal(t, "open", events[0].From)
	require.Equal(t, "done", events[0].To)
}

func TestSecondaryAssistantRefusal(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg, WithTurnSpawner(func(context.Context, TurnParams) (string, error) {
		t.Error("secondary context spawned a turn")
		return "", nil
	}))
	err := d.PostAssistantMessage("missing-thread", web.AssistantMessageRequest{Text: "inspect this", Source: "secondary-folder"})
	assert.ErrorIs(t, err, web.ErrInvalidState)
}
