package event

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Redelivery resets the attempt count. Only the worker that holds the current
// claim can acknowledge that attempt, even if an earlier attempt had the same number.
type deliveryClaim struct {
	sequence uint64
	index    int
	eventID  string
}

func (d Delivery) clone() Delivery {
	d.Event.Data = slices.Clone(d.Event.Data)
	d.Event.TriggerChain = slices.Clone(d.Event.TriggerChain)
	d.Chain = d.Event.TriggerChain
	return d
}

func (j *Journal) Wake() <-chan struct{} { return j.wake }

func (j *Journal) signal() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

func (j *Journal) Snapshot() ([]Delivery, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []Delivery
	for _, r := range j.records {
		for _, d := range r.Deliveries {
			if d.State != "cancelled" || !d.ResolvedAt.IsZero() {
				out = append(out, d.clone())
			}
		}
	}
	return out, j.failure
}

func (j *Journal) update(i, k int, d Delivery, phase string) error {
	r := j.records[i]
	r.Deliveries = slices.Clone(r.Deliveries)
	r.Deliveries[k] = d
	if err := j.save(r, phase); err != nil {
		return err
	}
	j.records[i] = r
	return nil
}

// Reconcile never moves old work to a new callback, even when the new
// subscription uses the same public name. An in-flight attempt can still ack.
func (j *Journal) Reconcile(routes map[string]string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failure != nil {
		return j.failure
	}
	for i, r := range j.records {
		for k, d := range r.Deliveries {
			if (d.State != "pending" && d.State != "failed") || routes[d.Subscription] == d.Identity {
				continue
			}
			if c := j.active[d.Subscription]; c != nil && c.sequence == r.Sequence && c.index == k {
				continue
			}
			d.State, d.Reason = "quarantined", "subscription removed or changed"
			if err := j.update(i, k, d, "quarantine"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Claim selects only the first unacknowledged attempt in each subscription.
// A crash can lose the acknowledgement, so a replay keeps the event ID.
func (j *Journal) Claim(now time.Time) (Delivery, bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failure != nil {
		return Delivery{}, false, j.failure
	}
	seen := make(map[string]bool)
	for i, r := range j.records {
		for k, d := range r.Deliveries {
			if d.State != "pending" || seen[d.Subscription] || j.active[d.Subscription] != nil {
				continue
			}
			seen[d.Subscription] = true
			if now.Before(d.Next) {
				continue
			}
			d.Attempts++
			d.Next = time.Time{}
			if err := j.update(i, k, d, "attempt"); err != nil {
				return Delivery{}, false, err
			}
			d.claim = &deliveryClaim{sequence: r.Sequence, index: k, eventID: d.Event.ID}
			j.active[d.Subscription] = d.claim
			return d.clone(), true, nil
		}
	}
	return Delivery{}, false, nil
}

type Outcome struct {
	Failed, Permanent, Stale bool
	RetryAfter               time.Duration
}

func (j *Journal) Finish(d Delivery, now time.Time, result Outcome) error {
	_, err := j.FinishAndReport(d, now, result)
	return err
}

// FinishAndReport returns the saved row before a retry or reload can change it.
func (j *Journal) FinishAndReport(d Delivery, now time.Time, result Outcome) (Delivery, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failure != nil {
		return Delivery{}, j.failure
	}
	if d.claim == nil || j.active[d.Subscription] != d.claim {
		return Delivery{}, errors.New("no active plugin delivery")
	}
	for i, r := range j.records {
		if r.Sequence != d.claim.sequence {
			continue
		}
		k := d.claim.index
		saved := r.Deliveries[k]
		if saved.State != "pending" || saved.Route != d.Route || saved.Event.ID != d.Event.ID || saved.Attempts != d.Attempts {
			break
		}
		delete(j.active, d.Subscription)
		switch {
		case result.Stale:
			saved.State, saved.Reason = "quarantined", "subscription removed or changed"
		case !result.Failed:
			saved.State, saved.Reason = "acked", ""
		case result.Permanent || saved.Attempts >= maxAttempts:
			saved.State, saved.Reason = "failed", "callback failed"
		default:
			saved.Reason = "callback failed; retry scheduled"
			saved.Next = now.Add(max(time.Second<<(saved.Attempts-1), result.RetryAfter))
		}
		if err := j.update(i, k, saved, "ack"); err != nil {
			return Delivery{}, err
		}
		j.signal()
		return saved.clone(), nil
	}
	return Delivery{}, errors.New("plugin delivery attempt not found")
}

func (j *Journal) Redeliver(route Route, id string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failure != nil {
		return j.failure
	}
	for i, r := range j.records {
		for k, d := range r.Deliveries {
			if d.Route != route || d.Event.ID != id || d.State != "failed" {
				continue
			}
			if err := j.checkCapacity(1, 0); err != nil {
				return err
			}
			d.State, d.Reason, d.Attempts, d.Next = "pending", "", 0, time.Time{}
			if err := j.update(i, k, d, "redeliver"); err != nil {
				return err
			}
			j.signal()
			return nil
		}
	}
	return ErrNotRedeliverable
}

var (
	resolutionID   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	subscriptionID = regexp.MustCompile(`^[a-z][a-z0-9]*([-_][a-z0-9]+)*$`)
)

func validResolutionTarget(route Route, id string) bool {
	name, sub, _ := strings.Cut(route.Subscription, "/")
	if name == "" || name == "." || name == ".." || strings.Contains(name, `\`) || !utf8.ValidString(name) ||
		strings.TrimSpace(name) != name || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	return len(sub) <= 64 && subscriptionID.MatchString(sub) && resolutionID.MatchString(route.Identity) && resolutionID.MatchString(id)
}

// Resolve cancels one quarantine without retrying the callback. The automation
// store must clear its copy first so recovery cannot publish the event again.
func (j *Journal) Resolve(route Route, id string, now time.Time, automationCleared bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failure != nil {
		return j.failure
	}
	now = now.UTC()
	if now.IsZero() || now.Year() < 0 || now.Year() > 9999 {
		return ErrNotResolvable
	}
	row, col, ok := j.quarantine(route, id)
	if !ok {
		return ErrNotResolvable
	}
	d := j.records[row].Deliveries[col]
	if d.Event.Kind == AutomationCompleted && !automationCleared {
		return ErrNotResolvable
	}
	d.State, d.Next = "cancelled", time.Time{}
	d.ResolvedAt, d.Resolution = now, "operator reconciled"
	return j.update(row, col, d, "resolve")
}

// Release the journal lock before checking the automation store. Resolve
// checks for a unique inactive quarantine again under the write lock.
func (j *Journal) QuarantinedEvent(route Route, id string) (Event, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	row, col, ok := j.quarantine(route, id)
	if !ok || j.failure != nil {
		return Event{}, false
	}
	return j.records[row].Deliveries[col].clone().Event, true
}

func (j *Journal) quarantine(route Route, id string) (int, int, bool) {
	active := j.active[route.Subscription]
	if !validResolutionTarget(route, id) || active != nil && active.eventID == id {
		return 0, 0, false
	}
	row, col := -1, -1
	for i, r := range j.records {
		for k := range r.Deliveries {
			d := &r.Deliveries[k]
			if d.Route != route || d.Event.ID != id {
				continue
			}
			if row != -1 {
				return 0, 0, false
			}
			row, col = i, k
		}
	}
	if row == -1 {
		return 0, 0, false
	}
	d := j.records[row].Deliveries[col]
	return row, col, d.State == "quarantined" && d.Resolution == "" && d.ResolvedAt.IsZero() && d.Attempts >= 0 && d.Event.Kind != ""
}
