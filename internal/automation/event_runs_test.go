package automation

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/event"
)

func TestEventOnlyDefinition(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root, "events")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	now := instant("2024-01-01T09:00:00Z")
	spec := testSpec()
	spec.Schedule = ""
	spec.On = []Trigger{{Event: string(event.StatusChanged), From: []string{"open"}}}
	specs := map[string]Spec{"report": spec}
	require.NoError(t, s.Reconcile(specs, now))
	defs, err := s.List()
	require.NoError(t, err)
	require.Len(t, defs, 1)
	d := defs[0]
	require.True(t, d.Next.IsZero())
	require.Empty(t, d.NextRuns)
	require.Empty(t, d.ScheduleHuman)
	require.NoError(t, s.Close())
	s, err = Open(root, "events")
	require.NoError(t, err)
	require.NoError(t, s.Reconcile(specs, now.Add(time.Minute)))
	reopened, err := s.Get(d.ID)
	require.NoError(t, err)
	require.Equal(t, d, reopened)

	run, _, err := s.Allocate(d.ID, "event", "event:123", time.Time{}, time.Time{}, now, Admission{Input: json.RawMessage(`{"to":"done"}`)})
	require.NoError(t, err)
	require.Equal(t, "event", run.Trigger)
	require.True(t, run.ScheduledFor.IsZero())
	_, _, err = s.Allocate(d.ID, "schedule", "", now, now.Add(time.Hour), now)
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorIs(t, s.SetNext(d.ID, now.Add(time.Hour)), ErrValidation)

	spec.Schedule = "1h"
	require.NoError(t, s.Reconcile(map[string]Spec{"report": spec}, now))
	scheduled, err := s.Get(d.ID)
	require.NoError(t, err)
	require.Equal(t, now.Add(time.Hour), scheduled.Next)
	require.Len(t, scheduled.NextRuns, 4)
	require.NoError(t, s.Reconcile(specs, now))
	eventOnly, err := s.Get(d.ID)
	require.NoError(t, err)
	require.True(t, eventOnly.Next.IsZero())
	require.Empty(t, eventOnly.NextRuns)
}

func TestAllocateInputReplayAndIsolation(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root, "input")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	now := instant("2024-01-01T09:00:00Z")
	spec := testSpec()
	spec.On = []Trigger{{Event: string(event.StatusChanged), To: []string{"done"}}}
	require.NoError(t, s.Reconcile(map[string]Spec{"report": spec}, now))
	spec.On[0].To[0] = "cancelled"
	defs, err := s.List()
	require.NoError(t, err)
	require.Len(t, defs, 1)
	id := defs[0].ID
	defs[0].On[0].To[0] = "paused"

	input := json.RawMessage(`{ "x": 1e1000, "x": "<&>" }`)
	want := json.RawMessage(`{"x":1e1000,"x":"<&>"}`)
	allocate := func(request string, input json.RawMessage) (Run, bool, error) {
		return s.AllocateWithOptions(id, "plugin", request, time.Time{}, time.Time{}, now, AllocationOptions{Plugin: "reviewer", Input: input})
	}
	run, replay, err := allocate("call", input)
	require.NoError(t, err)
	require.False(t, replay)
	require.Equal(t, want, run.Input)
	require.Equal(t, []string{"done"}, run.Spec.On[0].To)
	input[0], run.Input[0], run.Spec.On[0].To[0] = '[', '[', "open"

	_, _, err = allocate("", want)
	require.ErrorIs(t, err, ErrValidation)
	_, _, err = s.Allocate(id, "plugin", "call", time.Time{}, time.Time{}, now, Admission{Input: want}, Admission{})
	require.ErrorIs(t, err, ErrValidation)
	_, err = s.UpdateRun(id, run.N, func(r *Run) error { r.Input[0] = '['; return nil })
	require.ErrorIs(t, err, ErrConflict)
	_, err = s.UpdateRun(id, run.N, func(r *Run) error { r.Spec.On[0].To[0] = "open"; return nil })
	require.ErrorIs(t, err, ErrConflict)

	big := json.RawMessage(`"` + strings.Repeat("<", MaxInputSize-2) + `"`)
	_, _, err = allocate("max-size", big)
	require.NoError(t, err)
	_, _, err = allocate("null", json.RawMessage(`null`))
	require.NoError(t, err)
	require.NoError(t, s.Close())
	s, err = Open(root, "input")
	require.NoError(t, err)
	got, replay, err := allocate("call", json.RawMessage(`{ "x":1e1000,"x":"<&>" }`))
	require.NoError(t, err)
	require.True(t, replay)
	require.Equal(t, run.InvocationID, got.InvocationID)
	require.Equal(t, want, got.Input)
	require.Equal(t, []string{"done"}, got.Spec.On[0].To)
	got, replay, err = allocate("max-size", big)
	require.NoError(t, err)
	require.True(t, replay)
	require.Equal(t, big, got.Input)
	for _, input := range []json.RawMessage{nil, json.RawMessage(`{"x":2}`)} {
		_, _, err := allocate("call", input)
		require.ErrorIs(t, err, ErrConflict)
	}
	_, _, err = allocate("null", nil)
	require.ErrorIs(t, err, ErrConflict)
	for _, input := range []json.RawMessage{json.RawMessage(`{`), json.RawMessage(`[] {}`), {'"', 0xff, '"'}, append(big, ' ')} {
		_, _, err := allocate("invalid", input)
		require.ErrorIs(t, err, ErrValidation)
	}
}

func TestLegacySnapshotByteIdentity(t *testing.T) {
	legacy, err := os.ReadFile(filepath.Join("testdata", "snapshot-v2.json"))
	require.NoError(t, err)
	root := t.TempDir()
	s, err := Open(root, "legacy")
	require.NoError(t, err)
	path := filepath.Join(s.dir, "state.json")
	require.NoError(t, s.Close())
	require.NoError(t, os.WriteFile(path, legacy, 0600))
	s, err = Open(root, "legacy")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	require.NoError(t, s.save(s.state))
	actual, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(legacy), string(actual))

	for _, change := range []struct{ old, new string }{
		{`"enabled":true`, `"enabled":true,"on":[{"event":"status_changed","extra":1}]`},
		{`"enabled":true`, `"enabled":true,"on":[{"Event":"status_changed"}]`},
		{`"enabled":true`, `"enabled":true,"on":[{"event":"ticket_created","event":"status_changed"}]`},
		{`"enabled":true`, `"enabled":true,"on":[{"event":"status_changed","to":[null]}]`},
		{`"enabled":true`, `"enabled":true,"on":[null]`},
		{`"enabled":true`, `"enabled":true,"on":null`},
		{`"enabled":true`, `"on":[]`},
	} {
		corrupt := bytes.Replace(legacy, []byte(change.old), []byte(change.new), 1)
		require.Error(t, decodeSnapshot(corrupt, new(snapshot)), change.new)
	}
}
