package worktree

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type Manager struct {
	worktreesDir string
}

func New(worktreesDir string) *Manager {
	return &Manager{
		worktreesDir: worktreesDir,
	}
}

func BranchName(prefix, taskID string) string {
	return prefix + "/" + taskID
}

const slugMaxLength = 48

var slugStopwords = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "be": {}, "for": {}, "from": {},
	"in": {}, "into": {}, "is": {}, "it": {}, "its": {}, "of": {}, "on": {},
	"or": {}, "that": {}, "the": {}, "this": {}, "to": {}, "via": {}, "when": {},
	"with": {},
}

// Slug converts a ticket title to a branch-safe segment.
func Slug(s string) string {
	line := firstNonEmptyLine(s)
	if line == "" {
		return ""
	}

	tokens := strings.Fields(stripLeadingTags(line))
	parts := slugParts(tokens, true)
	if len(parts) == 0 {
		parts = slugParts(tokens, false)
	}

	slug := strings.Join(parts, "-")
	if len(slug) <= slugMaxLength {
		return slug
	}
	if slug[slugMaxLength] == '-' {
		return slug[:slugMaxLength]
	}
	if cut := strings.LastIndexByte(slug[:slugMaxLength], '-'); cut >= 0 {
		return slug[:cut]
	}
	return slug[:slugMaxLength]
}

func firstNonEmptyLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

func stripLeadingTags(s string) string {
	for {
		s = strings.TrimSpace(s)
		if !strings.HasPrefix(s, "[") {
			return s
		}
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return s
		}
		s = s[end+1:]
	}
}

func slugParts(tokens []string, filterStopwords bool) []string {
	parts := make([]string, 0, len(tokens))
	for _, token := range tokens {
		if filterStopwords {
			if _, ok := slugStopwords[slugTokenCore(token)]; ok {
				continue
			}
		}
		if part := normalizeSlugToken(token); part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

func slugTokenCore(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func normalizeSlugToken(s string) string {
	var b strings.Builder
	separator := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			if separator && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			separator = false
		case r == '\'' || r == '’':
			// Apostrophes join the text on either side.
		default:
			separator = b.Len() > 0
		}
	}
	return b.String()
}

func (m *Manager) Path(repoName, taskID string) string {
	return filepath.Join(m.worktreesDir, repoName, taskID)
}

// FindWorktreeForBranch returns the path of the worktree checked out on the
// given branch in repoPath, or "" if none exists. Parses `git worktree list --porcelain`.
func FindWorktreeForBranch(repoPath, branch string) (string, error) {
	cmd := exec.Command("git", "worktree", "list", "--porcelain")
	cmd.Dir = repoPath
	out, err := cmd.CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return "", fmt.Errorf("git worktree list: %s: %w", msg, err)
		}
		return "", fmt.Errorf("git worktree list: %w", err)
	}

	wantRef := "refs/heads/" + branch

	var curPath string
	var detached bool
	var curBranch string

	reset := func() {
		curPath = ""
		detached = false
		curBranch = ""
	}

	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if curPath != "" && !detached && curBranch == wantRef {
				return curPath, nil
			}
			reset()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			curPath = strings.TrimPrefix(line, "worktree ")
		case line == "detached":
			detached = true
		case strings.HasPrefix(line, "branch "):
			curBranch = strings.TrimPrefix(line, "branch ")
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("scanning worktree list: %w", err)
	}
	// Handle the final stanza if the output didn't end with a blank line.
	if curPath != "" && !detached && curBranch == wantRef {
		return curPath, nil
	}
	return "", nil
}

// CreateOpts describes the worktree to create.
type CreateOpts struct {
	RepoPath string
	RepoName string
	TaskID   string
	Branch   string
	// Base names the branch the work branch starts from. Empty means the
	// repository's default branch. It is read only when the worktree is first
	// created; an existing worktree for Branch is reused as-is.
	Base string
}

func (m *Manager) Create(opts CreateOpts) (wtPath string, created bool, err error) {
	err = withBranchOwnership(opts.RepoPath, func(_ string, leases map[string]BranchOwnership) error {
		if err := refuseOwned(opts.RepoPath, leases, opts.Branch, m.Path(opts.RepoName, opts.TaskID)); err != nil {
			return err
		}
		if err := checkWorktreeOwnership(opts.RepoPath, m.Path(opts.RepoName, opts.TaskID), leases); err != nil {
			return err
		}
		var createErr error
		wtPath, created, createErr = m.create(opts, leases)
		return createErr
	})
	return wtPath, created, err
}

func (m *Manager) create(opts CreateOpts, leases map[string]BranchOwnership) (wtPath string, created bool, err error) {
	// Reject a base that names the work branch before anything else. Behind the
	// reuse short-circuit below, the collision would be silent: `git worktree
	// add -b develop <path> develop` fails with "a branch named 'develop'
	// already exists", the recovery path further down reads that as "reuse the
	// branch", and the agent commits straight onto the base.
	if opts.Base != "" && strings.TrimSpace(opts.Base) == opts.Branch {
		return "", false, fmt.Errorf("base branch %q is the ticket's own work branch", opts.Branch)
	}

	// Ask git, not the filesystem, whether a worktree for this branch already
	// exists. This handles old-layout worktrees, user-created worktrees in
	// arbitrary locations, and idempotent re-entry for this ticket.
	if existing, err := FindWorktreeForBranch(opts.RepoPath, opts.Branch); err != nil {
		return "", false, fmt.Errorf("finding existing worktree: %w", err)
	} else if existing != "" {
		if err := checkWorktreeOwnership(opts.RepoPath, existing, leases); err != nil {
			return "", false, err
		}
		return existing, false, nil
	}

	wtPath = m.Path(opts.RepoName, opts.TaskID)

	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		return "", false, fmt.Errorf("creating worktree parent dir: %w", err)
	}

	// Resolve symlinks in the parent directory so the path we hand to git
	// matches what `git worktree list --porcelain` will later report for this
	// branch. Without this, macOS /tmp -> /private/tmp diverges and callers
	// like plannotator can't use FindWorktreeForBranch to round-trip the path.
	resolved, err := filepath.EvalSymlinks(filepath.Dir(wtPath))
	if err != nil {
		return "", false, fmt.Errorf("resolving worktree parent symlinks: %w", err)
	}
	wtPath = filepath.Join(resolved, filepath.Base(wtPath))

	base, err := ResolveBase(opts.RepoPath, opts.Base)
	if err != nil {
		return "", false, err
	}

	cmd := exec.Command("git", "worktree", "add", "-b", opts.Branch, wtPath, base)
	cmd.Dir = opts.RepoPath
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if !strings.Contains(msg, "already exists") {
			return "", false, fmt.Errorf("git worktree add: %s: %w", msg, err)
		}
		// Branch exists but worktree directory is gone (e.g. after crash or manual removal).
		// Reuse the existing branch.
		cmd = exec.Command("git", "worktree", "add", wtPath, opts.Branch)
		cmd.Dir = opts.RepoPath
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", false, fmt.Errorf("git worktree add (existing branch): %s: %w", strings.TrimSpace(string(out)), err)
		}
	}

	return wtPath, true, nil
}

// ResolveBase returns the ref to branch from. An empty base falls back to the
// repository's default branch. A non-empty base must name a branch: it is
// looked up as a local branch first, then as a remote-tracking branch, so
// "develop" and "origin/develop" both work while tags, raw SHAs, and revisions
// like "HEAD~1" do not. Kontora never fetches, so a branch that exists only on
// the remote does not resolve.
func ResolveBase(repoPath, base string) (string, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		branch, err := DetectDefaultBranch(repoPath)
		if err != nil {
			return "", fmt.Errorf("detecting default branch: %w", err)
		}
		return branch, nil
	}
	for _, ns := range []string{"refs/heads/", "refs/remotes/"} {
		cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", ns+base)
		cmd.Dir = repoPath
		if err := cmd.Run(); err == nil {
			return ns + base, nil
		}
	}
	return "", fmt.Errorf("base branch %q not found in %s (looked for a local or remote-tracking branch)", base, repoPath)
}

// DetectDefaultBranch determines the default branch for a git repository.
// It first checks the symbolic ref of origin/HEAD, then falls back to
// whatever branch HEAD points to (covers local repos with no remote).
func DetectDefaultBranch(repoPath string) (string, error) {
	// Try origin/HEAD first (works when a remote is configured).
	cmd := exec.Command("git", "symbolic-ref", "refs/remotes/origin/HEAD")
	cmd.Dir = repoPath
	if out, err := cmd.Output(); err == nil {
		ref := strings.TrimSpace(string(out))
		// ref looks like "refs/remotes/origin/main"
		if _, branch, ok := strings.Cut(ref, "refs/remotes/origin/"); ok && branch != "" {
			return branch, nil
		}
	}

	// Fall back to whatever branch HEAD points to (covers local repos with no remote).
	cmd = exec.Command("git", "symbolic-ref", "--short", "HEAD")
	cmd.Dir = repoPath
	out, err := cmd.CombinedOutput()
	if err == nil {
		if branch := strings.TrimSpace(string(out)); branch != "" {
			return branch, nil
		}
	}

	return "", fmt.Errorf("could not detect default branch in %s (no origin/HEAD ref, HEAD fallback failed: %s: %w)", repoPath, strings.TrimSpace(string(out)), err)
}

// ErrDirtyWorktree is returned when attempting to remove a worktree that has
// uncommitted changes (modified, staged, or untracked files).
var ErrDirtyWorktree = fmt.Errorf("worktree has uncommitted changes")

// Remove discovers the worktree for the given branch via git and removes it.
// No-op when no worktree holds the branch. Returns ErrDirtyWorktree when the
// discovered worktree has uncommitted changes.
func (m *Manager) Remove(repoPath, branch string) error {
	return withBranchOwnership(repoPath, func(_ string, leases map[string]BranchOwnership) error {
		if err := refuseOwned(repoPath, leases, branch, ""); err != nil {
			return err
		}
		wtPath, err := FindWorktreeForBranch(repoPath, branch)
		if err != nil {
			return fmt.Errorf("finding worktree for branch: %w", err)
		}
		if wtPath == "" {
			return nil
		}
		if err := checkWorktreeOwnership(repoPath, wtPath, leases); err != nil {
			return err
		}
		_, err = m.removeAt(repoPath, wtPath)
		return err
	})
}

// RemoveAt removes the worktree at wtPath directly, skipping branch discovery.
// Use this in hot cleanup paths where the caller already knows the worktree
// path. No-op when wtPath is empty. Returns ErrDirtyWorktree when the worktree
// has uncommitted changes.
func (m *Manager) RemoveAt(repoPath, wtPath string) error {
	_, err := m.RemoveAtResult(repoPath, wtPath)
	return err
}

// RemoveAtResult distinguishes an actual removal from a successful no-op.
func (m *Manager) RemoveAtResult(repoPath, wtPath string) (bool, error) {
	if wtPath == "" {
		return false, nil
	}
	var removed bool
	err := withBranchOwnership(repoPath, func(_ string, leases map[string]BranchOwnership) error {
		if err := checkWorktreeOwnership(repoPath, wtPath, leases); err != nil {
			return err
		}
		var err error
		removed, err = m.removeAt(repoPath, wtPath)
		return err
	})
	return removed, err
}

func (m *Manager) removeAt(repoPath, wtPath string) (bool, error) {
	if dirty, err := isDirty(wtPath); err != nil {
		return false, fmt.Errorf("checking worktree status: %w", err)
	} else if dirty {
		return false, ErrDirtyWorktree
	}

	cmd := exec.Command("git", "worktree", "remove", wtPath)
	cmd.Dir = repoPath
	if out, err := cmd.CombinedOutput(); err != nil {
		if isAlreadyGone(string(out)) {
			return false, nil
		}
		return false, fmt.Errorf("git worktree remove: %s: %w", strings.TrimSpace(string(out)), err)
	}

	return true, nil
}

// isDirty returns true if the worktree has any modified, staged, or untracked files.
func isDirty(wtPath string) (bool, error) {
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = wtPath
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("git status: %w", err)
	}
	return len(strings.TrimSpace(string(out))) > 0, nil
}

// UnmergedBranchTip returns the tip commit of the local branch when HEAD in dir
// does not contain it. It returns "" when the branch does not exist or HEAD
// already contains its tip.
func UnmergedBranchTip(dir, branch string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		if exitCode(err) == 1 {
			return "", nil
		}
		return "", fmt.Errorf("git rev-parse %s: %w", branch, err)
	}
	tip := strings.TrimSpace(string(out))

	cmd = exec.Command("git", "merge-base", "--is-ancestor", tip, "HEAD")
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		if exitCode(err) == 1 {
			return tip, nil
		}
		return "", fmt.Errorf("git merge-base %s HEAD: %w", branch, err)
	}
	return "", nil
}

func exitCode(err error) int {
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	return -1
}

func isAlreadyGone(output string) bool {
	return strings.Contains(output, "not found") ||
		strings.Contains(output, "not a valid") ||
		strings.Contains(output, "is not a working tree")
}
