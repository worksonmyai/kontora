package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const mergeReadTimeout = 5 * time.Second

func mergeGitCommand(ctx context.Context, repo string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-lazy-fetch", "--no-replace-objects", "-c", "diff.relative=false"}, args...)...)
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Dir = repo
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_GRAFT_FILE="+os.DevNull, "GIT_OPTIONAL_LOCKS=0",
		"GIT_TERMINAL_PROMPT=0",
	)
	return cmd
}

func mergeGit(ctx context.Context, repo string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, mergeReadTimeout)
	defer cancel()
	cmd := mergeGitCommand(ctx, repo, args...)
	out, err := cmd.Output()
	return string(out), mergeGitError(ctx, args[0], err)
}

func mergeGitError(ctx context.Context, verb string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && len(exit.Stderr) > 0 {
			return fmt.Errorf("merge state git %s: %s: %w", verb, strings.TrimSpace(string(exit.Stderr)), err)
		}
		return fmt.Errorf("merge state git %s: %w", verb, err)
	}
	return nil
}

func gitExitOne(err error) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	return ok && exit.ExitCode() == 1
}

func MergeRepositoryIdentity(ctx context.Context, repo string) (string, error) {
	if repo == "" {
		return "", errors.New("merge state repository path is required")
	}
	out, err := mergeGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(strings.TrimSuffix(out, "\n"))
}

// Refs is a snapshot of local and remote-tracking branch tips.
type Refs struct {
	OIDs            map[string]string
	ShallowBoundary string
	symrefs         map[string]string
	defaultBranch   string
	headBranch      string
}

func ReadRefs(ctx context.Context, repo string) (Refs, error) {
	if repo == "" {
		return Refs{}, errors.New("merge state repository path is required")
	}
	shallowPath, err := mergeGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-path", "shallow")
	if err != nil {
		return Refs{}, err
	}
	// Deepening can change ancestry without moving any refs or making the clone complete.
	shallow, err := os.ReadFile(strings.TrimSuffix(shallowPath, "\n"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Refs{}, fmt.Errorf("reading shallow boundary: %w", err)
	}
	out, err := mergeGit(ctx, repo, "for-each-ref", "--format=%(objectname)%00%(refname)%00%(symref)%00%(HEAD)", "refs/heads", "refs/remotes")
	if err != nil {
		return Refs{}, err
	}
	refs := Refs{OIDs: make(map[string]string), ShallowBoundary: string(shallow), symrefs: make(map[string]string)}
	for line := range strings.Lines(out) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\x00")
		if len(fields) != 4 {
			continue
		}
		refs.OIDs[fields[1]] = fields[0]
		if fields[2] != "" {
			refs.symrefs[fields[1]] = fields[2]
		}
		if fields[3] == "*" {
			if branch, ok := strings.CutPrefix(fields[1], "refs/heads/"); ok {
				refs.headBranch = branch
			}
		}
		if fields[1] == "refs/remotes/origin/HEAD" {
			if branch, ok := strings.CutPrefix(fields[2], "refs/remotes/origin/"); ok {
				refs.defaultBranch = branch
			}
		}
	}
	// An unborn branch has no ref for Git to mark, but it can have a remote-tracking ref.
	if refs.defaultBranch == "" && refs.headBranch == "" {
		out, err := mergeGit(ctx, repo, "symbolic-ref", "-q", "HEAD")
		if err != nil && !gitExitOne(err) {
			return Refs{}, err
		}
		if branch, ok := strings.CutPrefix(strings.TrimSuffix(out, "\n"), "refs/heads/"); ok {
			refs.headBranch = branch
		}
	}
	return refs, nil
}

func (r Refs) MergeBases(base, branch string) (target string, bases []string) {
	base = strings.Trim(base, " \t\r\n\v\f")
	useDefault := base == ""
	if useDefault {
		base = r.defaultBranch
		if base == "" && r.headBranch != branch {
			base = r.headBranch
		}
		if base == "" {
			return "", nil
		}
	}
	local, origin := "refs/heads/"+base, "refs/remotes/origin/"+base
	if r.OIDs[local] != "" {
		bases = append(bases, local)
		if r.OIDs[origin] != "" {
			bases = append(bases, origin)
		}
		return base, bases
	}
	if remote := "refs/remotes/" + base; r.OIDs[remote] != "" {
		return base, []string{remote}
	}
	if useDefault && r.OIDs[origin] != "" {
		return base, []string{origin}
	}
	return "", nil
}

func IsCommitAncestor(ctx context.Context, repo, ancestor, descendant string) (bool, error) {
	_, err := mergeGit(ctx, repo, "merge-base", "--is-ancestor", "--", ancestor, descendant)
	if gitExitOne(err) {
		return false, nil
	}
	return err == nil, err
}

// BranchMergeState returns an empty state when no base shares history with the tip.
// Callers can pass object IDs to compare refs from a single snapshot.
func BranchMergeState(ctx context.Context, repo, tip string, bases []string) (string, error) {
	return branchMergeState(ctx, repo, tip, bases, true)
}

// VerifyCommitID rejects abbreviated IDs, refs and objects that only peel to a commit.
func VerifyCommitID(ctx context.Context, repo, oid string) error {
	actual, err := mergeGit(ctx, repo, "rev-parse", "--verify", "--end-of-options", oid+"^{commit}")
	if err != nil {
		return err
	}
	if strings.TrimSpace(actual) != oid {
		return fmt.Errorf("%q is not a full commit ID", oid)
	}
	return nil
}

// CommitMergeState requires ancestry or patch evidence when no branch ref is available.
func CommitMergeState(ctx context.Context, repo, commit string, bases []string) (string, error) {
	if err := VerifyCommitID(ctx, repo, commit); err != nil {
		return "", err
	}
	return branchMergeState(ctx, repo, commit, bases, false)
}

func BranchMergedByAncestryOrPatch(ctx context.Context, repo, tip string, bases []string) (bool, error) {
	state, err := branchMergeState(ctx, repo, tip, bases, false)
	return state == "merged", err
}

func branchMergeState(ctx context.Context, repo, tip string, bases []string, matchTitles bool) (string, error) {
	if repo == "" {
		return "", errors.New("merge state repository path is required")
	}
	var failed error
	var patchBases []string
	// A tracking ref can prove ancestry even if the local base needs missing blobs.
	for _, base := range bases {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		merged, err := IsCommitAncestor(ctx, repo, tip, base)
		switch {
		case merged:
			return "merged", nil
		case err == nil:
			patchBases = append(patchBases, base)
		default:
			failed = errors.Join(failed, err)
		}
	}
	state := ""
	for _, base := range patchBases {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		out, err := mergeGit(ctx, repo, "merge-base", "--", base, tip)
		if gitExitOne(err) {
			continue
		}
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		state = "unmerged"
		mb := strings.TrimSpace(out)
		merged, err := mergePatchesMatch(ctx, repo, mb, base, tip)
		if merged {
			return "merged", nil
		}
		failed = errors.Join(failed, err)

		if matchTitles {
			merged, err = mergeTitlesMatch(ctx, repo, mb, base, tip)
			if merged {
				return "merged", nil
			}
			failed = errors.Join(failed, err)
		}
	}
	if failed != nil {
		return "", failed
	}
	return state, nil
}

var mergePRSuffix = regexp.MustCompile(` \(#[0-9]+\)$`)

func mergeTitlesMatch(ctx context.Context, repo, mb, base, tip string) (bool, error) {
	out, err := mergeGit(ctx, repo, "log", "-1", "--format=%s", "--no-notes", "--no-show-signature", tip, "--")
	if err != nil {
		return false, err
	}
	title := mergePRSuffix.ReplaceAllString(strings.TrimSuffix(out, "\n"), "")
	if title == "" {
		return false, nil
	}
	out, err = mergeGit(ctx, repo, "log", "--format=%s", "--no-notes", "--no-show-signature", mb+".."+base, "--")
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(out) {
		if mergePRSuffix.ReplaceAllString(strings.TrimSuffix(line, "\n"), "") == title {
			return true, nil
		}
	}
	return false, nil
}

func mergePatchesMatch(ctx context.Context, repo, mb, base, tip string) (bool, error) {
	merges, err := mergeGit(ctx, repo, "rev-list", "--merges", "-n1", mb+".."+tip, "--")
	if err != nil {
		return false, err
	}
	// git cherry ignores merge commits, including changes made during conflict resolution.
	if merges == "" {
		out, err := mergeGit(ctx, repo, "cherry", "--", base, tip, mb)
		if err != nil {
			return false, err
		}
		matched, err := allCherryPatchesMatch(ctx, repo, out)
		if err != nil || matched {
			return matched, err
		}
	}
	patch, err := mergePatchIDs(ctx, repo, "diff", "--patch", "--no-ext-diff", "--no-textconv", "--no-color", mb, tip, "--")
	if err != nil || len(patch) == 0 {
		return false, err
	}
	basePatches, err := mergePatchIDs(ctx, repo, "log", "--patch", "--no-merges", "--format=commit %H", "--no-notes", "--no-show-signature", "--no-ext-diff", "--no-textconv", "--no-color", mb+".."+base, "--")
	if err != nil {
		return false, err
	}
	id, _, _ := strings.Cut(string(patch), " ")
	for line := range strings.Lines(string(basePatches)) {
		if strings.HasPrefix(line, id+" ") {
			return true, nil
		}
	}
	return false, nil
}

func allCherryPatchesMatch(ctx context.Context, repo, out string) (bool, error) {
	for line := range strings.Lines(out) {
		if commit, ok := strings.CutPrefix(line, "+ "); ok {
			commit = strings.TrimSuffix(commit, "\n")
			// Git cherry lists empty commits as unmatched even though they have no patch.
			out, err := mergeGit(ctx, repo, "rev-parse", commit+"^{tree}", commit+"^^{tree}")
			if err != nil {
				return false, err
			}
			tree, parent, _ := strings.Cut(strings.TrimSuffix(out, "\n"), "\n")
			if tree != parent {
				return false, nil
			}
		}
	}
	return out != "", nil
}

func mergePatchIDs(ctx context.Context, repo string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, mergeReadTimeout)
	defer cancel()
	// Stream diffs so the daemon does not buffer the base's patch history.
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer read.Close()
	defer write.Close()
	source := mergeGitCommand(ctx, repo, args...)
	var stderr bytes.Buffer
	source.Stdout, source.Stderr = write, &stderr
	patch := mergeGitCommand(ctx, repo, "patch-id", "--stable")
	patch.Stdin = read
	if err := source.Start(); err != nil {
		return nil, mergeGitError(ctx, args[0], err)
	}
	_ = write.Close()
	out, patchErr := patch.Output()
	_ = read.Close()
	if err := mergeGitError(ctx, "patch-id", patchErr); err != nil {
		cancel()
		_ = source.Wait()
		return nil, err
	}
	if err := source.Wait(); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			exit.Stderr = stderr.Bytes()
		}
		return nil, mergeGitError(ctx, args[0], err)
	}
	return out, nil
}
