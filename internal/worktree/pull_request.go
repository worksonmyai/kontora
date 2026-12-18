package worktree

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// PullRequestCheckout identifies an existing GitHub branch. Head is the commit
// the user saw when saving the PR, not the commit to check out.
type PullRequestCheckout struct {
	Repository     string
	Head           string
	LiveHead       string
	PriorCheckout  *Checkout
	InterruptedAdd string
	ExistingOnly   bool
}

var (
	githubRepoPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9_.-]+$`)
	githubHeadPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func ValidatePullRequestBranches(head, base string) error {
	for _, branch := range []string{head, base} {
		if branch == "" || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "refs/") || strings.EqualFold(branch, "HEAD") {
			return fmt.Errorf("invalid pull request branch %q", branch)
		}
		if err := validRef(branchRef(branch)); err != nil {
			return err
		}
	}
	if strings.EqualFold(head, base) {
		return fmt.Errorf("pull request head %q is the base branch", head)
	}
	return nil
}

func githubRemoteMatches(remote, repository string) bool {
	var repo string
	if path, ok := strings.CutPrefix(remote, "git@github.com:"); ok {
		repo = path
	} else {
		u, err := url.Parse(remote)
		if err != nil || !strings.EqualFold(u.Host, "github.com") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
			return false
		}
		if u.Scheme != "https" && (u.Scheme != "ssh" || u.User.String() != "git") {
			return false
		}
		repo = strings.TrimPrefix(u.Path, "/")
	}
	repo = strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
	return githubRepoPattern.MatchString(repo) && strings.EqualFold(repo, repository)
}

// CheckPullRequestOrigin refuses origins that fetch or push to a different repository.
func CheckPullRequestOrigin(ctx context.Context, repo, repository string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, direction := range []string{"fetch", "push"} {
		args := []string{"remote", "get-url", "--all"}
		if direction == "push" {
			args = append(args, "--push")
		}
		out, err := pullRequestGit(ctx, repo, append(args, "origin")...)
		if err != nil {
			return fmt.Errorf("read origin %s URL: %w", direction, err)
		}
		if !githubRemoteMatches(out, repository) {
			return fmt.Errorf("origin %s URL does not identify GitHub repository %s", direction, repository)
		}
	}
	return nil
}

func pullRequestGit(ctx context.Context, repo string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE="+os.DevNull)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func CheckPullRequestHead(ctx context.Context, repo, head string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if !githubHeadPattern.MatchString(head) || !pullRequestContains(ctx, repo, head, "HEAD") {
		return fmt.Errorf("the worktree no longer contains the current pull request commit")
	}
	return nil
}

func pullRequestContains(ctx context.Context, repo, ancestor, tip string) bool {
	_, err := pullRequestGit(ctx, repo, "merge-base", "--is-ancestor", ancestor, tip)
	return err == nil
}

func inspectPullRequestBase(ctx context.Context, opts CreateOpts) error {
	base := branchRef(opts.Base)
	out, err := pullRequestGit(ctx, opts.RepoPath, "-c", "http.followRedirects=false", "ls-remote", "--symref", "--exit-code", "--", "origin", "HEAD", base)
	if err != nil {
		return fmt.Errorf("cannot check the default and base branches on origin: %w", err)
	}
	var defaultRef string
	var foundBase bool
	for line := range strings.SplitSeq(out, "\n") {
		left, right, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if to, ok := strings.CutPrefix(left, "ref: "); ok && right == "HEAD" {
			defaultRef = to
		}
		if right == base && githubHeadPattern.MatchString(left) {
			foundBase = true
		}
	}
	if !strings.HasPrefix(defaultRef, "refs/heads/") {
		return fmt.Errorf("cannot determine the default branch on origin")
	}
	if strings.EqualFold(defaultRef, branchRef(opts.Branch)) {
		return fmt.Errorf("pull request head %q is the default branch on origin", opts.Branch)
	}
	if !foundBase {
		return fmt.Errorf("pull request base branch %q does not exist on origin", opts.Base)
	}
	return nil
}

func fetchPullRequestHead(ctx context.Context, opts CreateOpts) (_ string, err error) {
	// Use a private ref so a concurrent fetch cannot replace the commit we read.
	ref := "refs/kontora/pr-fetch/" + rand.Text()
	source := branchRef(opts.Branch)
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, cleanupErr := pullRequestGit(cleanupCtx, opts.RepoPath, "update-ref", "--no-deref", "-d", ref); cleanupErr != nil && err == nil {
			err = fmt.Errorf("remove temporary fetch ref: %w", cleanupErr)
		}
	}()
	if _, err := pullRequestGit(ctx, opts.RepoPath, "-c", "http.followRedirects=false", "fetch", "--refmap=", "--no-tags",
		"--no-prune", "--no-prune-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--no-auto-maintenance", "--", "origin", source+":"+ref); err != nil {
		return "", fmt.Errorf("fetch %s from origin failed (the branch may have been deleted): %w", source, err)
	}
	return pullRequestGit(ctx, opts.RepoPath, "rev-parse", "--verify", ref+"^{commit}")
}

func pullRequestRepoRoot(ctx context.Context, path, repository string) (string, error) {
	root, err := pullRequestGit(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("pull request path must be the root of a Git checkout: %w", err)
	}
	repo, err := resolvedPath(path)
	if err != nil || root != repo {
		return "", fmt.Errorf("pull request path must be the root of a Git checkout")
	}
	return repo, CheckPullRequestOrigin(ctx, repo, repository)
}

func (m *Manager) createPullRequest(ctx context.Context, opts CreateOpts, common string) (string, bool, error) {
	pr := opts.PullRequest
	if !githubRepoPattern.MatchString(pr.Repository) || !githubHeadPattern.MatchString(pr.Head) {
		return "", false, fmt.Errorf("pull request requires a GitHub repository and a full head commit SHA")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	repo, err := pullRequestRepoRoot(ctx, opts.RepoPath, pr.Repository)
	if err != nil {
		return "", false, err
	}
	checkOrigin := func(path string) error { return CheckPullRequestOrigin(ctx, path, pr.Repository) }
	mc, err := m.prepareManagedCheckout(opts, repo, common, pr.PriorCheckout, pr.InterruptedAdd, pr.ExistingOnly, checkOrigin)
	if err != nil {
		return "", false, err
	}
	path := mc.path

	tip, err := resolveVerifiedPullRequestTip(ctx, opts, repo)
	if err != nil {
		return "", false, err
	}

	local, err := directOID(repo, branchRef(opts.Branch))
	if err != nil {
		return "", false, err
	}
	if local != "" && local != tip {
		if !pullRequestContains(ctx, repo, tip, local) {
			return "", false, fmt.Errorf("local branch %q is behind or diverged from origin/%s; reconcile the branch before retrying", opts.Branch, opts.Branch)
		}
		if mc.entry.path == "" && !mc.owned {
			return "", false, fmt.Errorf("local branch %q has commits not on origin and does not have a recorded checkout for this ticket", opts.Branch)
		}
	}
	if mc.entry.path != "" {
		if local == "" {
			return "", false, fmt.Errorf("%w: pull request checkout has no local branch tip", ErrRecoveryRequired)
		}
		return path, false, nil
	}
	if mc.handover {
		return moveManagedCheckout(opts, path, local, checkOrigin)
	}
	return addManagedCheckout(ctx, opts, path, tip, local, checkOrigin)
}

// managedCheckout is the ticket's own worktree path and any existing Git
// registration of the branch there.
type managedCheckout struct {
	path  string
	entry branchCheckout
	// owned means the ticket's checkout record names this exact checkout.
	owned bool
	// handover means the branch is checked out at opts.Handover.From, which
	// moves to path once the checks for a new checkout pass.
	handover bool
}

// prepareManagedCheckout applies the ownership rules shared by checkouts of
// existing branches. The branch may only be checked out at the ticket's
// managed path, and an existing registration must be recorded for the ticket
// or left by its own interrupted add. verify adds checks for a registered
// checkout, such as the origin URL. A checkout named by opts.Handover counts
// as no checkout: the caller applies the rules for a new one, then moves it.
func (m *Manager) prepareManagedCheckout(opts CreateOpts, repo, common string, prior *Checkout, interrupted string, existingOnly bool, verify func(string) error) (managedCheckout, error) {
	managed := m.Path(opts.RepoName, opts.TaskID)
	if info, err := os.Lstat(managed); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return managedCheckout{}, fmt.Errorf("%w: ticket worktree path %s is a symlink", ErrRecoveryRequired, managed)
	}
	path, err := resolvedPath(managed)
	if err != nil {
		return managedCheckout{}, err
	}
	if path == repo {
		return managedCheckout{}, fmt.Errorf("ticket worktree must be separate from the project checkout")
	}
	if interrupted != "" && interrupted != path {
		return managedCheckout{}, fmt.Errorf("%w: inspect interrupted checkout at %s before starting a different checkout", ErrRecoveryRequired, interrupted)
	}
	expected := Checkout{Repository: common, Path: path, Branch: opts.Branch}
	mc := managedCheckout{path: path, owned: prior != nil && *prior == expected}
	mc.entry, err = findBranchCheckout(opts.RepoPath, opts.Branch)
	if err != nil {
		return managedCheckout{}, err
	}
	switch {
	case mc.entry.path != "" && !existingOnly && opts.Handover != nil && opts.Handover.From.Repository == common &&
		opts.Handover.From.Branch == opts.Branch && registeredAt(mc.entry, opts.Handover.From.Path):
		if err := checkReservationPath(opts.RepoPath, path); err != nil {
			return managedCheckout{}, err
		}
		return managedCheckout{path: path, handover: true}, nil
	case mc.entry.path != "":
		if err := checkManagedEntry(opts, mc.entry, path, verify); err != nil {
			return managedCheckout{}, err
		}
		if !mc.owned && interrupted != path {
			return managedCheckout{}, fmt.Errorf("%w: checkout %s is not recorded for this ticket", ErrRecoveryRequired, path)
		}
	case existingOnly:
		return managedCheckout{}, fmt.Errorf("%w: ticket worktree %s is no longer registered", ErrRecoveryRequired, path)
	default:
		if err := checkReservationPath(opts.RepoPath, path); err != nil {
			return managedCheckout{}, err
		}
	}
	return mc, nil
}

func resolveVerifiedPullRequestTip(ctx context.Context, opts CreateOpts, repo string) (string, error) {
	if err := inspectPullRequestBase(ctx, opts); err != nil {
		return "", err
	}
	tip, err := fetchPullRequestHead(ctx, opts)
	if err != nil {
		return "", err
	}
	pr := opts.PullRequest
	if !pullRequestContains(ctx, repo, pr.Head, tip) {
		return "", fmt.Errorf("origin/%s no longer contains the saved pull request commit; check and save the pull request input again", opts.Branch)
	}
	if pr.LiveHead != "" && (!githubHeadPattern.MatchString(pr.LiveHead) || !pullRequestContains(ctx, repo, pr.LiveHead, tip)) {
		return "", fmt.Errorf("origin/%s does not contain the current pull request commit; retry after checking the pull request", opts.Branch)
	}
	return tip, CheckPullRequestOrigin(ctx, opts.RepoPath, pr.Repository)
}

func checkManagedEntry(opts CreateOpts, entry branchCheckout, path string, verify func(string) error) error {
	actual, err := resolvedPath(entry.path)
	if err != nil {
		return err
	}
	if actual != path {
		return fmt.Errorf("branch %q is checked out at %s, outside this ticket's worktree", opts.Branch, entry.path)
	}
	if entry.prunable || entry.lockReason == "initializing" {
		return fmt.Errorf("%w: checkout %s is incomplete or prunable", ErrRecoveryRequired, path)
	}
	if err := CheckBranch(opts.RepoPath, path, opts.Branch); err != nil {
		return err
	}
	if verify != nil {
		return verify(path)
	}
	return nil
}

// inputCheckoutMarker marks a ticket checkout made for a pull request or
// branch input. It lives in the per-worktree Git directory, so Git deletes it
// with the registration.
const inputCheckoutMarker = "kontora-input-checkout"

func markInputCheckout(path string) error {
	dir, err := gitOutput(path, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return err
	}
	marker := filepath.Join(dir, inputCheckoutMarker)
	if _, err := os.Lstat(marker); err == nil || !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(marker, nil, 0o644)
}

// refuseOtherInputCheckout keeps a work branch from reusing another ticket's
// pull request or branch checkout. The reusing ticket would commit in that
// checkout, and its cleanup would remove it.
func (m *Manager) refuseOtherInputCheckout(opts CreateOpts, path string) error {
	dir, err := gitOutput(path, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return fmt.Errorf("%w: reading the Git directory of %s: %v", ErrRecoveryRequired, path, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, inputCheckoutMarker)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	actual, err := resolvedPath(path)
	if err != nil {
		return err
	}
	own, err := resolvedPath(m.Path(opts.RepoName, opts.TaskID))
	if err != nil || actual != own {
		return fmt.Errorf("branch %q is checked out at %s for another ticket's pull request or branch input; choose a different branch", opts.Branch, path)
	}
	return nil
}

// addManagedCheckout adds the ticket worktree on the existing local branch, or
// creates the branch at tip when local is empty. It never moves an existing ref.
func addManagedCheckout(ctx context.Context, opts CreateOpts, path, tip, local string, verify func(string) error) (string, bool, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", false, err
	}
	if opts.BeforeAdd != nil {
		if err := opts.BeforeAdd(path); err != nil {
			return "", false, err
		}
	}
	args := []string{"worktree", "add", "--no-guess-remote", "--", path, opts.Branch}
	if local == "" {
		args = []string{"worktree", "add", "--no-track", "-b", opts.Branch, "--", path, tip}
		local = tip
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = opts.RepoPath
	cmd.WaitDelay = time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", false, fmt.Errorf("git worktree add: %s: %w", strings.TrimSpace(string(out)), err)
	}
	if err := checkExactWorkspace(opts.RepoPath, branchRef(opts.Branch), path, local, false); err != nil {
		return "", false, err
	}
	if verify != nil {
		if err := verify(path); err != nil {
			return "", false, err
		}
	}
	return path, true, nil
}
