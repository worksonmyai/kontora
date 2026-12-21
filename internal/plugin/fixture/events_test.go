package fixture_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/fixture"
)

func TestFixtureEmitShapes(t *testing.T) {
	const request = `{"topic":"build","request_id":"ci:1","data":{"commit":"abc"}}`
	const result = `{"event_id":"event-1"}`
	for _, tc := range []struct{ name, request, result, want string }{
		{"reserved", `{"topic":"note_added","request_id":"ci:1","data":{}}`, result, "reserved topic"},
		{"missing ID", `{"topic":"build","data":{}}`, result, "request_id"},
		{"invalid ID", `{"topic":"build","request_id":"ci 1","data":{}}`, result, "request_id"},
		{"array", `{"topic":"build","request_id":"ci:1","data":[]}`, result, "JSON object"},
		{"extra field", `{"topic":"build","request_id":"ci:1","data":{},"target":"other"}`, result, "unknown"},
		{"empty acceptance", request, `{}`, "event_id"},
		{"empty event ID", request, `{"event_id":""}`, "event_id"},
		{"invalid acceptance", request, `{"event_id":123}`, "event_id"},
		{"extra result field", request, `{"event_id":"a","status":"done"}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := fmt.Sprintf(`{"version":2,"steps":[{"method":"action","expect":[{"op":"events.emit","request":%s,"result":%s}]}]}`, tc.request, tc.result)
			seq, err := fixture.LoadSequence(writeFixture(t, data))
			require.NoError(t, err)
			err = seq.Begin(seq.Steps[0])
			require.ErrorContains(t, err, "fixture expectation 1: events.emit")
			require.ErrorContains(t, err, tc.want)
		})
	}
}
