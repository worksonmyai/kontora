package logfmt

import (
	"encoding/json"
	"fmt"
	"io"
)

// TapeMetadata is the cost-relevant prefix of a stored tape. Usage can be
// unmeasured even when the model and transcript are still readable.
type TapeMetadata struct {
	Model      string
	Usage      *Usage
	ModelUsage map[string]Usage
}

// ReadTapeMetadata stops before the event list. The total is usable only if
// all four token categories were measured and the tape's accounting is current.
func ReadTapeMetadata(r io.Reader) (TapeMetadata, error) {
	dec := json.NewDecoder(r)
	open, err := dec.Token()
	if err != nil {
		return TapeMetadata{}, err
	}
	if open != json.Delim('{') {
		return TapeMetadata{}, fmt.Errorf("tape is not a JSON object")
	}
	var (
		metadata      TapeMetadata
		version       int
		usageRevision int
		agent         string
		totals        json.RawMessage
		byModel       map[string]json.RawMessage
		partial       []string
	)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return TapeMetadata{}, err
		}
		if key == "events" {
			if version == TapeVersion && (agent != "claude" || usageRevision == ClaudeUsageRevision) && UsageComplete(partial) {
				metadata.Usage = decodeUsage(totals)
				if byModel != nil {
					metadata.ModelUsage = make(map[string]Usage, len(byModel))
					for model, raw := range byModel {
						u := decodeUsage(raw)
						if u == nil {
							clear(metadata.ModelUsage)
							break
						}
						metadata.ModelUsage[model] = *u
					}
				}
			}
			break
		}
		var target any
		switch key {
		case "version":
			target = &version
		case "agent":
			target = &agent
		case "usage_revision":
			target = &usageRevision
		case "model":
			target = &metadata.Model
		case "totals":
			target = &totals
		case "model_usage":
			target = &byModel
		case "partial":
			target = &partial
		default:
			target = new(json.RawMessage)
		}
		if err := dec.Decode(target); err != nil {
			return TapeMetadata{}, fmt.Errorf("read tape field %q: %w", key, err)
		}
	}
	if metadata.Model == "<synthetic>" {
		metadata.Model = ""
	}
	return metadata, nil
}

// HideLegacyClaudeUsage removes untrustworthy figures while preserving the
// historical transcript, which may be the only copy after session cleanup.
func (t *Tape) HideLegacyClaudeUsage() {
	if t.Agent != "claude" || t.UsageRevision == ClaudeUsageRevision {
		return
	}
	if UsageComplete(t.Partial) {
		t.Partial = append(t.Partial, PartialUsage)
	}
	t.Totals = Usage{}
	t.ModelUsage = nil
	if t.Model == "<synthetic>" {
		t.Model = ""
	}
	for i := range t.Events {
		t.Events[i].Usage = nil
	}
}

func decodeUsage(raw json.RawMessage) *Usage {
	var u struct {
		Input       *int `json:"input"`
		Output      *int `json:"output"`
		CacheCreate *int `json:"cache_create"`
		CacheRead   *int `json:"cache_read"`
	}
	if json.Unmarshal(raw, &u) != nil || u.Input == nil || u.Output == nil || u.CacheCreate == nil || u.CacheRead == nil {
		return nil
	}
	return &Usage{Input: *u.Input, Output: *u.Output, CacheCreate: *u.CacheCreate, CacheRead: *u.CacheRead}
}
