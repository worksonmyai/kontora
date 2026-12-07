package daemon

import (
	"context"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const mergeStateInterval = 30 * time.Second

type mergeBranch struct {
	name, base string
}

type mergeStateInputs struct {
	path         string
	branch, epic mergeBranch
}

func (d *Daemon) mergeInputs(t *ticket.Ticket) (mergeStateInputs, bool) {
	if t.Status != ticket.StatusDone || t.Path == "" || t.Branch == "" {
		return mergeStateInputs{}, false
	}
	inputs := mergeStateInputs{path: expandTilde(t.Path), branch: mergeBranch{t.Branch, t.BaseBranch}}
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
	tip := refs.OIDs["refs/heads/"+branch.name]
	if tip == "" {
		return mergeStateRefs{}
	}
	target, bases := refs.MergeBases(branch.base, branch.name)
	resolved := mergeStateRefs{tip: tip, target: target}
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
	inputs     mergeStateInputs
	refs, epic mergeStateRefs
	shallow    string
	value      mergeStateResult
	retryEpic  bool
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
			if prev := c.prev; prev.inputs == entry.inputs && prev.shallow == entry.shallow &&
				prev.refs.equal(entry.refs) && prev.epic.equal(entry.epic) && !prev.retryEpic {
				continue
			}
			if len(entry.refs.bases) != 0 {
				state, err := worktree.BranchMergeState(ctx, repo, entry.refs.tip, entry.refs.bases)
				if err != nil {
					d.log.Debug("checking branch merge state", "ticket", c.id, "repo", repo, "err", err)
					entry = mergeStateEntry{}
				} else if state != "" {
					entry.value = mergeStateResult{state: state, target: entry.refs.target}
				}
			}
			if entry.value.state == "unmerged" && len(entry.epic.bases) != 0 {
				check, ok := epicChecks[c.inputs.epic]
				if !ok {
					check.merged, check.err = worktree.BranchMergedByAncestryOrPatch(ctx, repo, entry.epic.tip, entry.epic.bases)
					epicChecks[c.inputs.epic] = check
				}
				included, err := false, check.err
				if check.merged {
					included, err = worktree.IsCommitAncestor(ctx, repo, entry.refs.tip, entry.epic.tip)
				}
				if included {
					entry.value = mergeStateResult{state: "merged", target: entry.epic.target, viaEpic: true}
				} else if err != nil {
					d.log.Debug("checking epic merge state", "ticket", c.id, "repo", repo, "err", err)
					entry.retryEpic = true
				}
			}
			if ctx.Err() != nil {
				return
			}
			d.applyMergeState(c.id, c.inputs, entry)
		}
	}
}

func (d *Daemon) applyMergeState(id string, inputs mergeStateInputs, entry mergeStateEntry) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ts := d.tickets[id]
	if ts == nil {
		return
	}
	if current, ok := d.mergeInputs(ts.ticket); !ok || current != inputs {
		return
	}
	previous := d.mergeStates[id]
	if entry.refs.tip == "" {
		delete(d.mergeStates, id)
	} else {
		d.mergeStates[id] = entry
	}
	if entry.value != previous.value || (entry.value.state != "" && previous.inputs != inputs) {
		d.broadcastTicketUpdate(id)
	}
}
