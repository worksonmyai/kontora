package fixture

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func (step Step) validateJob(grants []string, expect []expectation) error {
	if !slices.Contains(grants, "jobs.run") {
		return errors.New("job fixture requires jobs.run")
	}
	var input pluginwire.JobInput
	if err := jsonv2.Unmarshal(step.Input, &input, jsonv2.RejectUnknownMembers(true)); err != nil || input.Args.Kind() != '{' || input.Attempt < 1 {
		return errors.New("job input requires an args object, positive attempt and optional checkpoint")
	}
	if input.Checkpoint != nil {
		if err := (pluginwire.JobStep{Checkpoint: input.Checkpoint}).Validate(); err != nil {
			return err
		}
	}
	if step.Result != nil {
		var result pluginwire.JobStep
		if err := jsonv2.Unmarshal(step.Result, &result, jsonv2.RejectUnknownMembers(true)); err != nil {
			return errors.New("invalid job step result")
		}
		if err := result.Validate(); err != nil {
			return err
		}
	}
	for _, call := range expect {
		req, _ := call.request.(map[string]any)
		provider, _ := req["provider"].(string)
		if call.op != "http.request" || !slices.Contains(grants, "provider.http:"+provider) ||
			(req["method"] != "GET" && req["method"] != "HEAD") || req["body"] != "" {
			return errors.New("job fixtures can only expect GET or HEAD requests to granted providers without a body")
		}
	}
	return nil
}

// The runner checks the actual components, ticket scope and command references
// against the selected descriptor. Here check the expected wire shape and the
// host-supplied page independently of the package.
func (step Step) validateView(grants []string) error {
	if step.Result != nil {
		var response pluginwire.ViewResponse
		if err := jsonv2.Unmarshal(step.Result, &response, jsonv2.RejectUnknownMembers(true)); err != nil || response.Components == nil {
			return errors.New("invalid expected view response; supply a components array")
		}
	}
	var input struct {
		Page    json.RawMessage   `json:"page"`
		Tickets []json.RawMessage `json:"tickets"`
	}
	if err := jsonv2.Unmarshal(step.Input, &input); err != nil {
		return errors.New("invalid view input")
	}
	if input.Page == nil {
		return nil
	}
	if !slices.Contains(grants, "tickets.read") {
		return errors.New("paged view fixture requires tickets.read")
	}
	// Distinguish an empty query or a total of zero from missing fields.
	var page struct {
		Query    *pluginwire.PageQuery `json:"query"`
		Next     string                `json:"next"`
		Snapshot string                `json:"snapshot"`
		Total    *int                  `json:"total"`
	}
	if err := jsonv2.Unmarshal(input.Page, &page, jsonv2.RejectUnknownMembers(true)); err != nil || page.Query == nil || page.Snapshot == "" ||
		page.Total == nil || *page.Total < len(input.Tickets) || len(input.Tickets) > pluginwire.MaxViewPageSize {
		return errors.New("invalid view page query, snapshot, total or ticket count")
	}
	if page.Query.Sort != "" {
		return (pluginwire.ViewQuery{PageSize: 1, Sort: []string{page.Query.Sort}}).Validate()
	}
	return nil
}
