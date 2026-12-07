package lua

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yuin/gopher-lua/pm"
)

func TestJSONModule(t *testing.T) {
	p, _ := loadFixture(t, "modules.lua", Options{})
	for _, tc := range []struct{ name, job, input, want, wantErr string }{
		{name: "object", job: "object", want: `{}`},
		{name: "array", job: "array", want: `[]`},
		{name: "null", job: "null", want: `{"x":null}`},
		{name: "null identity", job: "null identity", want: `{"field":null}`},
		{name: "values", job: "decode", input: `{"foo":[null,true,6.25,"text",[],{}]}`, want: `{"foo":[null,true,6.25,"text",[],{}]}`},
		{name: "scalar", job: "decode", input: `false`, want: `false`},
		{name: "invalid JSON", job: "decode", input: `{}[]`, wantErr: "invalid character"},
		{name: "function", job: "non JSON", wantErr: "cannot encode Lua function"},
		{name: "mixed keys", job: "mixed keys", wantErr: "array keys must be consecutive integers starting at 1"},
		{name: "holes", job: "array holes", wantErr: "array keys must be consecutive integers starting at 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := ProbeInput{Mode: "build", Settings: json.RawMessage(fmt.Sprintf(`{"job":%q,"payload":%q}`, tc.job, tc.input))}
			r, err := p.Probe(t.Context(), in)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, r.Output)
		})
	}
}

func TestPatternMatcherChecksContextWhileMatching(t *testing.T) {
	src := []byte(strings.Repeat("a", 1000) + "b")
	got, err := pm.FindContext(t.Context(), "b", src, 0, 1)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, 1000, got[0].Capture(0))

	ctx := &matcherContext{Context: t.Context(), checks: 20}
	got, err = pm.FindContext(ctx, "b", src, 0, 1)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, got)
}

type matcherContext struct {
	context.Context
	checks int
}

func (c *matcherContext) Err() error {
	c.checks--
	if c.checks <= 0 {
		return context.Canceled
	}
	return c.Context.Err()
}

func TestRemainingTime(t *testing.T) {
	p := loadHostProbe(t, Options{}, `return {summary = tostring(k.remaining_time())}`)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	before := time.Until(deadline).Seconds()
	got, err := hostProbe(ctx, t, p, nil)
	after := time.Until(deadline).Seconds()
	require.NoError(t, err)
	seconds, err := strconv.ParseFloat(got.Summary, 64)
	require.NoError(t, err)
	require.GreaterOrEqual(t, seconds, after)
	require.LessOrEqual(t, seconds, before)
}

func TestRemainingTimeRejectsLoad(t *testing.T) {
	const path = "budget.lua"
	_, _, err := Load(t.Context(), scriptFS(path, `require('kontora').remaining_time()`), path, Options{})
	require.ErrorContains(t, err, "k.remaining_time is only available during a call")
}

func TestLogAndDuration(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p, _ := loadFixture(t, "modules.lua", Options{Logger: logger})
	r, err := p.Probe(t.Context(), probeInput("duration"))
	require.NoError(t, err)
	assert.Equal(t, "120.25", r.Summary)
	_, err = p.Probe(t.Context(), probeInput("log"))
	require.NoError(t, err)
	for _, tc := range []struct{ job, want string }{
		{"bad duration", `k.duration expects a duration string such as "30s"; got "30"`},
		{"array attributes", "log attributes must be a Lua table with string keys, not an array"},
	} {
		t.Run(tc.job, func(t *testing.T) {
			_, err := p.Probe(t.Context(), probeInput(tc.job))
			require.ErrorContains(t, err, tc.want)
		})
	}

	var entries []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		delete(entry, "time")
		entries = append(entries, entry)
	}
	assert.Equal(t, []map[string]any{
		{"level": "DEBUG", "msg": "debug", "attempt": float64(3), "locations": []any{"one", "two"}},
		{"level": "INFO", "msg": "info", "ok": true},
		{"level": "WARN", "msg": "warn"},
		{"level": "ERROR", "msg": "error"},
		{"level": "INFO", "msg": "printed\t42\ttrue"},
	}, entries)
}
