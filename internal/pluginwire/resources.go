package pluginwire

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func ValidateRequestID(id string) error {
	if len(id) > 128 || strings.TrimSpace(id) == "" || strings.ContainsAny(id, "\r\n\x00") {
		return &ResourceError{Code: "invalid", Message: "request_id must contain 1 to 128 bytes"}
	}
	return nil
}

type ResourceWrite struct {
	ID        string                     `json:"id"`
	Source    string                     `json:"source"`
	Revision  string                     `json:"revision"`
	RequestID string                     `json:"request_id"`
	Options   map[string]json.RawMessage `json:",embed"`
	Note      struct {
		Text   string `json:"text"`
		Body   string `json:"body"`
		Parent string `json:"parent"`
	} `json:"-"`
}

// The host supplies any generated creation ID before this check.
func DecodeResourceWrite(op string, input json.RawMessage) (ResourceWrite, error) {
	var r ResourceWrite
	if op == "tickets.create" {
		r.Source = "primary"
	}
	if err := jsonv2.Unmarshal(input, &r); err != nil {
		return r, err
	}
	if err := ValidateRequestID(r.RequestID); err != nil {
		return r, err
	}
	if r.Source == "" {
		return r, errors.New("source is required")
	}
	if r.Source != "primary" {
		return r, &ResourceError{Code: "denied", Message: "secondary sources are read-only"}
	}
	if op == "tickets.create" {
		if r.ID != "" || r.Revision != "" {
			return r, errors.New("creation does not accept id or revision")
		}
		return r, nil
	}
	if strings.TrimSpace(r.ID) == "" || strings.TrimSpace(r.Revision) == "" {
		return r, errors.New("id and revision are required")
	}
	if !strings.HasPrefix(op, "automations.") && !ticket.IsSafeID(r.ID) {
		return r, errors.New("invalid ticket id")
	}
	if op == "tickets.note" {
		if err := r.DecodeOptions(&r.Note); err != nil {
			return r, err
		}
		if _, present := r.Options["body"]; present {
			if _, present := r.Options["text"]; present {
				return r, errors.New("body and text cannot be combined")
			}
			r.Note.Text = r.Note.Body
		}
		if strings.TrimSpace(r.Note.Text) == "" {
			return r, errors.New("a note body is required")
		}
	}
	return r, nil
}

func (r ResourceWrite) DecodeOptions(options any) error {
	for name, raw := range r.Options {
		if string(raw) == "null" {
			return fmt.Errorf("%s cannot be null", name)
		}
	}
	data, err := jsonv2.Marshal(r.Options)
	if err != nil {
		return err
	}
	return jsonv2.Unmarshal(data, options, jsonv2.RejectUnknownMembers(true))
}

// ResourcePermissions is also the allowlist for the worker protocol.
func ResourcePermissions(op string) (grant string, mutation bool) {
	switch op {
	case "tickets.get", "tickets.list", "tickets.query":
		return "tickets.read", false
	case "tickets.create", "tickets.update", "tickets.depend", "tickets.undepend", "tickets.link", "tickets.unlink", "tickets.parent", "tickets.pause", "tickets.note":
		return "tickets.write", true
	case "tickets.run", "tickets.schedule", "tickets.retry", "tickets.complete_review":
		return "tickets.run", true
	case "runs.get", "runs.list", "runs.outputs", "runs.activity", "runs.cost":
		return "runs.read", false
	case "workflows.get", "workflows.waits", "workflows.history":
		return "workflows.read", false
	case "workflows.release":
		return "workflows.release", true
	case "automations.get", "automations.list", "automations.history":
		return "automations.read", false
	case "automations.run", "automations.stop":
		return "automations.run", true
	case "projects.list", "pipelines.list", "agents.list":
		return "config.read", false
	default:
		return "", false
	}
}
