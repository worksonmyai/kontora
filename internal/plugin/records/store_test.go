package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

var issues = Key{Owner: "tracker", Package: "issue-tracker", Dataset: "work", Collection: "issues"}

func contract(version int, extra ...pluginwire.Field) pluginwire.Contract {
	return pluginwire.Contract{Version: version, Fields: append([]pluginwire.Field{
		{Name: "title", Type: "string", Required: true}, {Name: "status", Type: "string"}, {Name: "rank", Type: "int"},
	}, extra...)}
}

func publishNow(commit func() error) error { return commit() }

func openStore(t *testing.T, root string) *Store {
	t.Helper()
	s, err := Open(root, "/boards/one")
	require.NoError(t, err)
	return s
}

func create(t *testing.T, s *Store, id, data string, link ...TicketRef) *Record {
	t.Helper()
	r, err := s.Put(t.Context(), issues, contract(1), Put{ID: id, Create: true, Data: json.RawMessage(data), Link: link}, publishNow)
	require.NoError(t, err)
	return r
}

func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var failure *pluginwire.ResourceError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, code, failure.Code, failure.Message)
}

func snapshotFile(s *Store) string { return filepath.Join(s.dir, issues.Scope()+".json") }

func TestStoreRevisions(t *testing.T) {
	root := filepath.Join(t.TempDir(), "records")
	s := openStore(t, root)
	empty, err := s.Load(issues, contract(1))
	require.NoError(t, err)
	require.Empty(t, empty.Records)
	require.NoDirExists(t, root, "reads create nothing")

	const id = "org/repo#1 ../x"
	first := create(t, s, id, `{"title":"one"}`)
	_, err = s.Put(t.Context(), issues, contract(1), Put{ID: id, Create: true, Data: json.RawMessage(`{"title":"two"}`)}, publishNow)
	requireCode(t, err, "conflict")
	second, err := s.Put(t.Context(), issues, contract(1), Put{ID: id, Revision: first.Revision, Data: json.RawMessage(`{"title":"two"}`)}, publishNow)
	require.NoError(t, err)
	require.Equal(t, first.Created, second.Created)
	requireCode(t, s.Delete(t.Context(), issues, contract(1), id, first.Revision, publishNow), "conflict")
	require.NoError(t, s.Delete(t.Context(), issues, contract(1), id, second.Revision, publishNow))
	third := create(t, s, id, `{"title":"two"}`)
	require.NotEqual(t, second.Revision, third.Revision)
	_, err = s.Put(t.Context(), issues, contract(1), Put{ID: id, Revision: second.Revision, Data: json.RawMessage(`{"title":"three"}`)}, publishNow)
	requireCode(t, err, "conflict")

	reopened, err := openStore(t, root).Load(issues, contract(1))
	require.NoError(t, err)
	got, ok := reopened.Get(id)
	require.True(t, ok)
	require.Equal(t, third.Revision, got.Revision)
	info, err := os.Stat(snapshotFile(s))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	entries, err := os.ReadDir(s.dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "record IDs and temporary files leave no other paths")
}

func TestStoreSimultaneousUpdates(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "records"))
	first := create(t, s, "a", `{"title":"one"}`)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = s.Put(t.Context(), issues, contract(1), Put{ID: "a", Revision: first.Revision, Data: json.RawMessage(`{"title":"next"}`)}, publishNow)
		})
		wg.Go(func() {
			_, err := s.Load(issues, contract(1))
			require.NoError(t, err)
		})
	}
	wg.Wait()
	succeeded := 0
	for _, err := range errs {
		if err == nil {
			succeeded++
			continue
		}
		requireCode(t, err, "conflict")
	}
	require.Equal(t, 1, succeeded)
}

func TestStoreRejectedChanges(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "records"))
	first := create(t, s, "a", `{"title":"one"}`, TicketRef{"kon-1", "g"})
	before, err := s.Load(issues, contract(1))
	require.NoError(t, err)
	stored, err := os.ReadFile(snapshotFile(s))
	require.NoError(t, err)
	many := make([]TicketRef, pluginwire.MaxRecordTickets)
	for i := range many {
		many[i] = TicketRef{fmt.Sprintf("kon-x%d", i), "g"}
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		name, data, code string
		ctx              context.Context
		link, unlink     []TicketRef
		publish          Publish
		is               error
	}{
		{name: "unknown field", data: `{"title":"x","state":"y"}`, code: "invalid"},
		{name: "wrong type", data: `{"title":"x","rank":"1"}`, code: "invalid"},
		{name: "missing field", data: `{}`, code: "invalid"},
		{name: "ticket quota", data: `{"title":"x"}`, link: many, code: "invalid"},
		{name: "unknown reference", data: `{"title":"x"}`, unlink: []TicketRef{{"kon-1", "older"}}, code: "invalid"},
		{name: "refused publication", data: `{"title":"x"}`, publish: func(func() error) error { return errRefused }, is: errRefused},
		{name: "cancelled", data: `{"title":"x"}`, ctx: cancelled, is: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, publish := tc.ctx, tc.publish
			if ctx == nil {
				ctx = t.Context()
			}
			if publish == nil {
				publish = publishNow
			}
			_, err := s.Put(ctx, issues, contract(1), Put{ID: "a", Revision: first.Revision, Data: json.RawMessage(tc.data), Link: tc.link, Unlink: tc.unlink}, publish)
			if tc.is != nil {
				require.ErrorIs(t, err, tc.is)
			} else {
				requireCode(t, err, tc.code)
			}
			after, err := s.Load(issues, contract(1))
			require.NoError(t, err)
			require.Same(t, before, after)
			data, err := os.ReadFile(snapshotFile(s))
			require.NoError(t, err)
			require.Equal(t, stored, data)
			entries, err := os.ReadDir(s.dir)
			require.NoError(t, err)
			require.Len(t, entries, 1)
		})
	}
}

var errRefused = errors.New("refused")

func TestStoreQuota(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "records"))
	create(t, s, "seed", `{"title":"one"}`)
	base, err := s.Load(issues, contract(1))
	require.NoError(t, err)
	seed := base.Records[0]
	fill := func(n int, data string) {
		next := *base
		next.Records = nil
		for i := range n {
			r := *seed
			r.ID, r.Data = fmt.Sprintf("r%05d", i), json.RawMessage(data)
			next.Records = append(next.Records, &r)
		}
		encoded, err := json.Marshal(&next)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(snapshotFile(s), encoded, 0o600))
	}
	fill(MaxRecords, `{"title":"x"}`)
	_, err = s.Put(t.Context(), issues, contract(1), Put{ID: "z", Create: true, Data: json.RawMessage(`{"title":"x"}`)}, publishNow)
	requireCode(t, err, "invalid")
	require.ErrorContains(t, err, "4096 records")

	large := `{"title":"` + strings.Repeat("x", 30<<10) + `"}`
	fill(135, large)
	for i := range 10 {
		if _, err = s.Put(t.Context(), issues, contract(1), Put{ID: fmt.Sprintf("z%d", i), Create: true, Data: json.RawMessage(large)}, publishNow); err != nil {
			break
		}
	}
	requireCode(t, err, "invalid")
	require.ErrorContains(t, err, "4 MiB")
	_, err = s.Load(issues, contract(1))
	require.NoError(t, err)
}

func TestStoreInterruptedWrites(t *testing.T) {
	root := filepath.Join(t.TempDir(), "records")
	s := openStore(t, root)
	first := create(t, s, "a", `{"title":"one"}`)
	require.NoError(t, os.WriteFile(filepath.Join(s.dir, tempPrefix+"1"), []byte(`{"format":1,`), 0o600))
	s = openStore(t, root)
	snapshot, err := s.Load(issues, contract(1))
	require.NoError(t, err)
	require.Len(t, snapshot.Records, 1)
	entries, err := os.ReadDir(s.dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)

	// Lose the directory between the rename and its sync.
	_, err = s.Put(t.Context(), issues, contract(1), Put{ID: "a", Revision: first.Revision, Data: json.RawMessage(`{"title":"two"}`)}, func(commit func() error) error {
		if err := commit(); err != nil {
			return err
		}
		return os.Rename(s.dir, s.dir+".moved")
	})
	require.ErrorIs(t, err, ErrPublished)
	require.NoError(t, os.Rename(s.dir+".moved", s.dir))
	snapshot, err = s.Load(issues, contract(1))
	require.NoError(t, err)
	require.JSONEq(t, `{"title":"two"}`, string(snapshot.Records[0].Data))
}

func TestStoreReopen(t *testing.T) {
	text := pluginwire.Field{Type: "string"}
	for _, tc := range []struct {
		name, parent string
		extra        []pluginwire.Field
	}{
		{name: "empty string default", extra: []pluginwire.Field{{Name: "note", Type: "string", Default: ""}}},
		{name: "empty list default", extra: []pluginwire.Field{{Name: "labels", Type: "list", Items: &text, Default: []any{}}}},
		{name: "unmatched bracket in path", parent: "a[b"},
		{name: "matched brackets in path", parent: "a[b]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := filepath.Join(t.TempDir(), tc.parent)
			require.NoError(t, os.MkdirAll(parent, 0o700))
			root := filepath.Join(parent, "records")
			s := openStore(t, root)
			declared := contract(1, tc.extra...)
			_, err := s.Put(t.Context(), issues, declared, Put{ID: "a", Create: true, Data: json.RawMessage(`{"title":"one"}`)}, publishNow)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(s.dir, tempPrefix+"1"), nil, 0o600))

			snapshot, err := openStore(t, root).Load(issues, declared)
			require.NoError(t, err)
			require.Len(t, snapshot.Records, 1)
			entries, err := os.ReadDir(s.dir)
			require.NoError(t, err)
			require.Len(t, entries, 1)
		})
	}
}

func TestStoreUnusableSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(t *testing.T, path string)
	}{
		{"truncated", "corrupt", func(t *testing.T, path string) { require.NoError(t, os.WriteFile(path, []byte(`{"format":1`), 0o600)) }},
		{"empty", "corrupt", func(t *testing.T, path string) { require.NoError(t, os.Truncate(path, 0)) }},
		{"newer format", "format 2 is not supported", replaceIn(`"format":1`, `"format":2,"extra":true`)},
		{"unknown member", "corrupt", replaceIn(`"format":1`, `"format":1,"extra":true`)},
		{"invalid data", "corrupt", replaceIn(`"title":"one"`, `"title":7`)},
		{"missing revision", "corrupt", replaceIn(`"id":"a","revision":"`, `"id":"a","revision":"","x":"`)},
		{"copied dataset", "different board, dataset or owner", replaceIn(`"dataset":"work"`, `"dataset":"home"`)},
		{"copied board", "different board, dataset or owner", replaceIn(`"board":"`, `"board":"0`)},
		{"other package", `belongs to package "other"`, replaceIn(`"package":"issue-tracker"`, `"package":"other"`)},
		{"missing", "missing", func(t *testing.T, path string) { require.NoError(t, os.Rename(path, path+".old")) }},
		{"directory", "unavailable", func(t *testing.T, path string) {
			require.NoError(t, os.Rename(path, path+".old"))
			require.NoError(t, os.Mkdir(path, 0o700))
		}},
		{"symlink", "unavailable", func(t *testing.T, path string) {
			require.NoError(t, os.Rename(path, path+".old"))
			require.NoError(t, os.Symlink(path+".old", path))
		}},
		{"shared mode", "unavailable", func(t *testing.T, path string) { require.NoError(t, os.Chmod(path, 0o644)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t, filepath.Join(t.TempDir(), "records"))
			create(t, s, "a", `{"title":"one"}`)
			tc.change(t, snapshotFile(s))
			_, err := s.Load(issues, contract(1))
			var failure *SnapshotError
			require.ErrorAs(t, err, &failure)
			require.ErrorContains(t, err, "collection tracker/issues")
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), s.dir)
			_, err = s.Put(t.Context(), issues, contract(1), Put{ID: "b", Create: true, Data: json.RawMessage(`{"title":"x"}`)}, publishNow)
			require.ErrorAs(t, err, &failure, "a write must not replace an unusable snapshot")
		})
	}
}

func replaceIn(old, replacement string) func(*testing.T, string) {
	return func(t *testing.T, path string) {
		t.Helper()
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Contains(t, string(data), old)
		require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(data), old, replacement, 1)), 0o600))
	}
}

func TestStoreIsolationAndUpgrade(t *testing.T) {
	root := filepath.Join(t.TempDir(), "records")
	s := openStore(t, root)
	create(t, s, "a", `{"title":"one"}`)
	for _, key := range []Key{
		{Owner: "other", Package: issues.Package, Dataset: "work", Collection: "issues"},
		{Owner: "tracker", Package: issues.Package, Dataset: "home", Collection: "issues"},
		{Owner: "tracker", Package: issues.Package, Dataset: "work", Collection: "builds"},
	} {
		snapshot, err := s.Load(key, contract(1))
		require.NoError(t, err)
		require.Empty(t, snapshot.Records, "%v", key)
	}
	other, err := Open(root, "/boards/two")
	require.NoError(t, err)
	snapshot, err := other.Load(issues, contract(1))
	require.NoError(t, err)
	require.Empty(t, snapshot.Records)
	replaced := issues
	replaced.Package = "another-tracker"
	_, err = s.Load(replaced, contract(1))
	require.ErrorContains(t, err, `belongs to package "issue-tracker"`)

	upgraded := contract(2, pluginwire.Field{Name: "url", Type: "string"})
	snapshot, err = s.Load(issues, upgraded)
	require.NoError(t, err)
	require.Len(t, snapshot.Records, 1)
	_, err = s.Load(issues, pluginwire.Contract{Version: 2, Fields: contract(1).Fields[:1]})
	require.ErrorContains(t, err, "stored contract version 1 is incompatible with declared version 2")
	_, err = s.Put(t.Context(), issues, upgraded, Put{ID: "b", Create: true, Data: json.RawMessage(`{"title":"two","url":"u"}`)}, publishNow)
	require.NoError(t, err)
	_, err = openStore(t, root).Load(issues, contract(1))
	require.ErrorContains(t, err, "stored contract version 2 is incompatible with declared version 1")
}

func TestSnapshotSelect(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "records"))
	one, two := TicketRef{"kon-1", "g1"}, TicketRef{"kon-2", "g2"}
	create(t, s, "d", `{"title":"d","status":"open","rank":10}`, one, two)
	create(t, s, "b", `{"title":"b","status":"open","rank":9}`, two)
	create(t, s, "c", `{"title":"c","status":"open","rank":9}`)
	create(t, s, "a", `{"title":"a","status":"closed"}`)
	snapshot, err := s.Load(issues, contract(1))
	require.NoError(t, err)
	exported := pluginwire.Contract{Version: 1, Fields: contract(1).Fields[1:]}
	for _, tc := range []struct{ name, query, want string }{
		{"all", `{}`, "a b c d"},
		{"numeric order", `{"sort":{"key":"rank"}}`, "b c d a"},
		{"descending", `{"sort":{"key":"rank","desc":true}}`, "d b c a"},
		{"status", `{"filters":[{"key":"status","equals":"open"}],"sort":{"key":"rank"}}`, "b c d"},
		{"no value", `{"filters":[{"key":"rank","present":false}]}`, "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var req pluginwire.QueryRecordsRequest
			require.NoError(t, json.Unmarshal([]byte(tc.query), &req))
			rows, err := snapshot.Select(exported, req, nil)
			require.NoError(t, err)
			require.Equal(t, tc.want, ids(rows))
		})
	}
	for ref, want := range map[TicketRef]string{one: "d", two: "b d", {"kon-1", "g2"}: ""} {
		rows, err := snapshot.Select(exported, pluginwire.QueryRecordsRequest{}, &ref)
		require.NoError(t, err)
		require.Equal(t, want, ids(rows), "%v", ref)
	}
	_, err = snapshot.Select(exported, pluginwire.QueryRecordsRequest{Sort: &pluginwire.TicketFieldSort{Key: "title"}}, nil)
	require.ErrorContains(t, err, `cannot filter or sort by "title"`)
	r, _ := snapshot.Get("d")
	data, err := r.Project(exported)
	require.NoError(t, err)
	require.JSONEq(t, `{"status":"open","rank":10}`, string(data))

	// Removing one reference leaves the other.
	_, err = s.Put(t.Context(), issues, contract(1), Put{ID: "d", Revision: r.Revision, Data: r.Data, Unlink: []TicketRef{one}}, publishNow)
	require.NoError(t, err)
	snapshot, err = s.Load(issues, contract(1))
	require.NoError(t, err)
	rows, err := snapshot.Select(exported, pluginwire.QueryRecordsRequest{}, &one)
	require.NoError(t, err)
	require.Empty(t, rows)
	rows, err = snapshot.Select(exported, pluginwire.QueryRecordsRequest{}, &two)
	require.NoError(t, err)
	require.Equal(t, "b d", ids(rows))
}

func ids(rows []*Record) string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return strings.Join(out, " ")
}
