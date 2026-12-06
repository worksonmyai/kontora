package automation

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/event"
)

func testSpec() Spec {
	return Spec{Name: "Nightly report", Prompt: "Report {{ .Automation.Name }}", Path: "~/missing-repo", Agent: "pi", Schedule: "0 3 * * *", Enabled: true}
}

func TestSpecDefaultsAndValidation(t *testing.T) {
	s := testSpec().Normalize()
	require.Equal(t, "UTC", s.Timezone)
	require.Equal(t, "worktree", s.Workspace)
	require.Equal(t, "skip", s.Overlap)
	require.Equal(t, "30m", s.Timeout)
	require.Equal(t, s, s.Normalize())
	require.NoError(t, s.Validate())
	cases := []struct {
		name   string
		change func(*Spec)
	}{
		{"name", func(s *Spec) { s.Name = " " }},
		{"prompt", func(s *Spec) { s.Prompt = "" }},
		{"path", func(s *Spec) { s.Path = "\x00bad" }},
		{"agent", func(s *Spec) { s.Agent = "" }},
		{"model", func(s *Spec) { s.Model = "bad\nmodel" }},
		{"workspace", func(s *Spec) { s.Workspace = "ticket" }},
		{"overlap", func(s *Spec) { s.Overlap = "parallel" }},
		{"timeout", func(s *Spec) { s.Timeout = "-1s" }},
		{"zero timeout", func(s *Spec) { s.Timeout = "0s" }},
		{"schedule", func(s *Spec) { s.Schedule = "@hourly" }},
		{"timezone", func(s *Spec) { s.Timezone = "Local" }},
		{"long prompt", func(s *Spec) { s.Prompt = strings.Repeat("a", 65537) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { s := testSpec(); tc.change(&s); require.ErrorIs(t, s.Validate(), ErrValidation) })
	}
	for _, key := range []string{"nightly", "nightly-report", "job2", "a"} {
		require.NoError(t, ValidateKey(key))
	}
	for _, key := range []string{"", "../job", "job_1", "-job", "Job", "job-", "a--b"} {
		require.True(t, errors.Is(ValidateKey(key), ErrValidation))
	}
}

func TestTriggers(t *testing.T) {
	statusChanged := Trigger{Event: string(event.StatusChanged), From: []string{"open"}, To: []string{"my_status"}, Project: "kontora"}
	created := Trigger{Event: string(event.TicketCreated)}
	removed := Trigger{Event: string(event.WorktreeRemoved)}
	for _, tc := range []struct {
		name, schedule, timezone, wantErr string
		on                                []Trigger
	}{
		{name: "event only", timezone: "America/New_York", on: []Trigger{statusChanged, created, removed}},
		{name: "scheduled and event", schedule: "5m", on: []Trigger{statusChanged}},
		{name: "no trigger", wantErr: "a schedule or on trigger is required"},
		{name: "blank event", on: []Trigger{{}}, wantErr: "unknown event"},
		{name: "unknown event", on: []Trigger{{Event: "unknown"}}, wantErr: "unknown event"},
		{name: "invalid timezone without schedule", timezone: "Local", on: []Trigger{created}, wantErr: "timezone"},
		{name: "invalid schedule with event", schedule: "@hourly", on: []Trigger{created}, wantErr: "cron"},
		{name: "from filter on worktree removal", on: []Trigger{{Event: removed.Event, From: []string{"open"}}}, wantErr: "only valid for status_changed"},
		{name: "to filter on ticket creation", on: []Trigger{{Event: created.Event, To: []string{"open"}}}, wantErr: "only valid for status_changed"},
		{name: "invalid status filter", on: []Trigger{{Event: statusChanged.Event, To: []string{""}}}, wantErr: "invalid status filter"},
		{name: "trigger limit", on: slices.Repeat([]Trigger{created}, 16)},
		{name: "too many triggers", on: slices.Repeat([]Trigger{created}, 17), wantErr: "at most 16"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := testSpec()
			spec.Schedule, spec.Timezone, spec.On = tc.schedule, tc.timezone, tc.on
			err := spec.Validate()
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrValidation)
				require.ErrorContains(t, err, tc.wantErr)
			}
		})
	}
}

func TestSpecNormalizesEmptyTriggers(t *testing.T) {
	spec := testSpec()
	spec.On = []Trigger{}
	require.Nil(t, spec.Normalize().On)
	require.True(t, spec.Equal(testSpec()))
	spec.On = []Trigger{{Event: string(event.StatusChanged), To: []string{}, From: []string{}}}
	normalized := spec.Normalize()
	require.Nil(t, normalized.On[0].To)
	require.Nil(t, normalized.On[0].From)
	require.NotNil(t, spec.On[0].To)
	require.True(t, normalized.Equal(spec.Normalize()))
	normalized.On[0].From = []string{"open"}
	require.False(t, normalized.Equal(spec.Normalize()))
	data, err := json.Marshal(normalized.On[0])
	require.NoError(t, err)
	require.JSONEq(t, `{"event":"status_changed","from":["open"]}`, string(data))
}

func TestDefinitionJSONEmbedsSpec(t *testing.T) {
	data, err := json.Marshal(Definition{Spec: testSpec(), ID: "aut-test", Key: "nightly"})
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.Contains(t, fields, "name")
	require.Contains(t, fields, "prompt")
	require.NotContains(t, fields, "Spec")
	require.NotContains(t, fields, "instructions")
	require.NotContains(t, fields, "deleted")
	require.JSONEq(t, `null`, string(fields["success_rate"]))
}
