package pluginwire

import "time"

// DeliveryStatus identifies one durable delivery without exposing the event payload.
type DeliveryStatus struct {
	Subscription string    `json:"subscription"`
	Identity     string    `json:"identity"`
	EventID      string    `json:"event_id"`
	Kind         string    `json:"kind"`
	State        string    `json:"state"`
	Reason       string    `json:"reason,omitempty"`
	Attempts     int       `json:"attempts"`
	Created      time.Time `json:"created"`
	Next         time.Time `json:"next,omitzero"`
	ResolvedAt   time.Time `json:"resolved_at,omitzero"`
	Resolution   string    `json:"resolution,omitempty"`
}
