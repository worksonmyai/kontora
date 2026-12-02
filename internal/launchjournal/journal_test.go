package launchjournal

import (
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
	j, err := Open(logs, board, lock, "daemon-a")
	require.NoError(t, err)
	r := Record{TicketID: "tst-one", Generation: "first", State: Intent, Repository: "/common", Branch: "work", Worktree: "/workspace"}
	require.NoError(t, j.Replace(nil, r))
	same, err := Open(logs, alias, lock, "daemon-a")
	require.NoError(t, err)
	got, err := same.Load(r.TicketID)
	require.NoError(t, err)
	require.Equal(t, r, got)
	require.ErrorIs(t, same.Guard(r.TicketID, "", "", ""), ErrReserved)
	require.ErrorIs(t, same.Guard("another-id", r.Repository, r.Branch, ""), ErrReserved)
	require.ErrorIs(t, same.Guard("another-id", "", "", r.Worktree), ErrReserved)
	require.NoError(t, same.Guard("another-id", "/another-repo", r.Branch, "/other"))

	for _, tc := range []scope{{Board: root, Lock: lock, Instance: "daemon-a"}, {Board: board, Lock: lock + "-other", Instance: "daemon-a"}, {Board: board, Lock: lock, Instance: "daemon-b"}} {
		other, err := Open(logs, tc.Board, tc.Lock, tc.Instance)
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

func TestResolveRechecksTerminalGeneration(t *testing.T) {
	root := t.TempDir()
	j, err := Open(root, root, filepath.Join(root, "lock"), "daemon")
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
