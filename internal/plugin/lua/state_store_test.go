package lua

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func stateStores(t *testing.T, run func(*testing.T, Options)) {
	t.Helper()
	for _, backend := range []string{"disk", "memory"} {
		t.Run(backend, func(t *testing.T) {
			o := Options{StateVersion: 1, FixtureClock: &FixtureClock{Now: time.Unix(0, 123)}}
			if backend == "disk" {
				o.StateDir = t.TempDir()
			} else {
				memory, err := NewMemoryState(nil)
				require.NoError(t, err)
				o.MemoryState = memory
			}
			run(t, o)
		})
	}
}

func TestStateStoreExpiryAndSnapshot(t *testing.T) {
	stateStores(t, func(t *testing.T, o Options) {
		ctx := t.Context()
		changes := 0
		o.Host = &stateTestHost{changed: func() { changes++ }}
		scan := func(o Options, prefix, want string) {
			t.Helper()
			got, err := o.AccessState(ctx, "scan", prefix, nil, nil)
			require.NoError(t, err)
			require.JSONEq(t, want, string(got))
		}
		scan(o, "", `[]`)
		_, err := o.AccessState(ctx, "batch", "", []byte(`[
			{"op":"set","key":"ab","value":[false],"ttl":60},
			{"op":"set","key":"aa","value":null},
			{"op":"set","key":"a","value":"gone"},
			{"op":"delete","key":"a"},
			{"op":"set","key":"b","value":1,"ttl":1},
			{"op":"set","key":"b","value":2}
		]`), nil)
		require.NoError(t, err)
		require.Equal(t, 1, changes)
		const before = `[{"key":"aa","value":null},{"key":"ab","value":[false]}]`
		o.FixtureClock.Now = o.FixtureClock.Now.Add(60*time.Second - time.Nanosecond)
		scan(o, "a", before)
		snap, err := o.StateSnapshot(ctx)
		require.NoError(t, err)
		view := o
		view.MemoryState = snap
		o.FixtureClock.Now = o.FixtureClock.Now.Add(time.Nanosecond)
		scan(o, "", `[{"key":"aa","value":null},{"key":"b","value":2}]`)
		value, err := o.AccessState(ctx, "get", "ab", nil, nil)
		require.NoError(t, err)
		require.Nil(t, value)
		_, err = o.AccessState(ctx, "update", "ab", []byte(`1`), []byte(`[false]`))
		require.ErrorIs(t, err, ErrStateChanged)
		_, err = view.AccessState(ctx, "batch", "", []byte(`[{"op":"delete","key":"aa"}]`), nil)
		require.ErrorContains(t, err, "read-only")
		require.Equal(t, 1, changes)
		_, err = o.AccessState(ctx, "update", "ab", []byte(`3`), nil)
		require.NoError(t, err)
		scan(o, "ab", `[{"key":"ab","value":3}]`)
		scan(view, "a", before)
		require.Equal(t, 2, changes)
	})
}

func TestStateStoreAtomicValidation(t *testing.T) {
	stateStores(t, func(t *testing.T, o Options) {
		ctx := t.Context()
		changes := 0
		o.Host = &stateTestHost{changed: func() { changes++ }}
		_, err := o.AccessState(ctx, "set", "x", []byte(`1`), nil)
		require.NoError(t, err)
		for _, invalid := range []string{
			`{"op":"delete","key":"x","value":null}`,
			`{"op":"delete","key":"x","ttl":1}`,
			`{"op":"set","key":"x","value":1,"ttl":0}`,
			`{"op":"set","key":"x","value":1,"ttl":null}`,
			`{"op":"set","key":"x","value":1,"ttl":1.5}`,
			`{"op":"set","key":"x","value":1,"ttl":31536001}`,
			`{"op":"set","key":"x","value":1,"extra":true}`,
			`{"op":"set","key":"x","value":9007199254740992}`,
			`{"op":"set","key":"x"}`,
			`{"op":"delete","key":""}`,
			`{"op":"delete","key":"x","key":"y"}`,
			`{"op":"get","key":"x"}`,
			`null`,
		} {
			_, err = o.AccessState(ctx, "batch", "", []byte(`[{"op":"delete","key":"x"},`+invalid+`]`), nil)
			require.Error(t, err, invalid)
		}
		for _, invalid := range []string{`null`, `{}`, `[] []`, `[` + strings.Repeat(`{"op":"delete","key":"x"},`, 256) + `{"op":"delete","key":"x"}]`, strings.Repeat(" ", maxBatchBytes) + `[]`} {
			_, err = o.AccessState(ctx, "batch", "", []byte(invalid), nil)
			require.Error(t, err)
		}
		_, err = o.AccessState(ctx, "set", strings.Repeat("x", maxStateKeyBytes+1), []byte(`1`), nil)
		require.ErrorContains(t, err, "key")
		_, err = o.AccessState(ctx, "set", "x", []byte(`"`+strings.Repeat("a", maxStateValueBytes)+`"`), nil)
		require.ErrorContains(t, err, "value exceeds")
		require.Equal(t, 1, changes)
		value, err := o.AccessState(ctx, "get", "x", nil, nil)
		require.NoError(t, err)
		require.JSONEq(t, `1`, string(value))
	})
}

func TestStateStoreQuotaRollback(t *testing.T) {
	stateStores(t, func(t *testing.T, o Options) {
		ctx := t.Context()
		changes := 0
		o.Host = &stateTestHost{changed: func() { changes++ }}
		value := `"` + strings.Repeat("a", maxStateValueBytes-2) + `"`
		for i := range 7 {
			_, err := o.AccessState(ctx, "set", fmt.Sprint(i), []byte(value), nil)
			require.NoError(t, err)
		}
		_, err := o.AccessState(ctx, "batch", "", []byte(`[{"op":"set","key":"x","value":true},{"op":"set","key":"7","value":`+value+`}]`), nil)
		require.ErrorContains(t, err, "state exceeds")
		require.Equal(t, 7, changes)
		got, err := o.AccessState(ctx, "get", "x", nil, nil)
		require.NoError(t, err)
		require.Nil(t, got)
		_, err = o.AccessState(ctx, "batch", "", []byte(`[{"op":"set","key":"7","value":`+value+`},{"op":"delete","key":"0"}]`), nil)
		require.NoError(t, err)
		require.Equal(t, 8, changes)
	})
}

func TestStateStoreKeyQuota(t *testing.T) {
	stateStores(t, func(t *testing.T, o Options) {
		ctx := t.Context()
		for i := 0; i < maxStateKeys; i += maxBatchOps {
			batch := make([]map[string]any, maxBatchOps)
			for j := range batch {
				batch[j] = map[string]any{"op": "set", "key": fmt.Sprint(i + j), "value": true, "ttl": 1}
			}
			data, err := json.Marshal(batch)
			require.NoError(t, err)
			_, err = o.AccessState(ctx, "batch", "", data, nil)
			require.NoError(t, err)
		}
		_, err := o.AccessState(ctx, "set", "overflow", []byte(`true`), nil)
		require.ErrorContains(t, err, "4096 keys")
		o.FixtureClock.Now = o.FixtureClock.Now.Add(time.Second)
		_, err = o.AccessState(ctx, "set", "new", []byte(`true`), nil)
		require.NoError(t, err)
		got, err := o.AccessState(ctx, "scan", "", nil, nil)
		require.NoError(t, err)
		require.JSONEq(t, `[{"key":"new","value":true}]`, string(got))
	})
}

func TestStateMigrationBackupAndRollback(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "state")
	require.NoError(t, CheckStateVersion(ctx, dir, 2))
	info, err := InspectState(ctx, dir)
	require.NoError(t, err)
	require.False(t, info.Exists)
	require.NoDirExists(t, dir)
	require.NoError(t, os.Mkdir(dir, 0o700))
	path := stateFilePath(dir)
	original := []byte(" {\n  \"version\": 9, \"expires\": null, \"values\": [true], \"x\": 0\n}\n")
	require.NoError(t, os.WriteFile(path, original, 0o600))
	info, err = InspectState(ctx, dir)
	require.NoError(t, err)
	require.Equal(t, StateInfo{Exists: true, Keys: 4, Bytes: int64(len(original))}, info)
	require.ErrorContains(t, CheckStateVersion(ctx, dir, 2), "stored state version 0")
	_, err = MigrateState(ctx, dir, 1, 2, []byte(`[]`))
	require.ErrorContains(t, err, "stored state version 0")
	_, err = MigrateState(ctx, dir, 0, 2, []byte(`[{"op":"set","key":"x"}]`))
	require.Error(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	backup, err := MigrateState(ctx, dir, 0, 2, []byte(`[{"op":"delete","key":"x"},{"op":"set","key":"new","value":false}]`))
	require.NoError(t, err)
	data, err := os.ReadFile(backup)
	require.NoError(t, err)
	require.Equal(t, original, data)
	stat, err := os.Stat(backup)
	require.NoError(t, err)
	require.Zero(t, stat.Mode().Perm()&0o077)
	require.NoError(t, CheckStateVersion(ctx, dir, 2))
	versioned := Options{StateDir: dir, StateVersion: 2}
	got, err := versioned.AccessState(ctx, "scan", "", nil, nil)
	require.NoError(t, err)
	require.JSONEq(t, `[{"key":"expires","value":null},{"key":"new","value":false},{"key":"values","value":[true]},{"key":"version","value":9}]`, string(got))
	migrated, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, byte('['), migrated[0])
	legacy := Options{StateDir: dir}
	for _, op := range []string{"get", "set", "delete"} {
		_, err := legacy.AccessState(ctx, op, "new", []byte(`2`), nil)
		require.ErrorContains(t, err, "stored state version 2")
	}
	_, err = legacy.StateSnapshot(ctx)
	require.ErrorContains(t, err, "stored state version 2")
	second, err := MigrateState(ctx, dir, 2, 3, []byte(`[]`))
	require.NoError(t, err)
	require.NotEqual(t, backup, second)
	data, err = os.ReadFile(second)
	require.NoError(t, err)
	require.Equal(t, migrated, data)
	require.NoError(t, os.Rename(backup, path))
	require.NoError(t, CheckStateVersion(ctx, dir, 0))
}

func TestStateStoreUnknownEnvelopeStaysInPlace(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := stateFilePath(dir)
	for _, data := range []string{
		`[{"version":1,"values":{"x":1},"future":{}}]`,
		`[{"version":1,"values":{"x":1}},{"version":2,"values":{}}]`,
		`[{"version":1,"values":{},"expires":{"x":"2024-01-01T00:00:00Z"}}]`,
		`[{"version":0,"values":{}}]`,
		`[{"version":1,"values":{}}] {}`,
	} {
		require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
		for _, version := range []int{0, 1} {
			o := Options{StateDir: dir, StateVersion: version}
			require.Error(t, CheckStateVersion(ctx, dir, version))
			_, err := o.AccessState(ctx, "set", "x", []byte(`true`), nil)
			require.Error(t, err)
		}
		_, err := MigrateState(ctx, dir, 1, 2, []byte(`[]`))
		require.Error(t, err)
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, data, string(got))
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 1)
	}
}

func TestStateMigrationLockAndInspection(t *testing.T) {
	dir := t.TempDir()
	o := Options{StateDir: dir, StateVersion: 2, FixtureClock: &FixtureClock{Now: time.Unix(0, 0)}}
	_, err := o.AccessState(t.Context(), "batch", "", []byte(`[{"op":"set","key":"old","value":null,"ttl":1}]`), nil)
	require.NoError(t, err)
	lock, err := lockStateDir(t.Context(), dir)
	require.NoError(t, err)
	defer lock.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err = MigrateState(ctx, dir, 2, 3, []byte(`[]`))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	info, err := InspectState(t.Context(), dir)
	require.NoError(t, err)
	require.Equal(t, 2, info.Version)
	require.Equal(t, 1, info.Expired)
	require.Zero(t, info.Keys)
	value, err := o.AccessState(t.Context(), "get", "old", nil, nil)
	require.NoError(t, err)
	require.Equal(t, "null", string(value))
}
