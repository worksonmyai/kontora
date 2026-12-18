package worktree

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Handover lets a pull request or branch checkout take over another ticket's
// checkout of the same branch instead of adding one. Git moves that checkout
// to the new ticket's path, so ignored files such as installed dependencies
// stay.
type Handover struct {
	From Checkout
	// AfterMove runs under the ownership lock once Git has moved the checkout
	// to path.
	AfterMove func(path string) error
}

// CheckHandover explains why the checkout from cannot move to another ticket.
// Git must register it for its branch at that path, it must not be locked, no
// merge or rebase may be in progress, and it must have no tracked or untracked
// changes. Ignored files do not count.
func CheckHandover(repo string, from Checkout) error {
	entry, err := findBranchCheckout(repo, from.Branch)
	if err != nil {
		return err
	}
	if !registeredAt(entry, from.Path) {
		return fmt.Errorf("branch %s is no longer checked out at %s", from.Branch, from.Path)
	}
	common, err := CommonDir(repo)
	if err != nil {
		return err
	}
	if common != from.Repository {
		return fmt.Errorf("checkout %s belongs to another repository", from.Path)
	}
	if entry.locked || entry.prunable {
		return fmt.Errorf("checkout %s is locked or prunable", from.Path)
	}
	if err := checkCheckout(repo, from.Path, branchRef(from.Branch)); err != nil {
		return err
	}
	if err := requireNoOperation(from.Path); err != nil {
		return err
	}
	if err := requireNoLocalChanges(from.Path); errors.Is(err, ErrDirtyWorktree) {
		return fmt.Errorf("checkout %s has uncommitted changes or untracked files", from.Path)
	} else if err != nil {
		return err
	}
	return nil
}

func registeredAt(entry branchCheckout, path string) bool {
	if entry.path == "" {
		return false
	}
	resolved, err := resolvedPath(entry.path)
	return err == nil && resolved == path
}

// moveManagedCheckout moves the checkout named by opts.Handover to path. It
// never moves a ref.
func moveManagedCheckout(opts CreateOpts, path, local string, verify func(string) error) (string, bool, error) {
	from := opts.Handover.From
	if err := CheckHandover(opts.RepoPath, from); err != nil {
		// Nothing about this ticket needs recovery, so do not wrap the cause.
		return "", false, fmt.Errorf("cannot take over checkout %s: %v", from.Path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", false, err
	}
	// Not cancellable: a move killed halfway can leave Git's registration at
	// the old path.
	cmd := exec.Command("git", "-c", "core.fsmonitor=false", "worktree", "move", "--", from.Path, path)
	cmd.Dir = opts.RepoPath
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", false, fmt.Errorf("git worktree move: %s: %w", strings.TrimSpace(string(out)), err)
	}
	if err := checkExactWorkspace(opts.RepoPath, branchRef(opts.Branch), path, local, false); err != nil {
		return "", false, err
	}
	if opts.Handover.AfterMove != nil {
		if err := opts.Handover.AfterMove(path); err != nil {
			return "", false, err
		}
	}
	if verify != nil {
		if err := verify(path); err != nil {
			return "", false, err
		}
	}
	return path, true, nil
}
