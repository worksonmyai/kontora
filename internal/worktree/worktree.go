package worktree

import (
	"context"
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

// FindWorktreeForBranch returns Git's registered path for the branch, even if
// the directory is missing. Ownership checks also need stale registrations.
func FindWorktreeForBranch(repoPath, branch string) (string, error) {
	entry, err := findBranchCheckout(repoPath, branch)
	return entry.path, err
}

type branchCheckout struct {
	path, ref, lockReason string
	locked, prunable      bool
}

func findBranchCheckout(repoPath, branch string) (branchCheckout, error) {
	out, err := gitOutput(repoPath, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return branchCheckout{}, err
	}
	var entry, found branchCheckout
	for field := range strings.SplitSeq(out, "\x00") {
		key, value, _ := strings.Cut(field, " ")
		switch key {
		case "worktree":
			entry.path = value
		case "branch":
			entry.ref = value
		case "locked":
			entry.locked, entry.lockReason = true, value
		case "prunable":
			entry.prunable = true
		case "":
			if entry.path != "" && entry.ref == "refs/heads/"+branch {
				if found.path != "" {
					return branchCheckout{}, fmt.Errorf("%w: branch %s is checked out more than once", ErrRecoveryRequired, branch)
				}
				found = entry
			}
			entry = branchCheckout{}
		}
	}
	return found, nil
}

// CheckBranch verifies that path is the root of a checkout of branch in repo.
func CheckBranch(repo, path, branch string) error {
	return checkCheckout(repo, path, "refs/heads/"+branch)
}

func checkCheckout(repo, path, ref string) error {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%w: checkout directory %s is missing or inaccessible", ErrRecoveryRequired, path)
	}
	root, err := gitOutput(path, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("%w: checking checkout root at %s: %v", ErrRecoveryRequired, path, err)
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !os.SameFile(info, rootInfo) {
		return fmt.Errorf("%w: %s is not the root of a worktree", ErrRecoveryRequired, path)
	}
	common, err := CommonDir(repo)
	if err != nil {
		return err
	}
	actual, err := CommonDir(path)
	if err != nil || actual != common {
		return fmt.Errorf("%w: checkout %s does not belong to %s", ErrRecoveryRequired, path, repo)
	}
	head, err := gitOutput(path, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || !strings.HasPrefix(head, "refs/heads/") {
		return fmt.Errorf("%w: checkout %s does not have an attached branch", ErrRecoveryRequired, path)
	}
	if ref != "" && head != ref {
		return fmt.Errorf("%w: checkout %s is on %s, expected %s", ErrRecoveryRequired, path, head, ref)
	}
	return nil
}

// CheckInterruptedCheckout verifies an interrupted add did not leave a partial
// checkout. Do not reset a workspace that may now contain local work.
func CheckInterruptedCheckout(path string) error {
	if err := requireNoOperation(path); err != nil {
		return err
	}
	return requireClean(path)
}

// CreateOpts describes the worktree to create.
type CreateOpts struct {
	RepoPath string
	RepoName string
	TaskID   string
	Branch   string
	// Base names the branch the work branch starts from. Empty means the
	// repository's default branch. For a pull request, Base must name its
	// target branch. The checkout starts from the PR head instead.
	Base        string
	PullRequest *PullRequestCheckout
	// ExistingBranch starts the checkout on Branch as saved by a git_branch
	// input. Base names the origin branch it merges from.
	ExistingBranch *BranchCheckout
	// Handover names another ticket's checkout of Branch that a pull request
	// or branch checkout may move to its own path instead of adding one.
	Handover *Handover
	// BeforeAdd records preparation for a new checkout before Git can register it.
	// It is not called when reusing an existing checkout.
	BeforeAdd func(path string) error
}

func (m *Manager) Create(opts CreateOpts) (string, bool, error) {
	return m.CreateContext(context.Background(), opts)
}

func (m *Manager) CreateContext(ctx context.Context, opts CreateOpts) (wtPath string, created bool, err error) {
	if opts.PullRequest != nil && opts.ExistingBranch != nil {
		return "", false, fmt.Errorf("a checkout can follow a pull request or a branch input, not both")
	}
	if opts.PullRequest != nil || opts.ExistingBranch != nil {
		if err := ValidatePullRequestBranches(opts.Branch, opts.Base); err != nil {
			return "", false, err
		}
	} else if opts.Handover != nil {
		return "", false, fmt.Errorf("only a pull request or branch checkout can take over another checkout")
	}
	if opts.ExistingBranch != nil && (opts.ExistingBranch.Base != opts.Base || strings.EqualFold(opts.Branch, "main") || strings.EqualFold(opts.Branch, "master")) {
		return "", false, fmt.Errorf("branch input %q cannot start a ticket checkout on base %q", opts.Branch, opts.Base)
	}
	err = withBranchOwnership(opts.RepoPath, func(leasePath string, leases map[string]BranchOwnership) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := refuseOwned(opts.RepoPath, leases, opts.Branch, m.Path(opts.RepoName, opts.TaskID)); err != nil {
			return err
		}
		if err := checkWorktreeOwnership(opts.RepoPath, m.Path(opts.RepoName, opts.TaskID), leases); err != nil {
			return err
		}
		if opts.Handover != nil {
			if err := checkWorktreeOwnership(opts.RepoPath, opts.Handover.From.Path, leases); err != nil {
				return err
			}
		}
		var createErr error
		common := filepath.Dir(filepath.Dir(leasePath))
		switch {
		case opts.PullRequest != nil:
			wtPath, created, createErr = m.createPullRequest(ctx, opts, common)
		case opts.ExistingBranch != nil:
			wtPath, created, createErr = m.createExistingBranch(ctx, opts, common)
		default:
			wtPath, created, createErr = m.create(opts, leases)
			return createErr
		}
		if createErr != nil {
			return createErr
		}
		return markInputCheckout(wtPath)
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
	existing, err := findBranchCheckout(opts.RepoPath, opts.Branch)
	if err != nil {
		return "", false, fmt.Errorf("finding existing worktree: %w", err)
	}
	if existing.path != "" {
		if err := checkWorktreeOwnership(opts.RepoPath, existing.path, leases); err != nil {
			return "", false, err
		}
		if existing.prunable {
			// Git cannot tell a deleted worktree from a moved one. Dropping
			// this registration could discard its index and reflog.
			return "", false, fmt.Errorf("%w: Git reports checkout %s as prunable; repair or remove its registration before retrying", ErrRecoveryRequired, existing.path)
		}
		if existing.lockReason == "initializing" {
			return "", false, fmt.Errorf("%w: Git checkout %s is still marked initializing", ErrRecoveryRequired, existing.path)
		}
		if err := m.refuseOtherInputCheckout(opts, existing.path); err != nil {
			return "", false, err
		}
		if err := CheckBranch(opts.RepoPath, existing.path, opts.Branch); err != nil {
			return "", false, err
		}
		return existing.path, false, nil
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

	if opts.BeforeAdd != nil {
		if err := opts.BeforeAdd(wtPath); err != nil {
			return "", false, err
		}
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
	if err := CheckBranch(opts.RepoPath, wtPath, opts.Branch); err != nil {
		return "", false, err
	}

	return wtPath, true, nil
}

// ResolveBase returns the ref to branch from. An empty base falls back to the
// repository's default branch. A non-empty base must name a branch: it is
// looked up as a local branch first, then as a remote-tracking branch, so
// "develop" and "origin/develop" both work while tags, raw SHAs, and revisions
// like "HEAD~1" do not. ResolveBase does not fetch from remotes.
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
// changes or local files (including ignored files).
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
		_, err = m.removeAt(repoPath, wtPath, "refs/heads/"+branch)
		return err
	})
}

type Checkout struct {
	Repository string
	Path       string
	Branch     string
}

// ErrOwnershipBusy means another operation holds the Git ownership lock.
var ErrOwnershipBusy = errors.New("git ownership lock busy; keeping worktree")

// TryRemoveCheckout checks the full expected identity and removes only that
// checkout, under the same ownership lock. Do not wait: callers can hold the
// daemon admission mutex, and Git worktree add can run a hook that needs it.
func (m *Manager) TryRemoveCheckout(repoPath string, expected Checkout) (bool, error) {
	if expected.Branch == "" || !filepath.IsAbs(expected.Path) || !filepath.IsAbs(expected.Repository) {
		return false, fmt.Errorf("%w: incomplete checkout identity", ErrRecoveryRequired)
	}
	var removed bool
	err := tryBranchOwnership(repoPath, func(leasePath string, leases map[string]BranchOwnership) error {
		if filepath.Dir(filepath.Dir(leasePath)) != expected.Repository {
			return fmt.Errorf("%w: ticket checkout repository changed", ErrRecoveryRequired)
		}
		entry, err := findBranchCheckout(repoPath, expected.Branch)
		if err != nil {
			return err
		}
		if entry.path == "" {
			if _, err := os.Lstat(expected.Path); errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("%w: %s is no longer registered on %s", ErrRecoveryRequired, expected.Path, expected.Branch)
		}
		path, err := resolvedPath(entry.path)
		if err != nil {
			return err
		}
		if path != expected.Path {
			return fmt.Errorf("%w: branch %s is registered at %s, expected %s", ErrRecoveryRequired, expected.Branch, path, expected.Path)
		}
		if entry.prunable || entry.lockReason == "initializing" {
			return fmt.Errorf("%w: checkout %s is incomplete or prunable", ErrRecoveryRequired, path)
		}
		if err := refuseOwned(repoPath, leases, expected.Branch, path); err != nil {
			return err
		}
		if err := checkWorktreeOwnership(repoPath, path, leases); err != nil {
			return err
		}
		removed, err = m.removeAt(repoPath, path, "refs/heads/"+expected.Branch)
		return err
	})
	return removed, err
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
		removed, err = m.removeAt(repoPath, wtPath, "")
		return err
	})
	return removed, err
}

func (m *Manager) removeAt(repoPath, wtPath, ref string) (bool, error) {
	if err := checkCheckout(repoPath, wtPath, ref); err != nil {
		return false, err
	}
	if err := requireNoOperation(wtPath); err != nil {
		return false, err
	}
	if err := requireClean(wtPath); err != nil {
		return false, err
	}

	// Narrow the window for plain Git clients that do not honor our flock.
	if ref != "" {
		head, err := gitOutput(wtPath, "symbolic-ref", "--quiet", "HEAD")
		if err != nil || head != ref {
			return false, fmt.Errorf("%w: checkout %s no longer has HEAD at %s", ErrRecoveryRequired, wtPath, ref)
		}
	}
	keepRef, _ := baseKeepRef(wtPath)
	cmd := exec.Command("git", "-c", "core.fsmonitor=false", "worktree", "remove", "--", wtPath)
	cmd.Dir = repoPath
	if out, err := cmd.CombinedOutput(); err != nil {
		if isAlreadyGone(string(out)) {
			return false, nil
		}
		return false, fmt.Errorf("git worktree remove: %s: %w", strings.TrimSpace(string(out)), err)
	}
	if keepRef != "" {
		// A leftover ref only keeps an old base commit reachable.
		_, _ = gitOutput(repoPath, "update-ref", "--no-deref", "-d", keepRef)
	}

	return true, nil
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
