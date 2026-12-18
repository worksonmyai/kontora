package ticket

import (
	"fmt"
	"time"
)

// KindAction labels a history entry written by an in-place action run. It is
// not a stage run and never counts as workflow delivery evidence.
const KindAction = "action"

// Delivery kinds a follow-up can start from.
const (
	DeliveryCommit      = "commit"
	DeliveryPullRequest = "pull_request"
)

// DeliveryRef names one delivery that a stage run reported in its outputs.
// Invocation is the run's invocation ID; SHA and URL are the reported values.
type DeliveryRef struct {
	Kind       string `yaml:"kind" json:"kind"`
	Invocation string `yaml:"invocation" json:"invocation"`
	SHA        string `yaml:"sha,omitempty" json:"sha,omitempty"`
	URL        string `yaml:"url,omitempty" json:"url,omitempty"`
}

// FollowUp records the ticket and delivery a linked draft was created from.
// Key identifies the confirmed creation, so a retry finds the same draft.
type FollowUp struct {
	Ticket   string       `yaml:"ticket" json:"ticket"`
	Delivery *DeliveryRef `yaml:"delivery,omitempty" json:"delivery,omitempty"`
	Key      string       `yaml:"key,omitempty" json:"key,omitempty"`
}

// Action run states. Reserved means the daemon has not started a process yet;
// running means a process may exist; recovery_required means termination is
// unknown and an operator must confirm that the process is gone.
const (
	ActionReserved         = "reserved"
	ActionRunning          = "running"
	ActionRecoveryRequired = "recovery_required"
)

// ActionRun reserves a ticket and its checkout for one in-place action. While
// it is set, no run, review completion, archive, deletion or worktree cleanup
// may touch the ticket.
type ActionRun struct {
	ID         string       `yaml:"id" json:"id"`
	Template   string       `yaml:"template" json:"template"`
	Agent      string       `yaml:"agent" json:"agent"`
	State      string       `yaml:"state" json:"state"`
	Instance   string       `yaml:"instance" json:"instance"`
	Invocation string       `yaml:"invocation" json:"invocation"`
	Repository string       `yaml:"repository" json:"repository"`
	Worktree   string       `yaml:"worktree" json:"worktree"`
	Branch     string       `yaml:"branch" json:"branch"`
	Head       string       `yaml:"head" json:"head"`
	Delivery   *DeliveryRef `yaml:"delivery,omitempty" json:"delivery,omitempty"`
	StartedAt  *time.Time   `yaml:"started_at,omitempty" json:"started_at,omitempty"`
	Error      string       `yaml:"error,omitempty" json:"error,omitempty"`
}

// ActionHistory is the part of a KindAction history entry that a stage run
// does not have: the checkout state before and after the action.
type ActionHistory struct {
	ID         string       `yaml:"id" json:"id"`
	Worktree   string       `yaml:"worktree" json:"worktree"`
	Branch     string       `yaml:"branch" json:"branch"`
	Head       string       `yaml:"head" json:"head"`
	ResultHead string       `yaml:"result_head,omitempty" json:"result_head,omitempty"`
	Dirty      bool         `yaml:"dirty" json:"dirty"`
	Delivery   *DeliveryRef `yaml:"delivery,omitempty" json:"delivery,omitempty"`
}

func (r *DeliveryRef) Clone() *DeliveryRef {
	if r == nil {
		return nil
	}
	out := *r
	return &out
}

func (f *FollowUp) Clone() *FollowUp {
	if f == nil {
		return nil
	}
	out := *f
	out.Delivery = f.Delivery.Clone()
	return &out
}

func (a *ActionRun) Clone() *ActionRun {
	if a == nil {
		return nil
	}
	out := *a
	out.Delivery = a.Delivery.Clone()
	out.StartedAt = cloneTime(a.StartedAt)
	return &out
}

func (a *ActionHistory) Clone() *ActionHistory {
	if a == nil {
		return nil
	}
	out := *a
	out.Delivery = a.Delivery.Clone()
	return &out
}

// ErrActionReserved is returned for a change that an action reservation blocks.
var ErrActionReserved = fmt.Errorf("an in-place action holds the ticket")

// RefuseActionRun reports an error while an action reservation holds t.
func RefuseActionRun(t *Ticket, verb string) error {
	if t == nil || t.ActionRun == nil {
		return nil
	}
	return fmt.Errorf("%w: cannot %s %s while action %s is %s; wait for it to finish or stop it", ErrActionReserved, verb, t.ID, t.ActionRun.ID, t.ActionRun.State)
}
