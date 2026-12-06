package launchjournal

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/tmux"
)

func TestJournalScopeAndProtection(t *testing.T) {
	root := t.TempDir()
	board := filepath.Join(root, "board")
	alias := filepath.Join(root, "alias")
	lock := filepath.Join(root, "not-created", "lock")
	logs := filepath.Join(root, "logs")
	require.NoError(t, os.Mkdir(board, 0700))
	require.NoError(t, os.Symlink(board, alias))
	j, err := Open(logs, board, lock)
	require.NoError(t, err)
	r := Record{TicketID: "tst-one", Generation: "first", State: Intent, Repository: "/common", Branch: "work", Worktree: "/workspace"}
	require.NoError(t, j.Replace(nil, r))
	same, err := Open(logs, alias, lock)
	require.NoError(t, err)
	got, err := same.Load(r.TicketID)
	require.NoError(t, err)
	require.Equal(t, r, got)
	require.ErrorIs(t, same.Guard(r.TicketID, "", "", ""), ErrReserved)
	require.ErrorIs(t, same.Guard("another-id", r.Repository, r.Branch, ""), ErrReserved)
	require.ErrorIs(t, same.Guard("another-id", "", "", r.Worktree), ErrReserved)
	require.NoError(t, same.Guard("another-id", "/another-repo", r.Branch, "/other"))

	for _, tc := range []scope{{Board: root, Lock: lock}, {Board: board, Lock: lock + "-other"}} {
		other, err := Open(logs, tc.Board, tc.Lock)
		require.NoError(t, err)
		_, err = other.Load(r.TicketID)
		require.ErrorIs(t, err, os.ErrNotExist)
	}

	stopped := r
	stopped.State = Stopped
	require.NoError(t, j.Replace(&r, stopped))
	require.NoError(t, same.Guard(r.TicketID, r.Repository, r.Branch, r.Worktree))
	require.ErrorIs(t, j.Replace(&r, r), ErrChanged)
}

func TestK1LegacyLaunchScope(t *testing.T) {
	root := t.TempDir()
	j, err := Open(root, root, filepath.Join(root, "lock"))
	require.NoError(t, err)
	legacy := j.scope
	legacy.Instance = "old-host"
	record := Record{TicketID: "tst-old", Generation: "legacy", State: Intent, Worktree: "/workspace"}
	other := legacy
	other.Lock += "-foreign"
	writeK1Entry(t, j, other, entry{Version: 1, Scope: other, Record: record})
	require.NoError(t, j.Guard(record.TicketID, "", "", record.Worktree))
	writeK1Entry(t, j, legacy, entry{Version: 1, Scope: legacy, Record: record})
	require.ErrorIs(t, j.Guard("other-ticket", "", "", record.Worktree), ErrReserved)
	loaded, err := j.Load(record.TicketID)
	require.NoError(t, err)
	require.Equal(t, "old-host", loaded.Instance)
	stopped := loaded
	stopped.State = Stopped
	stopped.ClaimStarted, stopped.ClaimOwner = "claim-start", "new-host"
	require.NoError(t, j.Replace(&loaded, stopped))
	records, err := j.List()
	require.NoError(t, err)
	require.Equal(t, []Record{stopped}, records)

	writeK1Entry(t, j, j.scope, entry{Version: 1, Scope: j.scope, Record: record})
	_, err = j.Load(record.TicketID)
	require.ErrorIs(t, err, ErrReserved)
	require.ErrorIs(t, j.Guard(record.TicketID, "", "", ""), ErrReserved)
}

func writeK1Entry(t *testing.T, j *Journal, s scope, e entry) {
	t.Helper()
	dir := filepath.Join(j.root, s.key())
	require.NoError(t, os.MkdirAll(dir, 0700))
	data, err := json.Marshal(e)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, e.TicketID+".json"), data, 0600))
}

func TestK1CorruptLegacyDirectoryNeedsValidForeignScopeEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, dirScope, sibling string
		allow                   bool
	}{
		{name: "foreign board with valid sibling", dirScope: "foreign", sibling: "valid", allow: true},
		{name: "foreign board without valid entries", dirScope: "foreign"},
		{name: "foreign board with unsupported sibling version", dirScope: "foreign", sibling: "version"},
		{name: "foreign board with invalid sibling state", dirScope: "foreign", sibling: "state"},
		{name: "foreign sibling stored under wrong hash", dirScope: "current", sibling: "misplaced"},
		{name: "corruption in legacy directory of this board", dirScope: "legacy", sibling: "valid"},
		{name: "different lock on this board is not a foreign board", dirScope: "other-lock", sibling: "valid"},
		{name: "corruption in current directory of this board", dirScope: "current", sibling: "valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			j, err := Open(root, filepath.Join(root, "board"), filepath.Join(root, "lock"))
			require.NoError(t, err)
			local := Record{TicketID: "tst-a", Generation: "local", State: Intent, Worktree: "/workspace"}
			require.NoError(t, j.Replace(nil, local))
			foreign := j.scope
			foreign.Board += "-other"
			foreign.Instance = "old-host"
			s := j.scope
			switch tc.dirScope {
			case "legacy":
				s.Instance = "old-host"
			case "other-lock":
				s.Instance = "old-host"
				s.Lock += "-other"
			case "foreign":
				s = foreign
			}
			dir := filepath.Join(j.root, s.key())
			require.NoError(t, os.MkdirAll(dir, 0700))
			broken := filepath.Join(dir, local.TicketID+".json")
			require.NoError(t, os.WriteFile(broken, []byte("{broken"), 0600))
			if tc.sibling != "" {
				r := Record{TicketID: "tst-z", Generation: "sibling", State: Stopped}
				e := entry{Version: 1, Scope: s, Record: r}
				switch tc.sibling {
				case "version":
					e.Version = 2
				case "state":
					e.State = Ready // No window identity.
				case "misplaced":
					e.Scope = foreign
				}
				writeK1Entry(t, j, s, e)
			}
			got, loadErr := j.Load(local.TicketID)
			list, listErr := j.List()
			stopped := local
			stopped.State = Stopped
			if tc.allow {
				require.NoError(t, loadErr)
				require.Equal(t, local, got)
				require.NoError(t, listErr)
				require.Equal(t, []Record{local}, list)
				require.ErrorIs(t, j.Guard("other-ticket", "", "", local.Worktree), ErrReserved)
				require.NoError(t, j.Replace(&local, stopped))
				require.NoError(t, j.Guard(local.TicketID, "", "", local.Worktree))
			} else {
				require.ErrorContains(t, loadErr, broken)
				require.ErrorContains(t, listErr, broken)
				require.ErrorContains(t, j.Guard("other-ticket", "", "", local.Worktree), broken)
				require.ErrorContains(t, j.Replace(&local, stopped), broken)
			}
		})
	}
}

func TestResolveRechecksTerminalGeneration(t *testing.T) {
	root := t.TempDir()
	j, err := Open(root, root, filepath.Join(root, "lock"))
	require.NoError(t, err)
	identity := tmux.WindowIdentity{SocketPath: "/tmp/socket", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
	created := Record{TicketID: "tst-id", Generation: "first", State: Created, Window: identity}
	require.NoError(t, j.Replace(nil, created))
	_, err = j.ResolveWith(created.TicketID, func(tmux.WindowIdentity) (bool, error) {
		t.Fatal("terminal must not be exposed before ready")
		return false, nil
	})
	require.ErrorIs(t, err, ErrNoTerminal)
	ready := created
	ready.State = Ready
	require.NoError(t, j.Replace(&created, ready))
	failure := errors.New("inspection failed")
	_, err = j.ResolveWith(ready.TicketID, func(tmux.WindowIdentity) (bool, error) { return false, failure })
	require.ErrorIs(t, err, failure)
	_, err = j.ResolveWith(ready.TicketID, func(inspected tmux.WindowIdentity) (bool, error) {
		require.Equal(t, identity, inspected)
		stopped := ready
		stopped.State = Stopped
		require.NoError(t, j.Replace(&ready, stopped))
		return true, nil
	})
	require.ErrorIs(t, err, ErrChanged)
}
