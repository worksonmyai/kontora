package pluginwire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/event"
)

type EventPublisher interface {
	Emit(context.Context, EmitRequest) (EventAcceptance, error)
}

type EmitRequest struct {
	Topic     string          `json:"topic"`
	RequestID string          `json:"request_id"`
	Data      json.RawMessage `json:"data"`
}

type EventAcceptance struct {
	EventID string `json:"event_id"`
}

var eventRequestID = regexp.MustCompile(`^[A-Za-z0-9:._-]{1,128}$`)

// The host checks data against the publisher's contract before admission.
func (r EmitRequest) Validate() error {
	switch {
	case !ValidTopic(r.Topic):
		return errors.New("invalid or reserved topic")
	case !eventRequestID.MatchString(r.RequestID):
		return errors.New("request_id must contain 1 to 128 ASCII letters, digits or characters from :._-")
	case len(r.Data) > MaxResultDataBytes:
		return errors.New("data exceeds 32 KiB")
	case r.Data.Kind() != '{' || !r.Data.IsValid():
		return errors.New("data must be a JSON object")
	}
	return nil
}

func lifecycleEvent(name string) bool {
	switch event.Kind(name) {
	case event.TicketCreated, event.StatusChanged, event.WorktreeRemoved, event.TicketUpdated, event.NoteAdded, event.WorktreeCreated,
		event.StageStarted, event.StageCompleted, event.StageFailed, event.WaitEntered, event.WaitReleased, event.WorkflowCompleted,
		event.OutputsPublished, event.AutomationCompleted:
		return true
	}
	return false
}

func ValidTopic(name string) bool {
	return ValidLocalID(name) && !lifecycleEvent(name) && name != "stage_start" && name != "stage_end"
}

func (d Descriptor) ValidateEventDeclarations() error {
	if d.Topics != nil && d.APIVersion != 2 {
		return errors.New("topics require API 2")
	}
	for _, name := range slices.Sorted(maps.Keys(d.Topics)) {
		if !ValidTopic(name) {
			return fmt.Errorf("invalid or reserved topic %q", name)
		}
		if err := d.Topics[name].Validate(); err != nil {
			return fmt.Errorf("topics[%q]: %w", name, err)
		}
	}
	for i, s := range d.Subscriptions {
		if err := s.Validate(); err != nil {
			return fmt.Errorf("subscriptions[%d] (%s): %w", i+1, s.ID, err)
		}
		if s.Topic == "" {
			continue
		}
		if _, ok := d.Topics[s.Topic]; !ok {
			return fmt.Errorf("subscription %q: undeclared topic %q", s.ID, s.Topic)
		}
		if !slices.Contains(d.Permissions, "events.subscribe:"+s.Topic) {
			return fmt.Errorf("subscription %q requires permission events.subscribe:%s", s.ID, s.Topic)
		}
	}
	for _, permission := range d.Permissions {
		kind, name, _ := strings.Cut(permission, ":")
		if kind == "events.publish" || kind == "events.subscribe" {
			if _, ok := d.Topics[name]; !ok {
				return fmt.Errorf("permission %q refers to undeclared topic %q", permission, name)
			}
		}
	}
	return nil
}
