package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/worksonmyai/kontora/internal/ticket"
)

// Two consecutive dots keep the journal outside the ticket ID namespace.
const peerDirectory = ".kontora-peer-transfers..v1"

func (x *peerTxn) open(create bool) error {
	board, err := transferIdentity(x.Dir)
	if err != nil {
		return err
	}
	x.Dir = board
	if create {
		if err := os.MkdirAll(x.LogsDir, 0o700); err != nil {
			return err
		}
	}
	logs, err := transferIdentity(x.LogsDir)
	if !create && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	x.LogsDir = logs
	if strings.EqualFold(board, logs) || strings.HasPrefix(strings.ToLower(board)+"/", strings.ToLower(x.logPath())+"/") {
		return errors.New("ticket logs overlap the ticket board")
	}
	x.root = filepath.Join(logs, peerDirectory, digest([]byte(board)))
	for _, dir := range []string{filepath.Dir(x.root), x.root} {
		st, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			if !create {
				return nil
			}
			if err := makePrivateDirectory(dir); err != nil {
				return err
			}
			st, err = os.Lstat(dir)
		}
		if err != nil {
			return err
		}
		if !st.IsDir() || st.Mode().Perm()&0o077 != 0 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
			return fmt.Errorf("unsafe peer transfer directory %s", dir)
		}
	}
	data, info, err := readTransferFile(filepath.Join(x.root, "journal.json"), true)
	if err != nil {
		return err
	}
	if info == nil {
		x.Current = make(map[string]string)
		x.Operations = make(map[string]*peerReceipt)
		return nil
	}
	if json.Unmarshal(data, &x.peerJournal) != nil || x.Current == nil || x.Operations == nil {
		return errors.New("invalid peer transfer journal")
	}
	return nil
}

func (x *peerTxn) packetPath() string  { return filepath.Join(x.root, x.Operation+".json") }
func (x *peerTxn) logPath() string     { return filepath.Join(x.LogsDir, x.ID) }
func (x *peerTxn) archivePath() string { return filepath.Join(x.root, x.Operation+".logs") }

func (x *peerTxn) save(state string) error {
	x.receipt.State = state
	data, err := json.Marshal(x.peerJournal)
	if err != nil {
		return err
	}
	return writePeerFile(filepath.Join(x.root, "journal.json"), data)
}

func writePeerFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".peer-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncTransferDirs(dir)
}

// SetPeerTransfer replaces the existing marker. Check the operation as well
// as the journal before replacing it, in case the daemon changed logs_dir.
func (x *peerTxn) checkMarker(operation string) error {
	if !errors.Is(ticket.CheckPeerTransfer(x.Dir, x.ID), ticket.ErrPeerTransfer) {
		return errors.New("missing or invalid peer transfer marker")
	}
	data, _, err := readTransferFile(filepath.Join(x.Dir, ".kontora-peer-admission", x.ID), false)
	if err != nil {
		return err
	}
	if string(data) != operation {
		return errors.New("another transfer owns the admission marker")
	}
	return nil
}

// A user can edit the board outside the daemon while it validates a preview.
func (x *peerTxn) preflight() error {
	for _, e := range x.entries() {
		if err := requireAbsent(e.private); err != nil {
			return err
		}
	}
	if !x.receipt.Source {
		return x.checkVacant()
	}
	if err := requireAbsent(x.archivePath()); err != nil {
		return err
	}
	if x.LogInode != 0 {
		root, err := os.Stat(x.root)
		if err != nil {
			return err
		}
		logs, err := os.Lstat(x.logPath())
		if err != nil {
			return err
		}
		if logs.Sys().(*syscall.Stat_t).Dev != root.Sys().(*syscall.Stat_t).Dev {
			return errors.New("cannot archive ticket logs across filesystems")
		}
	}
	fresh := *x
	if err := fresh.snapshot(); err != nil {
		return err
	}
	if fresh.Revision != x.Revision || fresh.LogInode != x.LogInode {
		return errors.New("source ticket changed during validation")
	}
	return nil
}

func (x *peerTxn) checkVacant() error {
	for _, path := range []string{filepath.Join(x.Dir, x.ID+".md"), filepath.Join(x.Dir, x.ID+".notes.json"), x.logPath()} {
		if err := requireAbsent(path); err != nil {
			return err
		}
	}
	return nil
}

func (x *peerTxn) snapshot() error {
	for _, file := range []struct {
		suffix string
		data   *[]byte
	}{{".md", &x.Markdown}, {".notes.json", &x.Reactions}} {
		path := filepath.Join(x.Dir, x.ID+file.suffix)
		data, st, err := readTransferFile(path, file.suffix != ".md")
		if err != nil {
			return err
		}
		if st != nil && st.Sys().(*syscall.Stat_t).Nlink != 1 {
			return fmt.Errorf("shared ticket file %s", path)
		}
		*file.data = data
	}
	x.Revision = revisionOf(x.Markdown, x.Reactions, x.Reactions != nil)
	ino, err := peerLogInode(x.logPath())
	if err != nil {
		return err
	}
	x.LogInode = ino
	return nil
}

func peerLogInode(path string) (uint64, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !st.IsDir() {
		return 0, fmt.Errorf("unsafe ticket log directory %s", path)
	}
	return st.Sys().(*syscall.Stat_t).Ino, nil
}

func (x *peerTxn) archiveLogs() error {
	path, archive := x.logPath(), x.archivePath()
	ino, err := peerLogInode(archive)
	if err != nil {
		return err
	}
	if ino == 0 && x.LogInode != 0 {
		before, err := peerLogInode(path)
		if err != nil {
			return err
		}
		if before != x.LogInode {
			return errors.New("ticket log directory changed during transfer")
		}
		if err := os.Rename(path, archive); err != nil {
			return err
		}
		ino, err = peerLogInode(archive)
		if err != nil {
			return err
		}
	}
	if ino != x.LogInode {
		return errors.New("ticket log archive collision")
	}
	if err := requireAbsent(path); err != nil {
		return err
	}
	return syncTransferDirs(x.root, x.LogsDir)
}

type peerEntry struct {
	path, private string
	data          []byte
}

// Capture and publication need atomic filesystem operations on the board.
// The private journal and log archive may be on a different volume.
func (x *peerTxn) entries() []peerEntry {
	entry := func(suffix string, data []byte) peerEntry {
		return peerEntry{filepath.Join(x.Dir, x.ID+suffix), filepath.Join(x.Dir, ".kontora-peer-"+x.Operation+suffix+".tmp"), data}
	}
	notes := entry(".notes.json", x.Reactions)
	if x.receipt.Source {
		return []peerEntry{entry(".md", x.Markdown), notes}
	}
	return []peerEntry{notes, entry(".md", x.Normalized)}
}

func (x *peerTxn) capture() error {
	for _, e := range x.entries() {
		if e.data == nil {
			if err := requireAbsent(e.path); err != nil {
				return err
			}
			continue
		}
		_, st, err := readTransferFile(e.private, true)
		if err != nil {
			return err
		}
		if st == nil {
			if err := verifyTransferHash(e.path, digest(e.data)); err != nil {
				return err
			}
			if err := os.Rename(e.path, e.private); err != nil {
				return err
			}
		}
		if err := verifyTransferHash(e.private, digest(e.data)); err != nil {
			return err
		}
	}
	if err := syncTransferDirs(x.Dir); err != nil {
		return err
	}
	if err := x.archiveLogs(); err != nil {
		return err
	}
	return x.checkVacant()
}

func (x *peerTxn) publish() error {
	if err := requireAbsent(x.logPath()); err != nil {
		return err
	}
	for _, e := range x.entries() {
		if e.data == nil {
			if err := requireAbsent(e.path); err != nil {
				return err
			}
			continue
		}
		_, st, err := readTransferFile(e.private, true)
		if err != nil {
			return err
		}
		if st == nil {
			if err := ticket.PublishNew(e.private, e.data, 0o600); err != nil {
				return err
			}
		}
		if err := publishTransferEntry(e.private, e.path, digest(e.data)); err != nil {
			return err
		}
		if err := syncTransferDirs(x.Dir); err != nil {
			return err
		}
	}
	return nil
}

func (x *peerTxn) cleanup() error {
	if x.receipt.Source {
		if err := x.checkVacant(); err != nil {
			return err
		}
	} else if ticket.CheckPeerTransfer(x.Dir, x.ID) != nil {
		if err := x.checkMarker(x.Operation); err != nil {
			return err
		}
		if err := requireAbsent(x.logPath()); err != nil {
			return err
		}
		for _, e := range x.entries() {
			if e.data == nil {
				if err := requireAbsent(e.path); err != nil {
					return err
				}
			} else if err := verifyTransferHash(e.path, digest(e.data)); err != nil {
				return err
			}
		}
	}
	for _, e := range x.entries() {
		if e.data == nil {
			continue
		}
		if err := verifyTransferHash(e.private, digest(e.data)); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := os.Remove(e.private); err != nil {
			return err
		}
	}
	return syncTransferDirs(x.Dir)
}
