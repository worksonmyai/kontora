package daemon

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const (
	mergeStateInterval = 30 * time.Second
	mergePRRetry       = 2 * time.Minute
	mergePRLimit       = 4
)

type mergeBranch struct {
	name, base string
}

type mergeStateInputs struct {
	path         string
	branch, epic mergeBranch
	delivery     deliveryEvidence
	pr           githubPRLink
	project      string
	projectPath  string
}

func (d *Daemon) mergeInputs(t *ticket.Ticket) (mergeStateInputs, bool) {
	if t.Status != ticket.StatusDone || t.Path == "" || t.Branch == "" {
		return mergeStateInputs{}, false
	}
	inputs := mergeStateInputs{path: expandTilde(t.Path), branch: mergeBranch{t.Branch, ticketBase(t)}}
	delivery := selectDelivery(t, t.GraphState, nil)
	if delivery != (deliveryEvidence{}) && session.ValidateOutputs(&delivery.outputs) == nil {
		inputs.delivery = delivery
		pr := delivery.outputs.PullRequest
		if pr.HeadBranch == t.Branch {
			if link, ok := parseGitHubPRURL(pr.URL); ok {
				if id, project, ok := d.config().ProjectForGitHubRepo(link.repo); ok {
					inputs.pr, inputs.project, inputs.projectPath = link, id, expandTilde(project.Path)
				}
			}
		}
	}
	if parent := d.tickets[t.Parent]; parent != nil && t.Kind != ticket.KindEpic {
		epic := parent.ticket
		if epic.IsAgentEpic() && expandTilde(epic.Path) == inputs.path && epic.Branch != t.Branch {
			inputs.epic = mergeBranch{epic.Branch, epic.BaseBranch}
		}
	}
	return inputs, true
}

type mergeStateRefs struct {
	tip, target string
	bases       []string
}

func resolveMergeStateRefs(refs worktree.Refs, branch mergeBranch) mergeStateRefs {
	if branch.name == "" {
		return mergeStateRefs{}
	}
	target, bases := refs.MergeBases(branch.base, branch.name)
	resolved := mergeStateRefs{tip: refs.OIDs["refs/heads/"+branch.name], target: target}
	for _, base := range bases {
		if oid := refs.OIDs[base]; !slices.Contains(resolved.bases, oid) {
			resolved.bases = append(resolved.bases, oid)
		}
	}
	return resolved
}

func (r mergeStateRefs) equal(other mergeStateRefs) bool {
	return r.tip == other.tip && r.target == other.target && slices.Equal(r.bases, other.bases)
}

type mergeStateResult struct {
	state, target string
	viaEpic       bool
}

type mergeStateEntry struct {
	inputs       mergeStateInputs
	refs, epic   mergeStateRefs
	shallow      string
	local, value mergeStateResult
	retryLocal   bool
	prRepository string
	prMerged     bool
	prRetryAt    time.Time
}

func (d *Daemon) ticketMergeState(t *ticket.Ticket) mergeStateResult {
	inputs, ok := d.mergeInputs(t)
	entry := d.mergeStates[t.ID]
	if !ok || entry.inputs != inputs {
		return mergeStateResult{}
	}
	return entry.value
}

func (d *Daemon) wakeMergeStates() {
	select {
	case d.mergeStateWake <- struct{}{}:
	default:
	}
}

func (d *Daemon) startMergeStates(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(mergeStateInterval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			d.refreshMergeStates(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-d.mergeStateWake:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (d *Daemon) refreshMergeStates(ctx context.Context) {
	d.refreshMergeStatesAt(ctx, time.Now())
}

func (d *Daemon) refreshMergeStatesAt(ctx context.Context, now time.Time) {
	type candidate struct {
		id     string
		inputs mergeStateInputs
		prev   mergeStateEntry
	}
	byRepo := make(map[string][]candidate)
	d.mu.Lock()
	for id, ts := range d.tickets {
		if inputs, ok := d.mergeInputs(ts.ticket); ok {
			byRepo[inputs.path] = append(byRepo[inputs.path], candidate{id, inputs, d.mergeStates[id]})
		}
	}
	for id := range d.mergeStates {
		if ts := d.tickets[id]; ts != nil {
			if _, ok := d.mergeInputs(ts.ticket); ok {
				continue
			}
		}
		delete(d.mergeStates, id)
	}
	d.mu.Unlock()

	var pending []mergePRCandidate
	commonDir := mergeRepoCache(ctx)
	for repo, tickets := range byRepo {
		if ctx.Err() != nil {
			return
		}
		refs, err := worktree.ReadRefs(ctx, repo)
		if err != nil {
			d.log.Debug("reading refs for merge state", "repo", repo, "err", err)
		}
		type epicCheck struct {
			merged bool
			err    error
		}
		epicChecks := make(map[mergeBranch]epicCheck)
		for _, c := range tickets {
			if ctx.Err() != nil {
				return
			}
			entry := mergeStateEntry{
				inputs:  c.inputs,
				refs:    resolveMergeStateRefs(refs, c.inputs.branch),
				epic:    resolveMergeStateRefs(refs, c.inputs.epic),
				shallow: refs.ShallowBoundary,
			}
			prev := c.prev
			if entry.canReuseLocal(prev) {
				entry.local = prev.local
			} else if len(entry.refs.bases) != 0 {
				var state string
				var localErr error
				if entry.refs.tip != "" {
					state, localErr = worktree.BranchMergeState(ctx, repo, entry.refs.tip, entry.refs.bases)
				} else if sha := c.inputs.delivery.commitSHA(c.inputs.branch.name); sha != "" {
					state, localErr = worktree.CommitMergeState(ctx, repo, sha, entry.refs.bases)
				}
				if localErr != nil {
					d.log.Debug("checking branch merge state", "ticket", c.id, "repo", repo, "err", localErr)
					entry.retryLocal = true
				} else if state != "" {
					entry.local = mergeStateResult{state: state, target: entry.refs.target}
				}
				if state == "unmerged" && entry.refs.tip != "" && entry.epic.tip != "" && len(entry.epic.bases) != 0 {
					check, ok := epicChecks[c.inputs.epic]
					if !ok {
						check.merged, check.err = worktree.BranchMergedByAncestryOrPatch(ctx, repo, entry.epic.tip, entry.epic.bases)
						epicChecks[c.inputs.epic] = check
					}
					included, epicErr := false, check.err
					if check.merged {
						included, epicErr = worktree.IsCommitAncestor(ctx, repo, entry.refs.tip, entry.epic.tip)
					}
					if included {
						entry.local = mergeStateResult{state: "merged", target: entry.epic.target, viaEpic: true}
					} else if epicErr != nil {
						d.log.Debug("checking epic merge state", "ticket", c.id, "repo", repo, "err", epicErr)
						entry.retryLocal = true
					}
				}
			}
			if ctx.Err() != nil {
				return
			}
			entry.value = entry.local
			if err == nil && entry.preparePR(ctx, refs, commonDir, prev, now) {
				pending = append(pending, mergePRCandidate{c.id, entry})
			}
			d.applyMergeState(c.id, entry)
		}
	}
	d.refreshMergePRs(ctx, now, pending)
}

func (e mergeStateEntry) canReuseLocal(prev mergeStateEntry) bool {
	return !prev.retryLocal && prev.inputs == e.inputs && prev.shallow == e.shallow &&
		prev.refs.equal(e.refs) && prev.epic.equal(e.epic)
}

func mergeRepoCache(ctx context.Context) func(string) string {
	resolved := make(map[string]string)
	return func(path string) string {
		if id, ok := resolved[path]; ok {
			return id
		}
		id, _ := worktree.MergeRepositoryIdentity(ctx, path)
		resolved[path] = id
		return id
	}
}

func (e *mergeStateEntry) preparePR(ctx context.Context, refs worktree.Refs, commonDir func(string) string, prev mergeStateEntry, now time.Time) bool {
	if !e.canCheckPR(e.refs.tip) {
		return false
	}
	e.prRepository = e.inputs.prRepository(ctx, refs, commonDir)
	if e.prRepository == "" {
		return false
	}
	if prev.inputs == e.inputs && prev.prRepository == e.prRepository {
		e.prMerged, e.prRetryAt = prev.prMerged, prev.prRetryAt
	}
	if e.prMerged {
		e.usePRMerge()
		return false
	}
	return !now.Before(e.prRetryAt)
}

func (i mergeStateInputs) prRepository(ctx context.Context, refs worktree.Refs, commonDir func(string) string) string {
	if repo := commonDir(i.path); repo != "" && repo == commonDir(i.projectPath) &&
		refs.MatchesGitHubBase(ctx, i.path, i.branch.base, i.pr.repo, i.delivery.outputs.PullRequest.BaseBranch) {
		return repo
	}
	return ""
}

func (e mergeStateEntry) canCheckPR(tip string) bool {
	return e.local.state != "merged" && e.inputs.pr.number != 0 &&
		(tip == "" || strings.EqualFold(tip, e.inputs.delivery.outputs.PullRequest.HeadSHA))
}

func (e *mergeStateEntry) usePRMerge() {
	e.prMerged = true
	e.value = mergeStateResult{state: "merged", target: e.inputs.delivery.outputs.PullRequest.BaseBranch}
}

type mergePRCandidate struct {
	id    string
	entry mergeStateEntry
}

func (d *Daemon) refreshMergePRs(ctx context.Context, now time.Time, pending []mergePRCandidate) {
	slices.SortFunc(pending, func(a, b mergePRCandidate) int {
		if cmp := a.entry.prRetryAt.Compare(b.entry.prRetryAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.id, b.id)
	})
	lookups := make(map[githubPRLink]githubPullResponse)
	for _, c := range pending {
		if ctx.Err() != nil {
			return
		}
		entry := c.entry
		link := entry.inputs.pr
		response, ok := lookups[link]
		if !ok {
			if len(lookups) >= mergePRLimit {
				continue
			}
			lookupCtx, cancel := context.WithTimeout(ctx, prLookupTimeout)
			response, _ = requestGitHubPull(lookupCtx, link)
			cancel()
			lookups[link] = response
		}
		if response.provesDeliveryMerge(link, entry.inputs.delivery.outputs.PullRequest) {
			refs, err := worktree.ReadRefs(ctx, entry.inputs.path)
			if err != nil || !entry.canCheckPR(refs.OIDs["refs/heads/"+entry.inputs.branch.name]) ||
				entry.inputs.prRepository(ctx, refs, mergeRepoCache(ctx)) != entry.prRepository {
				continue
			}
			entry.usePRMerge()
		}
		if ctx.Err() != nil {
			return
		}
		entry.prRetryAt = now.Add(mergePRRetry)
		d.applyMergeState(c.id, entry)
	}
}

func (d *Daemon) applyMergeState(id string, entry mergeStateEntry) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ts := d.tickets[id]
	if ts == nil {
		return
	}
	if current, ok := d.mergeInputs(ts.ticket); !ok || current != entry.inputs {
		return
	}
	previous := d.mergeStates[id]
	d.mergeStates[id] = entry
	if entry.value != previous.value || (entry.value.state != "" && previous.inputs != entry.inputs) {
		d.broadcastTicketUpdate(id)
	}
}
