package worktree

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// Branch lookup statuses. "found" is the only status that can be saved.
const (
	BranchFound    = "found"
	BranchInvalid  = "invalid"
	BranchUnsafe   = "unsafe"
	BranchMissing  = "missing"
	BranchBehind   = "behind"
	BranchDiverged = "diverged"
	BranchOccupied = "occupied"
	BranchNetwork  = "network"
	// BranchUnknown means the checkout lacks origin's commit, so the lookup
	// cannot compare it with the local branch without fetching.
	BranchUnknown = "unknown"
)

// BranchLookup describes an existing branch and the origin base it merges from.
// SHA is the commit a ticket checkout starts from.
type BranchLookup struct {
	Branch    string
	Source    string // "local" or "origin"
	SHA       string
	OriginSHA string
	Base      string
	BaseSHA   string
}

// BranchLookupError explains why a branch cannot start a ticket checkout.
type BranchLookupError struct {
	Status  string
	Message string
}

func (e *BranchLookupError) Error() string { return e.Message }

func branchLookupFailure(status, format string, args ...any) error {
	return &BranchLookupError{Status: status, Message: fmt.Sprintf(format, args...)}
}

// ValidateBranchName accepts a plain branch name that Git can store under refs/heads.
func ValidateBranchName(branch string) error {
	if branch == "" || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "refs/") || strings.EqualFold(branch, "HEAD") ||
		strings.TrimSpace(branch) != branch {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	return validRef(branchRef(branch))
}

// LookupBranch resolves the local and origin heads of branch without checking
// it out or fetching. An empty base means the current default branch of
// origin. The base must exist on origin. Local-only branches are valid; a
// local branch that is behind or diverged from origin is not, and one whose
// relation to origin needs objects the checkout lacks is unknown. own is the checkout recorded for
// the ticket whose input is edited; it does not make the branch occupied.
func LookupBranch(ctx context.Context, repo, branch, base string, own *Checkout) (BranchLookup, error) {
	if err := ValidateBranchName(branch); err != nil {
		return BranchLookup{}, branchLookupFailure(BranchInvalid, "%q is not a valid branch name.", branch)
	}
	if base != "" {
		if err := ValidateBranchName(base); err != nil {
			return BranchLookup{}, branchLookupFailure(BranchInvalid, "%q is not a valid base branch name.", base)
		}
	}
	if strings.EqualFold(branch, "main") || strings.EqualFold(branch, "master") {
		return BranchLookup{}, branchLookupFailure(BranchUnsafe, "Kontora does not start ticket work on %s. Choose a work branch.", branch)
	}
	root, err := pullRequestGit(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return BranchLookup{}, branchLookupFailure(BranchInvalid, "The project path is not the root of a Git checkout.")
	}
	if resolved, err := resolvedPath(repo); err != nil || resolved != root {
		return BranchLookup{}, branchLookupFailure(BranchInvalid, "The project path is not the root of a Git checkout.")
	}
	remote, err := readOriginBranches(ctx, repo, branch, base)
	if err != nil {
		return BranchLookup{}, err
	}
	if base == "" {
		base = remote.defaultBranch
	}
	if strings.EqualFold(branch, remote.defaultBranch) || strings.EqualFold(branch, base) {
		return BranchLookup{}, branchLookupFailure(BranchUnsafe, "%s is the default or base branch on origin. Choose a work branch.", branch)
	}
	if remote.base == "" {
		return BranchLookup{}, branchLookupFailure(BranchMissing, "Base branch %s does not exist on origin.", base)
	}
	if err := requireExactBranchCase(ctx, repo, branch); err != nil {
		return BranchLookup{}, err
	}
	local, err := directOID(repo, branchRef(branch))
	if err != nil {
		return BranchLookup{}, branchLookupFailure(BranchUnsafe, "Local branch %s is a symbolic ref or cannot be read.", branch)
	}
	entry, err := findBranchCheckout(repo, branch)
	if err != nil {
		return BranchLookup{}, fmt.Errorf("list worktrees: %w", err)
	}
	if entry.path != "" && !ownCheckout(repo, entry, branch, own) {
		return BranchLookup{}, branchLookupFailure(BranchOccupied, "Branch %s is checked out at %s. Kontora needs its own checkout of the branch.", branch, entry.path)
	}
	out := BranchLookup{Branch: branch, Base: base, BaseSHA: remote.base, OriginSHA: remote.head}
	switch {
	case local == "" && remote.head == "":
		return BranchLookup{}, branchLookupFailure(BranchMissing, "Branch %s does not exist locally or on origin.", branch)
	case local == "":
		out.Source, out.SHA = "origin", remote.head
		return out, nil
	case remote.head == "" || remote.head == local:
		out.Source, out.SHA = "local", local
		return out, nil
	}
	if !hasCommit(ctx, repo, remote.head) {
		return BranchLookup{}, branchLookupFailure(BranchUnknown, "origin/%s has commits this checkout has not fetched, so Kontora cannot compare it with local %s. Run git fetch origin in the project, then look up again.", branch, branch)
	}
	switch {
	case pullRequestContains(ctx, repo, remote.head, local):
		out.Source, out.SHA = "local", local
		return out, nil
	case pullRequestContains(ctx, repo, local, remote.head):
		return BranchLookup{}, branchLookupFailure(BranchBehind, "Local branch %s is behind origin/%s. Update the local branch or delete it to start from origin.", branch, branch)
	default:
		return BranchLookup{}, branchLookupFailure(BranchDiverged, "Local branch %s and origin/%s have diverged. Reconcile them before starting a ticket.", branch, branch)
	}
}

// requireExactBranchCase refuses a branch name that matches another local
// branch only when letter case is ignored. On a case-insensitive filesystem
// Git resolves the name to that branch's loose ref.
func requireExactBranchCase(ctx context.Context, repo, branch string) error {
	out, err := pullRequestGit(ctx, repo, "for-each-ref", "--format=%(refname)", "refs/heads/")
	if err != nil {
		return fmt.Errorf("list local branches: %w", err)
	}
	want := branchRef(branch)
	for ref := range strings.SplitSeq(out, "\n") {
		if ref != want && strings.EqualFold(ref, want) {
			return branchLookupFailure(BranchUnsafe, "Local branch %s differs from %s only in letter case. Use the exact branch name.", strings.TrimPrefix(ref, "refs/heads/"), branch)
		}
	}
	return nil
}

func ownCheckout(repo string, entry branchCheckout, branch string, own *Checkout) bool {
	if own == nil || own.Branch != branch {
		return false
	}
	path, err := resolvedPath(entry.path)
	if err != nil || path != own.Path {
		return false
	}
	common, err := CommonDir(repo)
	return err == nil && common == own.Repository
}

type originBranches struct {
	defaultBranch, head, base string
}

func readOriginBranches(ctx context.Context, repo, branch, base string) (originBranches, error) {
	args := []string{"-c", "http.followRedirects=false", "ls-remote", "--symref", "--", "origin", "HEAD", branchRef(branch)}
	if base != "" {
		args = append(args, branchRef(base))
	}
	out, err := pullRequestGit(ctx, repo, args...)
	if err != nil {
		return originBranches{}, branchLookupFailure(BranchNetwork, "Could not read branches from origin: %v", err)
	}
	var remote originBranches
	refs := map[string]string{}
	symbolic := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		left, right, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if to, ok := strings.CutPrefix(left, "ref: "); ok {
			if right == "HEAD" {
				remote.defaultBranch, _ = strings.CutPrefix(to, "refs/heads/")
			} else {
				symbolic[right] = true
			}
		} else if githubHeadPattern.MatchString(left) {
			refs[right] = left
		}
	}
	// A push to a symbolic branch on origin updates the branch it points to.
	for _, name := range []string{branch, base} {
		if name != "" && symbolic[branchRef(name)] {
			return originBranches{}, branchLookupFailure(BranchUnsafe, "origin/%s is a symbolic ref. Choose the branch it points to.", name)
		}
	}
	if remote.defaultBranch == "" {
		return originBranches{}, branchLookupFailure(BranchNetwork, "Could not determine the default branch on origin.")
	}
	if base == "" {
		// Origin's HEAD line carries the default branch commit.
		base = remote.defaultBranch
		refs[branchRef(base)] = refs["HEAD"]
	}
	remote.head, remote.base = refs[branchRef(branch)], refs[branchRef(base)]
	return remote, nil
}

func hasCommit(ctx context.Context, repo, oid string) bool {
	_, err := pullRequestGit(ctx, repo, "cat-file", "-e", oid+"^{commit}")
	return err == nil
}

// fetchBranchCommit fetches origin's branch into a private ref, so its objects
// stay available without moving any local or remote-tracking ref.
func fetchBranchCommit(ctx context.Context, repo, branch string) (string, error) {
	return fetchPullRequestHead(ctx, CreateOpts{RepoPath: repo, Branch: branch})
}

// BranchCheckout starts a ticket worktree on an existing branch. The fields
// come from the saved git_branch input. Head is the starting commit and
// BaseHead the origin base commit the work merges from.
type BranchCheckout struct {
	Source         string
	Head           string
	Base           string
	BaseHead       string
	PriorCheckout  *Checkout
	InterruptedAdd string
	ExistingOnly   bool
}

func (m *Manager) createExistingBranch(ctx context.Context, opts CreateOpts, common string) (string, bool, error) {
	path, created, err := m.checkoutExistingBranch(ctx, opts, common)
	if err != nil {
		return "", false, err
	}
	return path, created, keepBaseCommit(ctx, opts.RepoPath, path, opts.ExistingBranch)
}

// baseKeepRef names the private ref that keeps a branch input's base commit
// reachable while its ticket checkout is registered. removeAt deletes it.
func baseKeepRef(path string) (string, error) {
	dir, err := gitOutput(path, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return "", err
	}
	return "refs/kontora/branch-base/" + filepath.Base(dir), nil
}

// keepBaseCommit makes the saved base commit available to the agent, fetching
// it again if it was pruned, without moving a local or remote-tracking ref.
func keepBaseCommit(ctx context.Context, repo, path string, b *BranchCheckout) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if !hasCommit(ctx, repo, b.BaseHead) {
		if _, err := fetchBranchCommit(ctx, repo, b.Base); err != nil {
			return fmt.Errorf("fetch base %s from origin: %w", b.Base, err)
		}
		if !hasCommit(ctx, repo, b.BaseHead) {
			return fmt.Errorf("%w: the saved base commit of %s is no longer available; check and save the branch input again", ErrRecoveryRequired, b.Base)
		}
	}
	ref, err := baseKeepRef(path)
	if err != nil {
		return err
	}
	_, err = pullRequestGit(ctx, repo, "update-ref", "--no-deref", ref, b.BaseHead)
	return err
}

func (m *Manager) checkoutExistingBranch(ctx context.Context, opts CreateOpts, common string) (string, bool, error) {
	b := opts.ExistingBranch
	if !githubHeadPattern.MatchString(b.Head) || !githubHeadPattern.MatchString(b.BaseHead) || b.Source != "local" && b.Source != "origin" {
		return "", false, fmt.Errorf("branch checkout requires a source and full commit SHAs")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	root, err := pullRequestGit(ctx, opts.RepoPath, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false, fmt.Errorf("branch input path must be the root of a Git checkout: %w", err)
	}
	repo, err := resolvedPath(opts.RepoPath)
	if err != nil || root != repo {
		return "", false, fmt.Errorf("branch input path must be the root of a Git checkout")
	}
	mc, err := m.prepareManagedCheckout(opts, repo, common, b.PriorCheckout, b.InterruptedAdd, b.ExistingOnly, nil)
	if err != nil {
		return "", false, err
	}
	if err := requireExactBranchCase(ctx, repo, opts.Branch); err != nil {
		return "", false, err
	}
	local, err := directOID(repo, branchRef(opts.Branch))
	if err != nil {
		return "", false, err
	}
	switch {
	case mc.entry.path != "":
		// The ticket's checkout exists. Commits after Head are the ticket's own work.
		if local == "" {
			return "", false, fmt.Errorf("%w: ticket checkout has no local branch tip", ErrRecoveryRequired)
		}
		if !mc.owned && local != b.Head {
			return "", false, fmt.Errorf("%w: branch %q moved during an interrupted checkout; inspect %s before retrying", ErrRecoveryRequired, opts.Branch, mc.path)
		}
		if !pullRequestContains(ctx, repo, b.Head, local) {
			return "", false, fmt.Errorf("%w: branch %q no longer contains the ticket's starting commit; inspect %s before retrying", ErrRecoveryRequired, opts.Branch, mc.path)
		}
		return mc.path, false, nil
	case mc.owned:
		// The recorded checkout was removed. Restore it only on the branch tip
		// the ticket left, never on a different starting point.
		if local == "" || !pullRequestContains(ctx, repo, b.Head, local) {
			return "", false, fmt.Errorf("%w: branch %q no longer contains the ticket's starting commit; inspect the branch before retrying", ErrRecoveryRequired, opts.Branch)
		}
		return addManagedCheckout(ctx, opts, mc.path, local, local, nil)
	}
	if err := verifyBranchStart(ctx, repo, opts, local); err != nil {
		return "", false, err
	}
	if mc.handover {
		return moveManagedCheckout(opts, mc.path, local, nil)
	}
	return addManagedCheckout(ctx, opts, mc.path, b.Head, local, nil)
}

// verifyBranchStart repeats the saved lookup before the first checkout. It
// refuses any change to the starting commit or its source, and makes the saved
// base commit available without moving a local or remote-tracking ref.
func verifyBranchStart(ctx context.Context, repo string, opts CreateOpts, local string) error {
	b := opts.ExistingBranch
	remote, err := readOriginBranches(ctx, repo, opts.Branch, b.Base)
	if err != nil {
		return err
	}
	if strings.EqualFold(opts.Branch, remote.defaultBranch) {
		return fmt.Errorf("branch %q is now the default branch on origin", opts.Branch)
	}
	if remote.base == "" {
		return fmt.Errorf("base branch %q no longer exists on origin", b.Base)
	}
	review := "; check and save the branch input again"
	switch b.Source {
	case "local":
		if local != b.Head {
			return fmt.Errorf("local branch %q moved or was deleted after the branch input was saved%s", opts.Branch, review)
		}
		if remote.head != "" && remote.head != local {
			if !hasCommit(ctx, repo, remote.head) {
				if _, err := fetchBranchCommit(ctx, repo, opts.Branch); err != nil {
					return fmt.Errorf("fetch %s from origin: %w", opts.Branch, err)
				}
			}
			if !pullRequestContains(ctx, repo, remote.head, local) {
				return fmt.Errorf("origin/%s has commits that local branch %q does not contain%s", opts.Branch, opts.Branch, review)
			}
		}
	default:
		// A local ref at Head can only come from an interrupted add of this checkout.
		if local != "" && local != b.Head {
			return fmt.Errorf("local branch %q now exists at a different commit%s", opts.Branch, review)
		}
		if remote.head != b.Head {
			return fmt.Errorf("origin/%s moved or was deleted after the branch input was saved%s", opts.Branch, review)
		}
		fetched, err := fetchBranchCommit(ctx, repo, opts.Branch)
		if err != nil {
			return fmt.Errorf("fetch %s from origin: %w", opts.Branch, err)
		}
		if fetched != b.Head {
			return fmt.Errorf("origin/%s moved after the branch input was saved%s", opts.Branch, review)
		}
	}
	if !hasCommit(ctx, repo, b.BaseHead) || remote.base != b.BaseHead && !hasCommit(ctx, repo, remote.base) {
		if _, err := fetchBranchCommit(ctx, repo, b.Base); err != nil {
			return fmt.Errorf("fetch base %s from origin: %w", b.Base, err)
		}
	}
	if !hasCommit(ctx, repo, b.BaseHead) || !pullRequestContains(ctx, repo, b.BaseHead, remote.base) {
		return fmt.Errorf("origin/%s no longer contains the saved base commit%s", b.Base, review)
	}
	return nil
}

// CheckBranchHead verifies that the checkout still contains the starting commit.
func CheckBranchHead(ctx context.Context, path, head string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if !githubHeadPattern.MatchString(head) || !pullRequestContains(ctx, path, head, "HEAD") {
		return fmt.Errorf("the worktree no longer contains the branch input's starting commit")
	}
	return nil
}
