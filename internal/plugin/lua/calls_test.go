package lua

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

func TestProbe(t *testing.T) {
	p, _ := loadFixture(t, "build.lua", Options{Name: "test-ci"})
	for _, tc := range []struct {
		job       string
		result    ProbeResult
		wantErr   string
		permanent bool
		after     time.Duration
	}{
		{job: "pass", result: ProbeResult{Port: "pass", Summary: "instance abc", Output: "2026-01-02T03:04:05Z"}},
		{job: "fail", result: ProbeResult{Port: "fail", Summary: "instance abc", Output: "2026-01-02T03:04:05Z"}},
		{job: "wait"},
		{job: "retry result", result: ProbeResult{RetryAfter: 250 * time.Millisecond}},
		{job: "permanent", wantErr: "repository not found", permanent: true},
		{job: "retry", wantErr: "rate limited", after: 30 * time.Second},
		{job: "error", wantErr: "CI unavailable"},
		{job: "raised table", wantErr: "raised table"},
		{job: "raised null", wantErr: "raised k.json.null"},
		{job: "raised userdata", wantErr: "raised userdata"},
		{job: "caught JSON error", result: ProbeResult{Summary: "new"}},
		{job: "typo", wantErr: `invalid result from handler defined here:`},
		{job: "uppercase", wantErr: `unknown object member name "PORT"`},
		{job: "wrong type", wantErr: "invalid result"},
		{job: "null summary", wantErr: `result field "summary" must not be null`},
		{job: "cycle", wantErr: "cannot encode a cyclic table"},
		{job: "unknown port", wantErr: `undeclared port "timeout"`},
		{job: "bad retry", wantErr: "retry_after must be a nonnegative duration"},
	} {
		t.Run(tc.job, func(t *testing.T) {
			in := probeInput(tc.job)
			in.Mode = "test-ci/build"
			got, err := p.Probe(t.Context(), in)
			if tc.wantErr == "" {
				require.NoError(t, err)
				assert.Equal(t, tc.result, got)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
			assert.Regexp(t, `build\.lua:\d+:`, err.Error())
			var luaErr *glua.ApiError
			assert.NotErrorAs(t, err, &luaErr)
			if tc.job == "typo" {
				assert.ErrorContains(t, err, `unknown object member name "prot"`)
			}
			if tc.permanent {
				assert.ErrorContains(t, err, "build.lua:28:")
			}
			var callErr *CallError
			require.ErrorAs(t, err, &callErr)
			assert.Equal(t, tc.permanent, callErr.Permanent)
			assert.Equal(t, tc.after, callErr.RetryAfter)
		})
	}
}

func TestDeliver(t *testing.T) {
	p, _ := loadFixture(t, "build.lua", Options{})
	for _, tc := range []struct{ text, want string }{
		{"passed", ""}, {"fail", "channel removed"}, {"invalid", "deliver must not return a result"},
		{"returns error", "deliver must not return a result"}, {"returns nil", "deliver must not return a result"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			ch := Channel{Type: "ci/post", Secret: "token", Settings: json.RawMessage(`{"thread":false}`)}
			event := pluginwire.Event{Ticket: "ticket-1", Text: tc.text, At: fixtureTime()}
			err := p.Deliver(t.Context(), ch, event)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
			var callErr *CallError
			require.ErrorAs(t, err, &callErr)
			assert.Equal(t, tc.text == "fail", callErr.Permanent)
		})
	}
}

func TestDoctor(t *testing.T) {
	p, _ := loadFixture(t, "build.lua", Options{})
	for _, tc := range []struct {
		url  string
		rows []pluginwire.DoctorRow
		want string
	}{
		{url: "test", rows: []pluginwire.DoctorRow{{Level: "ok", Name: "endpoint", Detail: "test"}}},
		{url: "empty", rows: []pluginwire.DoctorRow{}},
		{url: "bad", want: `unknown object member name "details"`},
	} {
		t.Run(tc.url, func(t *testing.T) {
			rows, err := p.Doctor(t.Context(), PluginContext{Settings: json.RawMessage(fmt.Sprintf(`{"api_url":%q}`, tc.url))})
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.rows, rows)
		})
	}
}

func TestDoctorRowValidation(t *testing.T) {
	for _, tc := range []struct{ name, row, wantErr string }{
		{"missing name", `{level='ok', detail=''}`, "name must be a nonempty string"},
		{"empty name", `{level='ok', name='', detail=''}`, "name must be a nonempty string"},
		{"missing detail", `{level='warn', name='result'}`, "detail must be a string"},
		{"null detail", `{level='warn', name='result', detail=k.json.null}`, `field "detail" must not be null`},
		{"numeric detail", `{level='warn', name='result', detail=42}`, `within "/detail"`},
		{"missing level", `{name='result', detail=''}`, `unknown level ""`},
		{"unknown level", `{level='info', name='result', detail=''}`, `unknown level "info"`},
		{"empty detail", `{level='FaIL', name='result', detail=''}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "doctor.lua"
			source := `local k = require('kontora')
return k.plugin {name='ci', doctor=function()
  return {{level='ok', name='first', detail='valid'}, ` + tc.row + `}
end}`
			p, _, err := Load(t.Context(), scriptFS(path, source), path, Options{})
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
			rows, err := p.Doctor(t.Context(), PluginContext{})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.ErrorContains(t, err, "doctor row 2:")
				assert.Nil(t, rows)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []pluginwire.DoctorRow{
				{Level: "ok", Name: "first", Detail: "valid"},
				{Level: "FaIL", Name: "result", Detail: ""},
			}, rows)
		})
	}
}

func TestProbeResetsState(t *testing.T) {
	for _, tc := range []struct {
		job  string
		want string
	}{
		{"spin", context.DeadlineExceeded.Error()}, {"log", "Go panic: test logger panic"},
		{"native", "Go panic: native function failed"}, {"native coroutine", "Go panic: native function failed"},
	} {
		t.Run(tc.job, func(t *testing.T) {
			logger := slog.New(slog.NewTextHandler(logWriter(func([]byte) (int, error) {
				panic("test logger panic")
			}), nil))
			p, _ := loadFixture(t, "build.lua", Options{Logger: logger})
			L := p.vm.L
			L.SetGlobal("native_panic", L.NewFunction(func(*glua.LState) int { panic("native function failed") }))
			first, err := p.Probe(t.Context(), probeInput("counter"))
			require.NoError(t, err)
			require.Equal(t, "1", first.Summary)

			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			started := time.Now()
			_, err = p.Probe(ctx, probeInput(tc.job))
			require.ErrorContains(t, err, tc.want)
			assert.Regexp(t, `build\.lua:\d+:`, err.Error())
			if tc.job == "spin" {
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Less(t, time.Since(started), time.Second)
			}
			var callErr *CallError
			require.ErrorAs(t, err, &callErr)
			assert.False(t, callErr.Permanent)

			next, err := p.Probe(t.Context(), probeInput("counter"))
			require.NoError(t, err)
			assert.Equal(t, "1", next.Summary)
		})
	}
}

func TestProbeCallsSerialize(t *testing.T) {
	p, _ := loadFixture(t, "build.lua", Options{})
	type answer struct {
		result ProbeResult
		err    error
	}
	start := make(chan struct{})
	done := make(chan answer, 3)
	for range 3 {
		go func() {
			<-start
			r, err := p.Probe(t.Context(), probeInput("counter"))
			done <- answer{r, err}
		}()
	}
	close(start)
	var results []string
	for range 3 {
		a := <-done
		require.NoError(t, a.err)
		results = append(results, a.result.Summary)
	}
	assert.ElementsMatch(t, []string{"1", "2", "3"}, results)
}

func TestProbeQueueDeadline(t *testing.T) {
	inCall, resume := make(chan struct{}), make(chan struct{})
	defer close(resume)
	logger := slog.New(slog.NewTextHandler(logWriter(func(b []byte) (int, error) {
		close(inCall)
		<-resume
		return len(b), nil
	}), nil))
	p, _ := loadFixture(t, "build.lua", Options{Logger: logger})
	done := make(chan error, 1)
	go func() {
		_, err := p.Probe(t.Context(), probeInput("log"))
		done <- err
	}()
	select {
	case <-inCall:
	case err := <-done:
		t.Fatalf("probe finished before entering the logger: %v", err)
	case <-time.After(time.Second):
		t.Fatal("probe did not enter the logger")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := p.Probe(ctx, probeInput("counter"))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	select {
	case resume <- struct{}{}:
	case <-time.After(time.Second):
		t.Fatal("logger did not wait for resume")
	}
	require.NoError(t, <-done)
	r, err := p.Probe(t.Context(), probeInput("counter"))
	require.NoError(t, err)
	assert.Equal(t, "2", r.Summary, "timing out in the queue must not discard the active state")
}

func TestBlockedLogDoesNotHoldPlugin(t *testing.T) {
	inLog, release := make(chan struct{}), make(chan struct{})
	var entered sync.Once
	defer close(release)
	logger := slog.New(slog.NewTextHandler(logWriter(func(b []byte) (int, error) {
		entered.Do(func() { close(inLog) })
		<-release
		return len(b), nil
	}), nil))
	p, _ := loadFixture(t, "build.lua", Options{Logger: logger})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Probe(ctx, probeInput("log"))
		done <- err
	}()
	select {
	case <-inLog:
	case <-time.After(time.Second):
		t.Fatal("probe did not enter the logger")
	}
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("canceled probe still waits for the logger")
	}
	nextCtx, nextCancel := context.WithTimeout(t.Context(), time.Second)
	defer nextCancel()
	next, err := p.Probe(nextCtx, probeInput("log"))
	require.NoError(t, err)
	assert.Equal(t, "1", next.Summary)
}

func TestProbeRejectsChangedDescriptorOnReset(t *testing.T) {
	t.Setenv("KONTORA_LUA_TEST_PORT", "pass")
	path := "reset.lua"
	p, _, err := Load(t.Context(), scriptFS(path, `
		local k = require('kontora')
		local port = os.getenv('KONTORA_LUA_TEST_PORT')
		return k.plugin {name = 'ci', waits = {{mode = 'build', default_poll = '1s', ports = {port},
			probe = function(input)
				if input.settings.job == 'spin' then while true do end end
				return {port = port}
			end}}}
	`), path, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err = p.Probe(ctx, probeInput("spin"))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	t.Setenv("KONTORA_LUA_TEST_PORT", "fail")
	_, err = p.Probe(t.Context(), probeInput("counter"))
	require.ErrorContains(t, err, "descriptor changed during VM reset; reload the plugin")
	t.Setenv("KONTORA_LUA_TEST_PORT", "pass")
	result, err := p.Probe(t.Context(), probeInput("counter"))
	require.NoError(t, err)
	assert.Equal(t, "pass", result.Port)
}

func TestCoroutinesUseCurrentCallContext(t *testing.T) {
	for _, tc := range []struct{ name, call string }{
		{"resume", `function(run) local ok, r = coroutine.resume(thread, run); assert(ok, r); return r end`},
		{"wrap", `coroutine.wrap(body)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := `
				local k = require('kontora')
				local function body(run)
					while true do
						if run then while true do end end
						run = coroutine.yield({summary = tostring(k.duration('2m'))})
					end
				end
				local thread = coroutine.create(body)
				local call = ` + tc.call + `
				return k.plugin {name = 'ci', waits = {{mode = 'build', default_poll = '1s',
					probe = function(input) return call(input.settings.job == 'spin') end}}}
			`
			p, _, err := Load(t.Context(), scriptFS("coroutine.lua", source), "coroutine.lua", Options{})
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
			for range 2 {
				r, err := p.Probe(t.Context(), probeInput("first"))
				require.NoError(t, err)
				assert.Equal(t, "120", r.Summary)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			_, err = p.Probe(ctx, probeInput("spin"))
			require.ErrorIs(t, err, context.DeadlineExceeded)
			r, err := p.Probe(t.Context(), probeInput("first"))
			require.NoError(t, err)
			assert.Equal(t, "120", r.Summary)
		})
	}
}

func TestCoroutineResults(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantErr string
		permanent           bool
		after               time.Duration
	}{
		{name: "resume native values", body: `local ok, n = coroutine.resume(coroutine.create(math.abs), -7); assert(ok and n == 7)`},
		{name: "wrap native values", body: `assert(coroutine.wrap(math.abs)(-7) == 7)`},
		{name: "wrap no results", body: `assert(select('#', coroutine.wrap(k.log.info)('message')) == 0)`},
		{name: "wrapped permanent", body: `return invoke(function() error(k.permanent('cannot continue')) end)`, wantErr: "cannot continue", permanent: true},
		{name: "wrapped retry", body: `return invoke(function() error(k.retry_after('30s', 'try again')) end)`, wantErr: "try again", after: 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "coroutine.lua"
			source := `local k = require('kontora')
local function invoke(body) return coroutine.wrap(body)() end
return k.plugin {name = 'ci', waits = {{mode = 'build', default_poll = '1s', probe = function()
` + tc.body + `
end}}}`
			p, _, err := Load(t.Context(), scriptFS(path, source), path, Options{})
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, p.Close(context.Background())) })
			_, err = p.Probe(t.Context(), probeInput(""))
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
			assert.ErrorContains(t, err, "coroutine.lua:4:")
			var callErr *CallError
			require.ErrorAs(t, err, &callErr)
			assert.Equal(t, tc.permanent, callErr.Permanent)
			assert.Equal(t, tc.after, callErr.RetryAfter)
		})
	}
}

type logWriter func([]byte) (int, error)

func (f logWriter) Write(b []byte) (int, error) { return f(b) }

func probeInput(job string) ProbeInput {
	return ProbeInput{Mode: "build", Settings: json.RawMessage(fmt.Sprintf(`{"job":%q}`, job)),
		Plugin: PluginContext{Instance: "instance"}, Commit: "abc", EnteredAt: fixtureTime()}
}

func fixtureTime() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
