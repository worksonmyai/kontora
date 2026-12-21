package event

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPluginRecoveryJournal(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0700))
	r := record{Sequence: 4}
	for _, state := range []string{"acked", "pending", "failed", "quarantined", "cancelled"} {
		route := Route{Subscription: "forge/" + state, Identity: "shared"}
		r.Deliveries = append(r.Deliveries, Delivery{Route: route, Event: Event{ID: "event-1"}, State: state})
	}
	other := Route{Subscription: "forge2/run", Identity: "shared"}
	r.Deliveries = append(r.Deliveries, Delivery{Route: other, Event: Event{ID: "event-1"}, State: "pending"})
	path := filepath.Join(dir, r.name())
	tmp := filepath.Join(dir, ".pending-42")
	require.NoError(t, os.WriteFile(tmp, []byte("unfinished"), 0600))
	write := func() []byte {
		data, err := json.Marshal(r)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, data, 0600))
		return data
	}
	write()
	rows, err := InspectUnresolved(dir, "forge")
	require.NoError(t, err)
	require.Equal(t, r.Deliveries[1:4], rows)
	r.Intent = &replacement{File: "test.md"}
	before := write()
	_, err = InspectUnresolved(dir, "forge")
	require.ErrorContains(t, err, "event-1")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.FileExists(t, tmp)
	require.NoError(t, os.WriteFile(path, append([]byte(`{"sequence":1,`), before[1:]...), 0600))
	_, err = InspectUnresolved(dir, "forge")
	require.ErrorContains(t, err, "invalid plugin journal")
}
