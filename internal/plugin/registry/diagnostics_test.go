package registry

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestDiagnosticsKeepsBoundedIndependentSnapshots(t *testing.T) {
	r := newRegistry(t, "", nil)
	r.Replace(map[string]Spec{"ci": callbackSpec(t, callbackScript)})
	for range recentLogLimit + 1 {
		_, err := r.Action(t.Context(), "ci/run", pluginwire.ActionInput{})
		require.NoError(t, err)
	}
	row := r.Diagnostics()[0]
	require.Len(t, row.Logs, recentLogLimit)
	require.Equal(t, "action: ok", row.Logs[0].Message)
	row.Logs[0].Message = "replaced"
	row.Grants[0] = "replaced"
	row.Permissions[0] = "replaced"
	current := r.Diagnostics()[0]
	require.Equal(t, "action: ok", current.Logs[0].Message)
	require.Equal(t, "state.write", current.Grants[0])
	require.Equal(t, "state.read", current.Permissions[0])
}
