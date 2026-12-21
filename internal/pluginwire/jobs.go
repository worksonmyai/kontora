package pluginwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type JobDescriptor struct {
	Name string `json:"name"`
}

// JobStatus excludes arguments, checkpoints and provider diagnostics even for authenticated readers.
type JobStatus struct {
	ID        string `json:"id"`
	RequestID string `json:"request_id"`
	Plugin    string `json:"plugin"`
	Job       string `json:"job"`
	Status    string `json:"status"`
	Attempt   int    `json:"attempt"`
	Progress  string `json:"progress,omitempty"`
	Result    string `json:"result,omitempty"`
}

type JobInput struct {
	Args       json.RawMessage `json:"args"`
	Checkpoint json.RawMessage `json:"checkpoint,omitempty"`
	Attempt    int             `json:"attempt"`
}

type JobStep struct {
	Checkpoint json.RawMessage `json:"checkpoint,omitempty"`
	Progress   string          `json:"progress,omitempty"`
	Result     string          `json:"result,omitempty"`
}

func (s JobStep) Validate() error {
	if (s.Checkpoint != nil) == (s.Result != "") {
		return errors.New("job step requires exactly one of checkpoint or result")
	}
	if s.Checkpoint != nil {
		if len(s.Checkpoint) > MaxResultDataBytes {
			return fmt.Errorf("job checkpoint exceeds %d bytes", MaxResultDataBytes)
		}
		if s.Checkpoint.Kind() != '{' || !s.Checkpoint.IsValid() {
			return errors.New("job checkpoint must be a JSON object")
		}
	}
	if s.Progress != "" && !validCallbackText(s.Progress) {
		return fmt.Errorf("job progress must be plain text of at most %d characters", MaxCommandTextRunes)
	}
	if s.Result != "" && (len(s.Result) > MaxResultDataBytes || strings.TrimSpace(s.Result) == "" || !plainDisplayText(strings.ReplaceAll(s.Result, "\n", " "))) {
		return fmt.Errorf("job result must be nonblank plain text of at most %d bytes", MaxResultDataBytes)
	}
	return nil
}

func (d Descriptor) validateJobs() error {
	jobs := make(map[string]bool, len(d.Jobs))
	for _, job := range d.Jobs {
		if !ValidLocalID(job.Name) {
			return fmt.Errorf("invalid job name %q", job.Name)
		}
		if jobs[job.Name] {
			return fmt.Errorf("duplicate job name %q", job.Name)
		}
		jobs[job.Name] = true
	}
	for _, c := range d.Commands {
		if c.Job == "" {
			continue
		}
		if !jobs[c.Job] {
			return fmt.Errorf("command %q: unknown job %q", c.ID, c.Job)
		}
		if err := c.Validate(); err != nil {
			return fmt.Errorf("command %q: %w", c.ID, err)
		}
	}
	if len(jobs) != 0 {
		switch {
		case d.APIVersion != 2:
			return errors.New("jobs require API 2")
		case !slices.Contains(d.RequiredFeatures, "jobs"):
			return errors.New("jobs require jobs in required_features")
		case !slices.Contains(d.Permissions, "jobs.run"):
			return errors.New("jobs require jobs.run in permissions")
		}
	}
	return nil
}
