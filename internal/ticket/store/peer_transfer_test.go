package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func peerFixture(t *testing.T) (PeerStore, PeerStore) {
	t.Helper()
	req := transferFixture(t, "stage: code\nagent: old\nhistory: [{stage: code, summary: retained}]\ncustom: stays\n", true)
	return PeerStore{req.SourceDir, t.TempDir(), "server-laptop"}, PeerStore{req.DestinationDir, t.TempDir(), "client-studio"}
}

func peerOp(n int) string { return fmt.Sprintf("fa000000-0000-4000-8000-%012d", n) }

func applyPeer(t *testing.T, s PeerStore, action string, p PeerPacket, want string) PeerPacket {
	t.Helper()
	got, state, err := s.Apply(action, p, nil)
	require.NoError(t, err, action)
	require.Equal(t, want, state, action)
	return got
}

func peerSnapshot(t *testing.T, s PeerStore, n int) PeerPacket {
	t.Helper()
	p := applyPeer(t, s, "snapshot", PeerPacket{ID: transferID}, "")
	p.Operation, p.Binding = peerOp(n), "direction and review"
	return p
}

func TestPeerStoreRoundTrip(t *testing.T) {
	a, b := peerFixture(t)
	first := peerSnapshot(t, a, 1)
	first.Settings = ticket.TransferSettings{Agent: new("new"), Notify: []string{}, NotifyChannels: []string{}}
	var checked []string
	validate := func(action string) func(*ticket.Ticket) error {
		return func(doc *ticket.Ticket) error {
			checked = append(checked, action)
			if action == "preview" || action == "stage" {
				require.Equal(t, ticket.StatusOpen, doc.Status)
				require.Empty(t, doc.Stage)
				require.Equal(t, "new", doc.Agent)
				require.Equal(t, 1, doc.ImportedHistoryCount)
			} else {
				require.Equal(t, ticket.StatusPaused, doc.Status)
				require.Equal(t, "code", doc.Stage)
				require.Equal(t, "old", doc.Agent)
			}
			return nil
		}
	}
	for _, step := range []struct {
		board         PeerStore
		action, state string
	}{
		{a, "snapshot", ""}, {b, "preview", ""}, {b, "stage", "staged"}, {b, "stage", "staged"},
	} {
		_, state, err := step.board.Apply(step.action, first, validate(step.action))
		require.NoError(t, err)
		require.Equal(t, step.state, state)
	}
	query := PeerPacket{ID: first.ID, Operation: first.Operation}
	require.Equal(t, first, applyPeer(t, b, "status", query, "staged"))
	applyPeer(t, a, "status", query, "unknown")
	require.ErrorIs(t, ticket.CheckPeerTransfer(b.Dir, first.ID), ticket.ErrPeerTransfer)
	require.NoError(t, ticket.CheckPeerTransfer(a.Dir, first.ID))
	require.NoFileExists(t, filepath.Join(b.Dir, first.ID+".md"))
	log := filepath.Join(a.LogsDir, first.ID, "code.log")
	require.NoError(t, os.Mkdir(filepath.Dir(log), 0o700))
	require.NoError(t, os.WriteFile(log, []byte("old run"), 0o600))
	_, state, err := a.Apply("withdraw", first, validate("withdraw"))
	require.NoError(t, err)
	require.Equal(t, "withdrawn", state)
	require.Equal(t, []string{"snapshot", "preview", "stage", "withdraw"}, checked)
	require.NoDirExists(t, filepath.Dir(log))
	archive, err := filepath.Glob(filepath.Join(a.LogsDir, peerDirectory, "*", first.Operation+".logs", "code.log"))
	require.NoError(t, err)
	require.Len(t, archive, 1)
	data, err := os.ReadFile(archive[0])
	require.NoError(t, err)
	require.Equal(t, "old run", string(data))
	require.Equal(t, first, applyPeer(t, a, "status", query, "withdrawn"))
	applyPeer(t, b, "publish", query, "completed")
	require.NoError(t, ticket.CheckPeerTransfer(b.Dir, transferID))
	require.ErrorIs(t, ticket.CheckPeerTransfer(a.Dir, transferID), ticket.ErrPeerTransfer)
	back := peerSnapshot(t, b, 2)
	require.Equal(t, first.Operation, back.Previous)
	require.Contains(t, string(back.Markdown), "custom: stays")
	require.Contains(t, string(back.Markdown), "Description and notes stay.")
	require.Equal(t, first.Reactions, back.Reactions)
	applyPeer(t, a, "stage", back, "staged")
	applyPeer(t, b, "withdraw", back, "withdrawn")
	applyPeer(t, a, "publish", back, "completed")
	third := peerSnapshot(t, a, 3)
	require.Equal(t, back.Operation, third.Previous)
	applyPeer(t, a, "withdraw", first, "withdrawn")
	applyPeer(t, b, "publish", first, "completed")
	require.FileExists(t, filepath.Join(a.Dir, transferID+".md"))
	require.NoFileExists(t, filepath.Join(b.Dir, transferID+".md"))
	require.NoError(t, ticket.CheckPeerTransfer(a.Dir, transferID))
	require.ErrorIs(t, ticket.CheckPeerTransfer(b.Dir, transferID), ticket.ErrPeerTransfer)
	applyPeer(t, b, "stage", third, "staged")
}

func TestPeerStoreReturnRequiresMatchingExport(t *testing.T) {
	a, b := peerFixture(t)
	p := peerSnapshot(t, a, 1)
	applyPeer(t, b, "stage", p, "staged")
	applyPeer(t, a, "withdraw", p, "withdrawn")
	applyPeer(t, b, "publish", p, "completed")
	back := peerSnapshot(t, b, 2)
	path := filepath.Join(b.Dir, back.ID+".md")
	recreated := strings.Replace(string(back.Markdown), "\n", "\ncreated: 2028-01-01T00:00:00Z\n", 1)
	require.NoError(t, os.WriteFile(path, []byte(recreated), 0o600))
	_, _, snapshotErr := b.Apply("snapshot", PeerPacket{ID: back.ID}, nil)
	require.ErrorContains(t, snapshotErr, "creation time")
	require.NoError(t, os.WriteFile(path, back.Markdown, 0o600))
	for _, previous := range []string{"", peerOp(8)} {
		bad := back
		bad.Previous = previous
		_, _, err := a.Apply("stage", bad, nil)
		require.Error(t, err)
	}
	other := a
	other.Client = "another peer"
	_, _, err := other.Apply("preview", back, nil)
	require.Error(t, err)
	require.NoError(t, ticket.SetPeerTransfer(a.Dir, p.ID, peerOp(4)))
	_, _, err = a.Apply("stage", back, nil)
	require.Error(t, err)
	require.NoError(t, ticket.SetPeerTransfer(a.Dir, p.ID, p.Operation))
	applyPeer(t, a, "stage", back, "staged")
	applyPeer(t, a, "abort", back, "aborted")
	applyPeer(t, a, "publish", back, "aborted")
	require.ErrorIs(t, ticket.CheckPeerTransfer(a.Dir, p.ID), ticket.ErrPeerTransfer)
	back.Operation = peerOp(3)
	applyPeer(t, a, "stage", back, "staged")
	applyPeer(t, b, "withdraw", back, "withdrawn")
	applyPeer(t, a, "publish", back, "completed")
}

func TestPeerStoreBindsOperation(t *testing.T) {
	src, dst := peerFixture(t)
	p := peerSnapshot(t, src, 1)
	applyPeer(t, dst, "stage", p, "staged")
	for _, change := range []func(*PeerPacket){
		func(q *PeerPacket) { q.ID = "other" }, func(q *PeerPacket) { q.Operation = "../invalid" },
		func(q *PeerPacket) { q.Binding = "other review" }, func(q *PeerPacket) { q.Previous = peerOp(3) },
		func(q *PeerPacket) { q.Settings.Notify = []string{} }, func(q *PeerPacket) { q.Revision = "other" },
		func(q *PeerPacket) { q.Reactions = nil }, func(q *PeerPacket) { q.Markdown = []byte("edited") },
	} {
		q := p
		change(&q)
		_, _, err := dst.Apply("stage", q, nil)
		require.Error(t, err)
	}
	other := dst
	other.Client = "other"
	for _, action := range []string{"status", "stage", "abort", "publish"} {
		_, _, err := other.Apply(action, p, nil)
		require.Error(t, err)
	}
	other = dst
	other.Dir = t.TempDir()
	applyPeer(t, other, "status", p, "unknown")
	_, _, err := dst.Apply("withdraw", p, nil)
	require.Error(t, err)
	applyPeer(t, dst, "abort", p, "aborted")
	applyPeer(t, dst, "stage", p, "aborted")
	require.NoError(t, ticket.CheckPeerTransfer(dst.Dir, p.ID))
	require.NoFileExists(t, filepath.Join(dst.Dir, p.ID+".md"))
}

func TestPeerStoreReactionPresence(t *testing.T) {
	for _, empty := range []bool{false, true} {
		s, d := peerFixture(t)
		path := filepath.Join(s.Dir, transferID+".notes.json")
		if empty {
			require.NoError(t, os.WriteFile(path, []byte{}, 0o600))
		} else {
			require.NoError(t, os.Remove(path))
		}
		p := peerSnapshot(t, s, 1)
		require.Equal(t, empty, p.Reactions != nil)
		applyPeer(t, d, "preview", p, "")
		require.NoDirExists(t, filepath.Join(d.LogsDir, peerDirectory))
		applyPeer(t, d, "stage", p, "staged")
		applyPeer(t, s, "withdraw", p, "withdrawn")
		applyPeer(t, d, "publish", p, "completed")
		require.Equal(t, p.Reactions, peerSnapshot(t, d, 2).Reactions)
	}
}

func TestPeerStoreChecksOriginalBeforeNormalization(t *testing.T) {
	for _, fields := range []string{"kind: epic", "status: todo", "status: in_progress", "scheduled_at: 2027-01-02T00:00:00Z", "invocation_id: live", "annotation_return_status: done", "inputs:\n  brief: {type: file, id: 0123456789abcdef0123456789abcdef, name: a.zip, size: 3, sha256: " + strings.Repeat("ab", 32) + "}"} {
		s, d := peerFixture(t)
		p := peerSnapshot(t, s, 1)
		p.Markdown = []byte("---\nid: " + transferID + "\n" + fields + "\n---\n# Original\n")
		p.Revision = revisionOf(p.Markdown, p.Reactions, true)
		require.NoError(t, os.WriteFile(filepath.Join(s.Dir, p.ID+".md"), p.Markdown, 0o600))
		_, _, err := s.Apply("snapshot", p, nil)
		require.Error(t, err, fields)
		_, _, err = d.Apply("stage", p, nil)
		require.Error(t, err, fields)
		require.NoError(t, ticket.CheckPeerTransfer(d.Dir, p.ID))
	}
}

func TestPeerStorePublishDoesNotReplaceCollision(t *testing.T) {
	s, d := peerFixture(t)
	p := peerSnapshot(t, s, 1)
	applyPeer(t, d, "stage", p, "staged")
	applyPeer(t, s, "withdraw", p, "withdrawn")
	path := filepath.Join(d.Dir, p.ID+".md")
	require.NoError(t, os.WriteFile(path, []byte("another ticket"), 0o600))
	_, _, err := d.Apply("publish", p, nil)
	require.Error(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "another ticket", string(data))
	require.ErrorIs(t, ticket.CheckPeerTransfer(d.Dir, p.ID), ticket.ErrPeerTransfer)
	require.NoError(t, os.Remove(path))
	applyPeer(t, d, "publish", p, "completed")
}

func TestPeerStoreStatusResumesInterruptedWithdrawal(t *testing.T) {
	for _, stop := range []string{"reserving", "withdrawing", "markdown", "archived", "captured", "cleaned"} {
		t.Run(stop, func(t *testing.T) {
			s, _ := peerFixture(t)
			logs := filepath.Join(s.LogsDir, transferID)
			require.NoError(t, os.Mkdir(logs, 0o700))
			p := peerSnapshot(t, s, 1)
			x := &peerTxn{PeerStore: s, PeerPacket: p}
			require.NoError(t, x.open(true))
			require.NoError(t, x.prepare(true, nil))
			require.NoError(t, x.reserve(true))
			switch stop {
			case "reserving":
				require.NoError(t, x.save("reserving"))
			case "markdown":
				md := x.entries()[0]
				require.NoError(t, os.Rename(md.path, md.private))
			case "archived", "captured", "cleaned":
				require.NoError(t, x.capture())
				if stop != "archived" {
					require.NoError(t, x.save("captured"))
				}
				if stop == "cleaned" {
					require.NoError(t, x.cleanup())
				}
			}
			query := PeerPacket{ID: p.ID, Operation: p.Operation}
			if stop == "reserving" {
				applyPeer(t, s, "status", query, "unknown")
				require.FileExists(t, filepath.Join(s.Dir, p.ID+".md"))
				require.DirExists(t, logs)
				require.NoError(t, ticket.CheckPeerTransfer(s.Dir, p.ID))
				return
			}
			require.Equal(t, p, applyPeer(t, s, "status", query, "withdrawn"))
			require.ErrorIs(t, ticket.CheckPeerTransfer(s.Dir, p.ID), ticket.ErrPeerTransfer)
			require.DirExists(t, x.archivePath())
			require.NoDirExists(t, logs)
			for _, e := range x.entries() {
				require.NoFileExists(t, e.path)
				require.NoFileExists(t, e.private)
			}
		})
	}
}

func TestPeerStoreStatusResumesInterruptedPublication(t *testing.T) {
	for _, stop := range []string{"publishing", "reactions", "markdown", "published", "cleared", "aborting"} {
		t.Run(stop, func(t *testing.T) {
			s, d := peerFixture(t)
			p := peerSnapshot(t, s, 1)
			applyPeer(t, d, "stage", p, "staged")
			x := &peerTxn{PeerStore: d, PeerPacket: p}
			require.NoError(t, x.open(false))
			x.receipt = x.Operations[p.Operation]
			require.NoError(t, x.resume("status", p))
			query := PeerPacket{ID: p.ID, Operation: p.Operation}
			if stop == "aborting" {
				require.NoError(t, x.save("aborting"))
				applyPeer(t, d, "status", query, "aborted")
				require.NoError(t, ticket.CheckPeerTransfer(d.Dir, p.ID))
				require.NoFileExists(t, filepath.Join(d.Dir, p.ID+".md"))
				return
			}
			applyPeer(t, s, "withdraw", p, "withdrawn")
			require.NoError(t, x.save("publishing"))
			switch stop {
			case "reactions":
				r := x.entries()[0]
				require.NoError(t, ticket.PublishNew(r.private, r.data, 0o600))
				require.NoError(t, os.Link(r.private, r.path))
			case "markdown", "published", "cleared":
				require.NoError(t, x.publish())
				if stop != "markdown" {
					require.NoError(t, x.save("published"))
				}
				if stop == "cleared" {
					require.NoError(t, x.cleanup())
					require.NoError(t, ticket.ClearPeerTransfer(d.Dir, p.ID, p.Operation))
				}
			}
			require.Equal(t, p, applyPeer(t, d, "status", query, "completed"))
			require.NoError(t, ticket.CheckPeerTransfer(d.Dir, p.ID))
			for _, e := range x.entries() {
				data, err := os.ReadFile(e.path)
				require.NoError(t, err)
				require.Equal(t, e.data, data)
				require.NoFileExists(t, e.private)
			}
		})
	}
}

func TestPeerStoreRefusesUnsafePaths(t *testing.T) {
	for _, id := range []string{"../outside", ".kontora", "automations", "Plugins", "assistant", "bots", "companion", "attempts", "ticket-launches-v1"} {
		s, _ := peerFixture(t)
		_, _, err := s.Apply("snapshot", PeerPacket{ID: id}, nil)
		require.ErrorContains(t, err, "invalid peer transfer identity")
	}
	for _, kind := range []string{"markdown", "sidecar", "logs", "journal", "shared file"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := peerFixture(t)
			path := filepath.Join(s.Dir, transferID+".md")
			switch kind {
			case "sidecar":
				path = filepath.Join(s.Dir, transferID+".notes.json")
			case "logs":
				path = filepath.Join(s.LogsDir, transferID)
			case "journal":
				path = filepath.Join(s.LogsDir, peerDirectory)
			}
			if kind == "shared file" {
				require.NoError(t, os.Link(path, path+".shared"))
			} else {
				if kind == "markdown" || kind == "sidecar" {
					require.NoError(t, os.Remove(path))
				}
				require.NoError(t, os.Symlink(t.TempDir(), path))
			}
			_, _, err := s.Apply("snapshot", PeerPacket{ID: transferID}, nil)
			require.Error(t, err)
		})
	}
}

func TestPeerStoreRefusesChangedSourceAndOccupiedDestination(t *testing.T) {
	for _, kind := range []string{"markdown", "reactions", "late edit", "validation", "destination", "destination reactions", "destination logs", "late collision"} {
		t.Run(kind, func(t *testing.T) {
			s, d := peerFixture(t)
			p := peerSnapshot(t, s, 1)
			path := filepath.Join(s.Dir, p.ID+".md")
			dest := filepath.Join(d.Dir, p.ID+".md")
			var validate func(*ticket.Ticket) error
			switch kind {
			case "markdown":
				require.NoError(t, os.WriteFile(path, append(p.Markdown, '!'), 0o600))
			case "reactions":
				require.NoError(t, os.Remove(filepath.Join(s.Dir, p.ID+".notes.json")))
			case "late edit":
				validate = func(*ticket.Ticket) error { return os.WriteFile(path, append(p.Markdown, '!'), 0o600) }
			case "validation":
				validate = func(*ticket.Ticket) error { return errors.New("queued") }
			case "destination":
				require.NoError(t, os.WriteFile(dest, p.Markdown, 0o600))
			case "destination reactions":
				require.NoError(t, os.Symlink("missing", filepath.Join(d.Dir, p.ID+".notes.json")))
			case "destination logs":
				require.NoError(t, os.Mkdir(filepath.Join(d.LogsDir, p.ID), 0o700))
			case "late collision":
				validate = func(*ticket.Ticket) error { return os.WriteFile(dest, p.Markdown, 0o600) }
			}
			if strings.HasPrefix(kind, "destination") || kind == "late collision" {
				_, _, err := d.Apply("stage", p, validate)
				require.Error(t, err)
			} else {
				_, _, err := s.Apply("withdraw", p, validate)
				require.Error(t, err)
			}
			require.NoError(t, ticket.CheckPeerTransfer(s.Dir, p.ID))
			require.NoError(t, ticket.CheckPeerTransfer(d.Dir, p.ID))
			require.FileExists(t, path)
			applyPeer(t, s, "status", p, "unknown")
		})
	}
}
