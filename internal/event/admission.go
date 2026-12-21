package event

import (
	"errors"
	"time"
	"unicode/utf8"
)

const (
	admissionWindow   = 24 * time.Hour
	maxAdmissions     = 8192
	maxAdmissionBytes = 4096
)

var ErrAdmissionConflict = errors.New("plugin event request ID already used with different input")

type admission struct {
	Scope       string    `json:"scope"`
	RequestID   string    `json:"request_id"`
	Fingerprint string    `json:"fingerprint"`
	EventID     string    `json:"event_id"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (r record) liveAdmission(now time.Time) bool {
	return r.Admission != nil && now.Before(r.Admission.ExpiresAt)
}

func (r record) validAdmission() bool {
	a := r.Admission
	if a == nil {
		return len(r.Deliveries) != 0
	}
	// Only compaction writes an empty array. A missing delivery list is invalid.
	if r.Intent != nil || r.Deliveries == nil || a.ExpiresAt.IsZero() {
		return false
	}
	size := 0
	for _, s := range []string{a.Scope, a.RequestID, a.Fingerprint, a.EventID} {
		size += len(s)
		if s == "" || size > maxAdmissionBytes || !utf8.ValidString(s) {
			return false
		}
	}
	seen := make(map[string]bool, len(r.Deliveries))
	for i := range r.Deliveries {
		d := &r.Deliveries[i]
		if d.Subscription == "" || d.Identity == "" || seen[d.Subscription] {
			return false
		}
		seen[d.Subscription] = true
		if d.Event.ID != a.EventID || d.Event.At.IsZero() || !d.Event.At.Equal(r.Deliveries[0].Event.At) {
			return false
		}
	}
	return true
}

// Admit stores the receipt and all routes in one record. Retries within 24 hours
// return the first event ID without consulting the current routes or using more slots.
func (j *Journal) Admit(scope, requestID, fingerprint string, deliveries []Delivery) (string, error) {
	return j.AdmitFunc(scope, requestID, fingerprint, func() ([]Delivery, error) { return deliveries, nil })
}

// AdmitFunc checks the receipt before validating a new payload or selecting routes.
// The caller must authenticate first. Prepare runs under the journal lock and must
// not call back into the journal.
func (j *Journal) AdmitFunc(scope, requestID, fingerprint string, prepare func() ([]Delivery, error)) (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failure != nil {
		return "", j.failure
	}
	now := time.Now().UTC()
	live := 0
	for _, r := range j.records {
		if !r.liveAdmission(now) {
			continue
		}
		live++
		a := r.Admission
		if a.Scope == scope && a.RequestID == requestID {
			if a.Fingerprint != fingerprint {
				return "", ErrAdmissionConflict
			}
			return a.EventID, nil
		}
	}
	deliveries, err := prepare()
	if err != nil {
		return "", err
	}
	// Never evict an unexpired receipt to admit new work.
	if live >= maxAdmissions || len(deliveries) > maxDeliveries {
		return "", ErrDeliveryCapacity
	}
	if len(deliveries) == 0 {
		return "", errors.New("plugin event has no deliveries")
	}
	a := &admission{
		Scope: scope, RequestID: requestID, Fingerprint: fingerprint,
		EventID: deliveries[0].Event.ID, ExpiresAt: now.Add(admissionWindow),
	}
	r := record{Admission: a, Deliveries: deliveries}
	if !r.validAdmission() {
		return "", errors.New("invalid plugin event admission")
	}
	// Bound the copies of a large payload before the journal encodes all routes.
	remaining := maxRecordBytes
	for i := range deliveries {
		remaining -= len(deliveries[i].Event.Data)
		if remaining < 0 {
			return "", errors.New("plugin delivery record too large")
		}
	}
	if err := j.appendLocked(r, nil); err != nil {
		return "", err
	}
	return a.EventID, nil
}
