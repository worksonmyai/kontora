package ticket

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunTriggerChain(t *testing.T) {
	for _, tc := range []struct{ name, field string }{
		{"missing", ""},
		{"invalid", "run_trigger: unknown"},
		{"other ticket", "run_trigger: {ticket_id: other, status: todo, chain: [old]}"},
		{"prior status", "run_trigger: {ticket_id: task, status: done, chain: [old]}"},
		{"inherited", "<<: {run_trigger: {ticket_id: task, status: todo, chain: [old]}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tk, err := ParseBytes([]byte("---\nid: task\nstatus: todo\n" + tc.field + "\n---\n"))
			require.NoError(t, err)
			require.Empty(t, tk.RunTriggerChain())
			chain := []string{"automation-a", "plugin:checks"}
			require.NoError(t, tk.SetRunTriggerChain(chain))
			data, err := tk.Marshal()
			require.NoError(t, err)
			tk, err = ParseBytes(data)
			require.NoError(t, err)
			require.Equal(t, chain, tk.RunTriggerChain())
			require.NoError(t, tk.SetRunTriggerChain(nil))
			require.Empty(t, tk.RunTriggerChain())
		})
	}
}
