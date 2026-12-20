package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/web"
)

func indexedActivityFixture(tb testing.TB, count int) (string, logfmt.Tape) {
	tb.Helper()
	dir := tb.TempDir()
	path := session.EventsPath(dir, "tst-page", "review", 0)
	require.NoError(tb, os.MkdirAll(filepath.Dir(path), 0o700))
	tape := logfmt.Tape{Version: logfmt.TapeVersion, Agent: "pi", Totals: logfmt.Usage{Input: 42}}
	for i := range count {
		e := logfmt.Event{Kind: "tool", ID: fmt.Sprint(i), Tool: "read", ResultState: logfmt.ResultOK, Result: strings.Repeat("sample output\n", 140)}
		if i%10 == 0 {
			e = logfmt.Event{Kind: "text", Text: fmt.Sprintf("Inspect file %d", i)}
		}
		tape.Events = append(tape.Events, e)
	}
	data, err := json.Marshal(tape)
	require.NoError(tb, err)
	require.NoError(tb, os.WriteFile(path, data, 0o600))
	return dir, tape
}

func TestRecordedActivityIndex(t *testing.T) {
	dir, tape := indexedActivityFixture(t, 500)
	var cache activityIndexCache
	read := func(limit, before int) (web.ActivityInfo, error) {
		a, err := session.OpenActivity(dir, "tst-page", "review", 0)
		require.NoError(t, err)
		defer a.Close()
		var info web.ActivityInfo
		err = cache.read(a, web.ActivityQuery{Limit: limit, Before: before}, &info)
		return info, err
	}
	first, err := read(200, 0)
	require.NoError(t, err)
	require.Equal(t, tape.Events[300:], first.Tape.Events)
	require.Equal(t, 300, first.Offset)
	stat, err := os.Stat(session.EventsPath(dir, "tst-page", "review", 0))
	require.NoError(t, err)
	if file, ok := identityOf(stat); ok {
		require.NotNil(t, cache.lookup(file))
	}
	for _, tc := range []struct{ limit, before, start, end, step, prior int }{
		{1, 0, 499, 500, 490, 8},
		{200, 299, 99, 299, 90, 8},
		{200, 2, 0, 2, 0, 0},
		{1, 118, 117, 118, 110, 6},
		{0, 0, 0, 500, 0, 0},
	} {
		page, err := read(tc.limit, tc.before)
		require.NoError(t, err)
		require.Equal(t, tc.start, page.Offset)
		require.Equal(t, tc.step, page.StepStart)
		require.Equal(t, tc.prior, page.PriorReads)
		require.Equal(t, tape.Totals, page.Tape.Totals)
		require.Equal(t, tape.Events[tc.start:tc.end], page.Tape.Events)
	}
	path := session.EventsPath(dir, "tst-page", "review", 0)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(data, '!'), 0o600))
	_, err = read(1, 1)
	require.Error(t, err)
	tape.Events[0].Text = "replacement"
	writeSidecar(t, dir, "tst-page", "review", 0, tape)
	_, err = read(1, 1)
	require.NoError(t, err)
	page, err := read(1, 1)
	require.NoError(t, err)
	require.Equal(t, "replacement", page.Tape.Events[0].Text)
}

func TestMaterializedActivityIndex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pi.jsonl")
	line := `{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"check \"input\" <a> & ` + strings.Repeat("x", 1000) + `"}]}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat(line, 100)), 0o600))
	d := new(Daemon)
	out := session.EventsPath(dir, "tst-page", "review", 0)
	tape, err := d.materializeSessionEvents(path, true, out, logfmt.Usage{})
	require.NoError(t, err)
	want, err := json.Marshal(tape)
	require.NoError(t, err)
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	require.Equal(t, want, got)
	a, err := session.OpenActivity(dir, "tst-page", "review", 0)
	require.NoError(t, err)
	defer a.Close()
	if file, ok := identityOf(a.Info); ok {
		require.NotNil(t, d.activityIndexes.lookup(file))
	}
	var info web.ActivityInfo
	require.NoError(t, d.activityIndexes.read(a, web.ActivityQuery{Limit: 2, Before: 65}, &info))
	require.Equal(t, 63, info.Offset)
	require.Equal(t, tape.Events[63:65], info.Tape.Events)
}

func BenchmarkRecordedActivityPages(b *testing.B) {
	for _, n := range []int{50, 5000} {
		dir, _ := indexedActivityFixture(b, n)
		for _, tc := range []struct {
			name  string
			limit int
			cold  bool
		}{{"full", 0, false}, {"first", 200, true}, {"page", 200, false}, {"result", 1, false}} {
			b.Run(fmt.Sprintf("%d/%s", n, tc.name), func(b *testing.B) {
				cache := new(activityIndexCache)
				b.ReportAllocs()
				for b.Loop() {
					if tc.cold {
						cache = new(activityIndexCache)
					}
					a, err := session.OpenActivity(dir, "tst-page", "review", 0)
					if err != nil {
						b.Fatal(err)
					}
					err = cache.read(a, web.ActivityQuery{Limit: tc.limit}, &web.ActivityInfo{})
					a.Close()
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
