package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/logfmt"
)

func TestBugHuntActivityKeepsLegacyTranscriptButNotClaudeUsage(t *testing.T) {
	for _, tc := range []struct {
		agent    string
		revision int
		measured bool
	}{
		{agent: "claude"},
		{agent: "claude", revision: logfmt.ClaudeUsageRevision, measured: true},
		{agent: "pi", measured: true},
	} {
		dir := t.TempDir()
		path := EventsPath(dir, "ticket", "step", 0)
		usage := logfmt.Usage{Output: 15}
		tape := logfmt.Tape{Version: logfmt.TapeVersion, Agent: tc.agent, UsageRevision: tc.revision, Model: "m", Totals: usage,
			Events: []logfmt.Event{{Kind: "text", Text: "a readable answer", Usage: &usage}}}
		data, err := json.Marshal(tape)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, data, 0o644))
		record, err := OpenActivity(dir, "ticket", "step", 0)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, record.Close()) })
		restored, err := record.Tape()
		require.NoError(t, err)
		require.Len(t, restored.Events, 1)
		assert.Equal(t, "a readable answer", restored.Events[0].Text)
		assert.Equal(t, tc.measured, logfmt.UsageComplete(restored.Partial))
		if tc.measured {
			assert.Equal(t, usage, restored.Totals)
			assert.Equal(t, &usage, restored.Events[0].Usage)
		} else {
			assert.Zero(t, restored.Totals)
			assert.Nil(t, restored.Events[0].Usage)
		}
	}
}
