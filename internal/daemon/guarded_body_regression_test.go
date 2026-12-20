package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestDaemonGuardedBodyHTTPUsesFreshBody(t *testing.T) {
	h := newHarness(t)
	d := h.newDaemon(h.cfg)
	const id = "guarded"
	const original = "# Reviewed\r\n\n## Notes\n\n**2026-08-08**\n\nolder note\n## Later\nkeep  \r\n"
	path := h.writeTicket(id+".md", "---\nid: "+id+"\nstatus: open\n---\n"+original)
	d.installTicketLocked(id, newTicketState(h.readTask(id+".md"), path))
	stop, err := d.startWebServer(config.Web{Enabled: new(true), Host: "127.0.0.1"}, nil)
	require.NoError(t, err)
	t.Cleanup(stop)
	addr := d.webAddr.Load()
	require.NotNil(t, addr)
	request := func(method, path string, body any) (int, []byte) {
		t.Helper()
		var input io.Reader
		if body != nil {
			data, err := json.Marshal(body)
			require.NoError(t, err)
			input = bytes.NewReader(data)
		}
		r, err := http.NewRequestWithContext(t.Context(), method, "http://"+*addr+path, input)
		require.NoError(t, err)
		if input != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(r)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, data
	}

	code, data := request(http.MethodGet, "/api/ticket/"+id, nil)
	require.Equal(t, http.StatusOK, code, string(data))
	var reviewed web.TicketInfo
	require.NoError(t, json.Unmarshal(data, &reviewed))
	assert.Equal(t, original, reviewed.Body)
	assert.Equal(t, ticket.BodyHash(original), reviewed.BodyHash)

	// Change the file without running the watcher. A check against the daemon's
	// cached detail would still accept the old hash and erase this note.
	fresh := h.readTask(id + ".md")
	_, err = fresh.AddNote(ticket.AddNoteOptions{Text: "intervening note", Author: "fixture"})
	require.NoError(t, err)
	bytesWithNote, err := fresh.Marshal()
	require.NoError(t, err)
	require.NoError(t, ticket.WithOfflineWrite(h.tasksDir, func() error {
		return os.WriteFile(path, bytesWithNote, 0o600)
	}))
	events, unsubscribe := d.Subscribe()
	defer unsubscribe()
	code, data = request(http.MethodPut, "/api/tickets/"+id+"/body", web.TicketBodyReplacementRequest{
		Body: new("# Stale edit\n"), ExpectedBodyHash: reviewed.BodyHash,
	})
	assert.Equal(t, http.StatusConflict, code, string(data))
	assert.Contains(t, string(data), "ticket body changed")
	persisted, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, bytesWithNote, persisted)
	select {
	case event := <-events:
		t.Fatalf("stale replacement published %s", event.Type)
	default:
	}

	_, tail := ticket.SplitDescription(fresh.Body)
	const description = "# New title\r\n\r\nNew description. \n"
	code, data = request(http.MethodPut, "/api/tickets/"+id, web.UpdateTicketRequest{Description: new(description)})
	require.Equal(t, http.StatusOK, code, string(data))
	assert.Equal(t, description+tail, h.readTask(id+".md").Body)

	const replacement = "# New body\r\nNo trailing newline"
	code, data = request(http.MethodPut, "/api/tickets/"+id+"/body", web.TicketBodyReplacementRequest{
		Body: new(replacement), ExpectedBodyHash: ticket.BodyHash(description + tail),
	})
	require.Equal(t, http.StatusOK, code, string(data))
	var saved web.TicketBodyReplacement
	require.NoError(t, json.Unmarshal(data, &saved))
	assert.Equal(t, id, saved.ID)
	assert.Equal(t, replacement, h.readTask(id+".md").Body)
	assert.Equal(t, ticket.BodyHash(h.readTask(id+".md").Body), saved.BodyHash)

	code, data = request(http.MethodGet, "/api/tickets", nil)
	require.Equal(t, http.StatusOK, code, string(data))
	assert.NotContains(t, string(data), "body_hash")
	for range 2 {
		select {
		case event := <-events:
			data, err := json.Marshal(event)
			require.NoError(t, err)
			assert.NotContains(t, string(data), "body_hash")
		default:
			t.Fatal("successful write did not publish its update event")
		}
	}

	for _, invalid := range []map[string]any{
		{"body": "unchecked"},
		{"body": nil, "expected_body_hash": saved.BodyHash},
		{"body": "unchecked", "expected_body_hash": saved.BodyHash, "description": "mixed"},
	} {
		code, data := request(http.MethodPut, "/api/tickets/"+id+"/body", invalid)
		assert.Equal(t, http.StatusBadRequest, code, string(data))
	}
	code, data = request(http.MethodPut, "/api/tickets/guard/body", web.TicketBodyReplacementRequest{
		Body: new("prefix edit"), ExpectedBodyHash: saved.BodyHash,
	})
	assert.Equal(t, http.StatusNotFound, code, string(data))
	assert.Equal(t, replacement, h.readTask(id+".md").Body)
}
