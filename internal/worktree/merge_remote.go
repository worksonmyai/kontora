package worktree

import (
	"context"
	"strings"
)

func (r Refs) MatchesGitHubBase(ctx context.Context, repo, base, githubRepo, branch string) bool {
	base = strings.Trim(base, " \t\r\n\v\f")
	if base == "" {
		return true
	}
	ref := "refs/remotes/" + base
	if r.OIDs["refs/heads/"+base] != "" || r.OIDs[ref] == "" {
		return base == branch
	}
	if target := r.symrefs[ref]; target != "" {
		ref = target
	}
	remote := mergeTrackingRemote(ctx, repo, ref, "refs/heads/"+branch)
	if remote == "" {
		return false
	}
	url, err := mergeGit(ctx, repo, "remote", "get-url", "--", remote)
	return err == nil && githubRemoteMatches(strings.TrimSuffix(url, "\n"), githubRepo)
}

func mergeTrackingRemote(ctx context.Context, repo, ref, source string) string {
	out, err := mergeGit(ctx, repo, "config", "--null", "--get-regexp", `^remote\..*\.fetch$`)
	if err != nil {
		return ""
	}
	fetches := make(map[string][]string)
	for entry := range strings.SplitSeq(out, "\x00") {
		key, value, ok := strings.Cut(entry, "\n")
		if ok {
			name := strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".fetch")
			fetches[name] = append(fetches[name], value)
		}
	}

	// A custom fetch refspec can map a different branch into the same local tracking ref.
	var remote string
	for name, specs := range fetches {
		for _, spec := range specs {
			from, to, ok := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
			if !ok || strings.HasPrefix(from, "^") {
				continue
			}
			match, ok := refspecMatch(to, ref)
			if !ok {
				continue
			}
			from = strings.Replace(from, "*", match, 1)
			if fetchExcluded(specs, from) {
				continue
			}
			if from != source || remote != "" && remote != name {
				return ""
			}
			remote = name
		}
	}
	return remote
}

func fetchExcluded(specs []string, ref string) bool {
	for _, spec := range specs {
		if pattern, negative := strings.CutPrefix(spec, "^"); negative {
			if _, ok := refspecMatch(pattern, ref); ok {
				return true
			}
		}
	}
	return false
}

func refspecMatch(pattern, ref string) (string, bool) {
	if prefix, suffix, wildcard := strings.Cut(pattern, "*"); wildcard {
		middle, ok := strings.CutPrefix(ref, prefix)
		if ok {
			return strings.CutSuffix(middle, suffix)
		}
		return "", false
	}
	return "", pattern == ref
}
