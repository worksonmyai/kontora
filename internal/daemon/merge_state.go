package daemon

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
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

type mergeEpic struct {
	path   string
	branch mergeBranch
}

func mergeEpicFor(t *ticket.Ticket) mergeEpic {
	if !t.IsAgentEpic() {
		return mergeEpic{}
	}
	return mergeEpic{expandTilde(t.Path), mergeBranch{t.Branch, t.BaseBranch}}
}

type mergeStateInputs struct {
	path         string
	branch, epic mergeBranch
	delivery     deliveryEvidence
	pr           githubPRLink
	project      string
	projectPath  string
}

func mergeStateApplies(t *ticket.Ticket) bool {
	return t.Status == ticket.StatusDone && t.Path != "" && t.Branch != ""
}

func mergeDeliveryEvidence(t *ticket.Ticket) deliveryEvidence {
	delivery := selectDelivery(t, t.GraphState, nil)
	if delivery != (deliveryEvidence{}) && delivery.validate() == nil {
		return delivery
	}
	return deliveryEvidence{}
}

func (d *Daemon) mergeInputs(t *ticket.Ticket) (mergeStateInputs, bool) {
	if !mergeStateApplies(t) {
		return mergeStateInputs{}, false
	}
	return d.mergeInputsFor(d.config(), t, mergeDeliveryEvidence(t)), true
}

func (d *Daemon) mergeInputsFor(cfg *config.Config, t *ticket.Ticket, delivery deliveryEvidence) mergeStateInputs {
	inputs := mergeStateInputs{path: expandTilde(t.Path), branch: mergeBranch{t.Branch, ticketBase(t)}}
	if delivery != (deliveryEvidence{}) {
		inputs.delivery = delivery
		pr := delivery.pullRequest
		if pr.HeadBranch == t.Branch {
			if link, ok := parseGitHubPRURL(pr.URL); ok {
				if id, project, ok := cfg.ProjectForGitHubRepo(link.repo); ok {
					inputs.pr, inputs.project, inputs.projectPath = link, id, expandTilde(project.Path)
				}
			}
		}
	}
	if parent := d.tickets[t.Parent]; parent != nil && t.Kind != ticket.KindEpic {
		epic := mergeEpicFor(parent.ticket)
		if epic.path == inputs.path && epic.branch.name != t.Branch {
			inputs.epic = epic.branch
		}
	}
	return inputs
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
	// An agent epic can change its children's merge inputs before it reaches Done.
	asEpic       mergeEpic
	dirty        bool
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

func (d *Daemon) trackMergeInputsLocked(id string) (mergeStateInputs, bool) {
	ts := d.tickets[id]
	if ts == nil {
		delete(d.mergeStates, id)
		return mergeStateInputs{}, false
	}
	inputs, ok := d.mergeInputs(ts.ticket)
	epic := mergeEpicFor(ts.ticket)
	switch {
	case !ok && epic == (mergeEpic{}):
		delete(d.mergeStates, id)
	case !ok:
		d.mergeStates[id] = mergeStateEntry{asEpic: epic}
	case d.mergeStates[id].asEpic != epic:
		entry := d.mergeStates[id]
		entry.asEpic = epic
		d.mergeStates[id] = entry
	}
	return inputs, ok
}

func (d *Daemon) wakeTicketMergeStateLocked(id string) {
	if d.mergeStateWake == nil {
		return
	}
	before := d.mergeStates[id].asEpic
	d.markMergeStateLocked(id)
	if before != d.mergeStates[id].asEpic {
		for child := range d.ticketIndexes.children[id] {
			d.markMergeStateLocked(child)
		}
	}
}

func (d *Daemon) markMergeStateLocked(id string) {
	inputs, ok := d.trackMergeInputsLocked(id)
	if !ok {
		return
	}
	entry := d.mergeStates[id]
	if entry.dirty || entry.inputs == inputs {
		return
	}
	entry.dirty = true
	d.mergeStates[id] = entry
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
		d.refreshMergeStates(ctx)
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				d.refreshMergeStates(ctx)
			case <-d.mergeStateWake:
				d.refreshDirtyMergeStates(ctx)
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
	d.checkMergeStates(ctx, now, false)
}

func (d *Daemon) refreshDirtyMergeStates(ctx context.Context) {
	d.checkMergeStates(ctx, time.Now(), true)
}

type mergeStateCandidate struct {
	id     string
	inputs mergeStateInputs
	prev   mergeStateEntry
}

func (d *Daemon) mergeCandidates(dirtyOnly bool) map[string][]mergeStateCandidate {
	d.mu.Lock()
	defer d.mu.Unlock()
	byRepo := make(map[string][]mergeStateCandidate)
	collect := func(id string) {
		inputs, ok := d.trackMergeInputsLocked(id)
		if !ok {
			return
		}
		prev := d.mergeStates[id]
		if prev.dirty {
			// An edit during the Git checks needs a new wake, even for the same ticket.
			prev.dirty = false
			d.mergeStates[id] = prev
		}
		if !dirtyOnly || inputs != prev.inputs {
			byRepo[inputs.path] = append(byRepo[inputs.path], mergeStateCandidate{id, inputs, prev})
		}
	}
	if dirtyOnly {
		for id := range d.mergeStates {
			if d.mergeStates[id].dirty {
				collect(id)
			}
		}
	} else {
		for id := range d.tickets {
			collect(id)
		}
		for id := range d.mergeStates {
			if d.tickets[id] == nil {
				delete(d.mergeStates, id)
			}
		}
	}
	return byRepo
}

func (d *Daemon) checkMergeStates(ctx context.Context, now time.Time, dirtyOnly bool) {
	if ctx.Err() != nil {
		return
	}
	var pending []mergePRCandidate
	commonDir := mergeRepoCache(ctx)
	for repo, tickets := range d.mergeCandidates(dirtyOnly) {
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
		refs.MatchesGitHubBase(ctx, i.path, i.branch.base, i.pr.repo, i.delivery.pullRequest.BaseBranch) {
		return repo
	}
	return ""
}

func (e mergeStateEntry) canCheckPR(tip string) bool {
	return e.local.state != "merged" && e.inputs.pr.number != 0 &&
		(tip == "" || strings.EqualFold(tip, e.inputs.delivery.pullRequest.HeadSHA))
}

func (e *mergeStateEntry) usePRMerge() {
	e.prMerged = true
	e.value = mergeStateResult{state: "merged", target: e.inputs.delivery.pullRequest.BaseBranch}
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
		if response.provesDeliveryMerge(link, entry.inputs.delivery.pullRequest) {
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
	entry.asEpic = previous.asEpic
	d.mergeStates[id] = entry
	if entry.value != previous.value || (entry.value.state != "" && previous.inputs != entry.inputs) {
		d.broadcastTicketUpdate(id)
	}
}
