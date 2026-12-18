package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestLocalMoveWorkflowInvocation(t *testing.T) {
	for _, tc := range []struct {
		name, target, wantError              string
		interrupted, disabled, overrideBoard bool
		wantProbe, wantPost, rejectPost      bool
		wantDiskStatus                       ticket.Status
	}{
		{name: "matching daemon", interrupted: true, wantProbe: true, wantPost: true},
		{name: "daemon refuses unresolved termination", interrupted: true, wantProbe: true, wantPost: true, rejectPost: true, wantError: "previous workflow invocation is not confirmed stopped"},
		{name: "different daemon board", interrupted: true, overrideBoard: true, wantProbe: true, wantError: "does not match requested board"},
		{name: "interrupted offline", interrupted: true, disabled: true, wantError: `workflow invocation "unfinished" is unresolved`},
		{name: "ordinary move with daemon", wantDiskStatus: ticket.StatusTodo},
		{name: "ordinary move offline", disabled: true, wantDiskStatus: ticket.StatusTodo},
		{name: "other status with interrupted invocation", target: "human_review", interrupted: true, wantDiskStatus: ticket.StatusHumanReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cfgPath, ticketPath := localConditionFixture(t, t.TempDir())
			tkt, err := ticket.ParseFile(ticketPath)
			require.NoError(t, err)
			require.NoError(t, tkt.SetField("status", "open"))
			if tc.interrupted {
				require.NoError(t, tkt.SetField("invocation_id", "unfinished"))
			}
			before, err := tkt.Marshal()
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(ticketPath, before, 0o600))

			// Resolve the prefix on the selected disk board, then POST the exact ID.
			target := tc.target
			if target == "" {
				target = "todo"
			}
			args := []string{"move", "tst-cond", target}
			servedDir := filepath.Dir(ticketPath)
			if tc.overrideBoard {
				selectedDir := t.TempDir()
				ticketPath = filepath.Join(selectedDir, filepath.Base(ticketPath))
				require.NoError(t, os.WriteFile(ticketPath, before, 0o600))
				args = append(args, "--tickets-dir", selectedDir)
			}
			var probed, posted atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/config":
					probed.Store(true)
					fmt.Fprintf(w, `{"tickets_dir":%q}`, servedDir)
				case "POST /api/tickets/" + localConditionID + "/move":
					assert.True(t, probed.Load(), "verify the board before writing")
					posted.Store(true)
					var body map[string]string
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					assert.Equal(t, map[string]string{"status": "todo"}, body)
					if tc.rejectPost {
						w.WriteHeader(http.StatusConflict)
						fmt.Fprint(w, `{"error":"previous workflow invocation is not confirmed stopped"}`)
					}
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cfg, err := os.ReadFile(cfgPath)
			require.NoError(t, err)
			cfg = fmt.Appendf(cfg, "web: {host: 127.0.0.1, port: %d, enabled: %t}\n", srv.Listener.Addr().(*net.TCPAddr).Port, !tc.disabled)
			require.NoError(t, os.WriteFile(cfgPath, cfg, 0o600))

			out, diagnostics, err := runCLISeparated(t, []string{config.PathEnvVar + "=" + cfgPath}, nil, args...)
			if tc.wantError != "" {
				require.Error(t, err)
				assert.Contains(t, diagnostics, tc.wantError)
				assert.Empty(t, out)
			} else {
				require.NoError(t, err, diagnostics)
				assert.Contains(t, out, localConditionID+" moved to "+target)
			}
			assert.Equal(t, tc.wantProbe, probed.Load())
			assert.Equal(t, tc.wantPost, posted.Load())
			after, err := os.ReadFile(ticketPath)
			require.NoError(t, err)
			if tc.wantDiskStatus == "" {
				assert.Equal(t, before, after, "the CLI must not write the ticket on disk")
			} else {
				got, err := ticket.ParseBytes(after)
				require.NoError(t, err)
				assert.Equal(t, tc.wantDiskStatus, got.Status)
				assert.Equal(t, tkt.InvocationID, got.InvocationID)
			}
		})
	}
}
