package daemon

import (
	"context"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const mergeStateInterval = 30 * time.Second

type mergeStateInputs struct {
	path, branch, base string
}

func mergeInputs(t *ticket.Ticket) (mergeStateInputs, bool) {
	return mergeStateInputs{t.Path, t.Branch, t.BaseBranch}, t.Status == ticket.StatusDone && t.Path != "" && t.Branch != ""
}

type mergeStateEntry struct {
	inputs        mergeStateInputs
	tip, shallow  string
	bases         []string
	state, target string
}

func (e mergeStateEntry) result(inputs mergeStateInputs) (state, target string) {
	if e.inputs != inputs || e.state == "" {
		return "", ""
	}
	return e.state, e.target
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
		if inputs, ok := mergeInputs(ts.ticket); ok {
			repo := expandTilde(inputs.path)
			byRepo[repo] = append(byRepo[repo], candidate{id, inputs, d.mergeStates[id]})
		}
	}
	for id := range d.mergeStates {
		if ts := d.tickets[id]; ts != nil {
			if _, ok := mergeInputs(ts.ticket); ok {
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
		for _, c := range tickets {
			if ctx.Err() != nil {
				return
			}
			entry := mergeStateEntry{inputs: c.inputs, shallow: refs.ShallowBoundary}
			entry.tip = refs.OIDs["refs/heads/"+c.inputs.branch]
			target, bases := refs.MergeBases(c.inputs.base, c.inputs.branch)
			if entry.tip != "" && len(bases) != 0 {
				for _, base := range bases {
					if oid := refs.OIDs[base]; !slices.Contains(entry.bases, oid) {
						entry.bases = append(entry.bases, oid)
					}
				}
				entry.target = target
				if c.prev.inputs == entry.inputs && c.prev.tip == entry.tip && c.prev.target == target && c.prev.shallow == entry.shallow && slices.Equal(c.prev.bases, entry.bases) {
					continue
				}
				state, err := worktree.BranchMergeState(ctx, repo, entry.tip, entry.bases)
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					d.log.Debug("checking branch merge state", "ticket", c.id, "repo", repo, "err", err)
					entry = mergeStateEntry{}
				} else {
					entry.state = state
				}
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
	if current, ok := mergeInputs(ts.ticket); !ok || current != inputs {
		return
	}
	oldState, oldTarget := d.mergeStates[id].result(inputs)
	if entry.tip == "" {
		delete(d.mergeStates, id)
	} else {
		d.mergeStates[id] = entry
	}
	if state, target := entry.result(inputs); state != oldState || target != oldTarget {
		d.broadcastTicketUpdate(id)
	}
}
