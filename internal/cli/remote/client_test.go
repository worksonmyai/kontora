package remote

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowReleaseTransport(t *testing.T) {
	for _, deployment := range []bool{false, true} {
		t.Run(map[bool]string{false: "human", true: "deployment"}[deployment], func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
				var body map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				assert.NotContains(t, body, "Operator")
				assert.NotContains(t, body, "operator")
				if deployment {
					assert.Equal(t, "/api/workflow-events/deployment", r.URL.Path)
					assert.Equal(t, map[string]any{"repository": "/repo", "environment": "production", "commit": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "event_id": "deploy-1"}, body)
				} else {
					assert.Equal(t, "/api/tickets/t-001/workflow-release", r.URL.Path)
					assert.Equal(t, map[string]any{"execution_id": "exec-1", "wait_id": "wait-1", "revision": float64(7), "request_id": "request-1", "reason": "Approved"}, body)
				}
				_, _ = w.Write([]byte(`{"id":"receipt-1","request_id":"stable-id","accepted_at":"2026-11-13T07:00:00Z"}`))
			}))
			defer srv.Close()
			client := New(srv.URL, "secret")
			if deployment {
				receipt, err := client.DeploymentRelease(web.DeploymentReleaseRequest{Repository: "/repo", Environment: "production", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", EventID: "deploy-1", Operator: "spoofed"})
				require.NoError(t, err)
				assert.Equal(t, "receipt-1", receipt.ID)
			} else {
				receipt, err := client.WorkflowRelease("t-001", web.WorkflowReleaseRequest{ExecutionID: "exec-1", WaitID: "wait-1", Revision: 7, RequestID: "request-1", Reason: "Approved", Operator: "spoofed"})
				require.NoError(t, err)
				assert.Equal(t, "receipt-1", receipt.ID)
			}
			assert.Equal(t, 1, calls)
		})
	}
}

func TestWorkflowReleaseTransportErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"request identity conflict"}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL, "").WorkflowRelease("t-001", web.WorkflowReleaseRequest{})
	assert.ErrorContains(t, err, "request identity conflict")
	_, err = New(srv.URL, "").DeploymentRelease(web.DeploymentReleaseRequest{})
	assert.ErrorContains(t, err, "request identity conflict")
}

func encodeList(w http.ResponseWriter, tickets []web.TicketInfo) {
	_ = json.NewEncoder(w).Encode(struct {
		Tickets       []web.TicketInfo `json:"tickets"`
		RunningAgents int              `json:"running_agents"`
	}{Tickets: tickets, RunningAgents: 0})
}

func TestClient_BearerHeaderInjected(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		encodeList(w, nil)
	}))
	defer srv.Close()

	c := New(srv.URL, "secret")
	_, _, err := c.ListTickets()
	require.NoError(t, err)
	assert.Equal(t, "Bearer secret", gotAuth)
}

func TestClient_NoTokenNoHeader(t *testing.T) {
	var hasAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hasAuth = r.Header["Authorization"]
		encodeList(w, nil)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	_, _, err := c.ListTickets()
	require.NoError(t, err)
	assert.False(t, hasAuth, "no Authorization header expected when token is empty")
}

func TestClient_LogsOmitsRun(t *testing.T) {
	for _, tc := range []struct{ name, stage, query string }{
		{name: "latest"},
		{name: "stage", stage: "build & test", query: "stage=build+%26+test&stage_only=true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/tickets/t-001/logs", r.URL.Path)
				assert.Equal(t, tc.query, r.URL.RawQuery)
				_, _ = w.Write([]byte(`{"content":"full output"}`))
			}))
			defer srv.Close()
			content, err := New(srv.URL, "").Logs("t-001", tc.stage)
			require.NoError(t, err)
			assert.Equal(t, "full output", content)
		})
	}
}

func TestClient_BearerOnPostAction(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(web.TicketInfo{ID: "tst-001"})
	}))
	defer srv.Close()

	c := New(srv.URL, "secret")
	_, err := c.Run("tst-001")
	require.NoError(t, err)
	assert.Equal(t, "Bearer secret", gotAuth)
	assert.Equal(t, "/api/tickets/tst-001/run", gotPath)
}

func TestClient_DeleteTicket(t *testing.T) {
	var gotMethod, gotPath, gotConfirm, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotConfirm = r.Header.Get("X-Kontora-Confirm")
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := New(srv.URL, "secret")
	require.NoError(t, c.DeleteTicket("tst-001"))
	assert.Equal(t, http.MethodDelete, gotMethod)
	assert.Equal(t, "/api/tickets/tst-001", gotPath)
	assert.Equal(t, "delete-ticket-file", gotConfirm)
	assert.Equal(t, "Bearer secret", gotAuth)
}

func TestClient_DeleteTicket_ErrorSurfaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "ticket not found"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.DeleteTicket("missing")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket not found")
}

func TestClient_Init(t *testing.T) {
	var gotPath string
	var gotReq web.InitTicketRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		_ = json.NewEncoder(w).Encode(web.TicketInfo{ID: "tst-001"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	req := web.InitTicketRequest{Pipeline: "two-stage", Path: "/repo", Agent: "claude"}
	require.NoError(t, c.Init("tst-001", req))
	assert.Equal(t, "/api/tickets/tst-001/init", gotPath)
	assert.Equal(t, req, gotReq)
}

func TestClient_RawConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/config/raw", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]string{"content": "tickets_dir: ~/x\n"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	got, err := c.RawConfig()
	require.NoError(t, err)
	assert.Equal(t, "tickets_dir: ~/x\n", got)
}

func TestClient_PutRawConfig(t *testing.T) {
	var gotMethod, gotPath, gotContent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		var body struct {
			Content string `json:"content"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotContent = body.Content
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	require.NoError(t, c.PutRawConfig("foo: bar\n"))
	assert.Equal(t, http.MethodPut, gotMethod)
	assert.Equal(t, "/api/config/raw", gotPath)
	assert.Equal(t, "foo: bar\n", gotContent)
}

func TestClient_PutRawConfig_ValidationErrorSurfaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid config: bad agent"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.PutRawConfig("nonsense")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid config")
}

func TestClient_PutRawConfig_SavedReloadFailureSurfaced(t *testing.T) {
	const message = "config saved but reload failed: reconcile unavailable"
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		assert.Equal(t, http.MethodPut, r.Method)
		assert.Equal(t, "/api/config/raw", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error": message,
			"code":  "config_saved_reload_failed",
		})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.PutRawConfig("foo: bar\n")
	require.EqualError(t, err, message)
	assert.True(t, isHTTPStatus(err, http.StatusInternalServerError))
	assert.Equal(t, 1, requests, "the client must not retry a saved configuration")
}

func TestClient_ResolveID(t *testing.T) {
	tickets := []web.TicketInfo{
		{ID: "abc123def"},
		{ID: "xyz999"},
		{ID: "abc"},
		{ID: "pre-b"},
		{ID: "pre-a"},
		{ID: "hidden-123-visible"},
	}
	var lists atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tickets":
			lists.Add(1)
			encodeList(w, tickets)
		case "/api/tickets/archived":
			encodeList(w, nil)
		case "/api/tickets/abc", "/api/tickets/hidden-1":
			_ = json.NewEncoder(w).Encode(web.TicketInfo{ID: path.Base(r.URL.Path)})
		case "/api/tickets/xyz999", "/api/tickets/unlisted", "/api/tickets/pre":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "malformed ticket file"})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "ticket not found"})
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "")

	t.Run("exact match wins over prefix", func(t *testing.T) {
		id, err := c.ResolveID("abc")
		require.NoError(t, err)
		assert.Equal(t, "abc", id)
	})

	t.Run("prefix match", func(t *testing.T) {
		id, err := c.ResolveID("xyz")
		require.NoError(t, err)
		assert.Equal(t, "xyz999", id)
	})

	t.Run("ambiguous prefix errors and names every match", func(t *testing.T) {
		_, err := c.ResolveID("pre-")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pre-a, pre-b")
	})

	t.Run("exact hidden ticket wins over visible prefix", func(t *testing.T) {
		id, err := c.ResolveID("hidden-1")
		require.NoError(t, err)
		assert.Equal(t, "hidden-1", id)
		before := lists.Load()
		_, err = c.ResolveID("abc")
		require.NoError(t, err)
		assert.Equal(t, before, lists.Load(), "an exact ID must not download the list")
	})

	t.Run("the archived list is not a ticket", func(t *testing.T) {
		_, err := c.ResolveID("archived")
		require.ErrorContains(t, err, "archived")
	})

	t.Run("no match errors", func(t *testing.T) {
		_, err := c.ResolveID("nope")
		assert.Error(t, err)
	})

	t.Run("an exact ID in the list wins over an unreadable file", func(t *testing.T) {
		id, err := c.ResolveID("xyz999")
		require.NoError(t, err)
		assert.Equal(t, "xyz999", id)
		for _, input := range []string{"unlisted", "pre"} {
			_, err = c.ResolveID(input)
			require.EqualError(t, err, "malformed ticket file")
		}
	})

	t.Run("a stopped daemon is asked once", func(t *testing.T) {
		var dials atomic.Int32
		transport := newTransport()
		transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, syscall.ECONNREFUSED
		}
		_, err := newClient("http://stopped.invalid", "", transport).ResolveID("abc")
		require.ErrorContains(t, err, "daemon not reachable")
		assert.EqualValues(t, 1, dials.Load())
	})
}

func TestClient_CancelAndDoneMapToMove(t *testing.T) {
	var gotStatus string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Status string `json:"status"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotStatus = body.Status
		_ = json.NewEncoder(w).Encode(web.TicketInfo{ID: "tst-001"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")

	require.NoError(t, c.Cancel("tst-001"))
	assert.Equal(t, "cancelled", gotStatus)

	require.NoError(t, c.Done("tst-001"))
	assert.Equal(t, "done", gotStatus)
}

func TestClient_NoteSendsText(t *testing.T) {
	var gotText, gotPath, gotAuthor, gotParent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body struct {
			Text   string `json:"text"`
			Author string `json:"author"`
			Parent string `json:"parent"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotText, gotAuthor, gotParent = body.Text, body.Author, body.Parent
		_ = json.NewEncoder(w).Encode(web.TicketInfo{ID: "tst-001"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	require.NoError(t, c.Note("tst-001", "blocked on review", "claude", "q88f"))
	assert.Equal(t, "/api/tickets/tst-001/note", gotPath)
	assert.Equal(t, "blocked on review", gotText)
	assert.Equal(t, "claude", gotAuthor)
	assert.Equal(t, "q88f", gotParent)
}

func TestClient_SummarySendsText(t *testing.T) {
	var gotText, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotText = body.Text
		_ = json.NewEncoder(w).Encode(web.TicketInfo{ID: "tst-001"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	require.NoError(t, c.Summary("tst-001", "implemented the fix"))
	assert.Equal(t, "/api/tickets/tst-001/summary", gotPath)
	assert.Equal(t, "implemented the fix", gotText)
}

func TestClient_ServerErrorSurfaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "unknown pipeline \"bogus\""})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	_, err := c.Run("tst-001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown pipeline")
}

func TestClient_UnaryRequestTimesOutReadingBody(t *testing.T) {
	oldTimeout := unaryRequestTimeout
	unaryRequestTimeout = 20 * time.Millisecond
	t.Cleanup(func() { unaryRequestTimeout = oldTimeout })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	started := time.Now()
	_, _, err := c.ListTickets()
	require.Error(t, err)
	assert.Less(t, time.Since(started), time.Second)
}

func TestClient_RequestOutcome(t *testing.T) {
	oldRead, oldWrite := unaryRequestTimeout, writeRequestTimeout
	unaryRequestTimeout, writeRequestTimeout = 50*time.Millisecond, 150*time.Millisecond
	t.Cleanup(func() { unaryRequestTimeout, writeRequestTimeout = oldRead, oldWrite })

	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	stall := func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}
	slow := func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(80 * time.Millisecond)
		_, _ = io.WriteString(w, "{}")
	}
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	note := func(c *Client) error { return c.Note("tst-001", "text", "", "") }
	remove := func(c *Client) error { return c.DeleteTicket("tst-001") }
	create := func(c *Client) error {
		_, err := c.CreateTemplateTicket(web.TemplateTicketRequest{})
		return err
	}
	upload := func(c *Client) error {
		_, err := c.StageAttachment(file, attachments.Meta{Name: "file", Size: 1})
		return err
	}
	preview := func(c *Client) error {
		_, err := c.PreviewTemplateTicket(web.TemplateTicketRequest{})
		return err
	}
	list := func(c *Client) error {
		_, _, err := c.ListTickets()
		return err
	}
	const unreachable = "daemon not reachable"
	const viewFirst = "The change may have been saved. Check with kontora view tst-001 before you retry"
	const proxyPage = "<html>Bad gateway</html>"

	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc // nil means nothing listens
		call    func(*Client) error
		want    string // empty means success
		unknown bool
	}{
		{"note, daemon stopped", nil, note, unreachable, false},
		{"creation, daemon stopped", nil, create, unreachable, false},
		{"note, late reply", stall, note, viewFirst, true},
		{"delete, late reply", stall, remove, viewFirst, true},
		{"creation, late reply", stall, create, "Check the board before you retry", true},
		{"note, slower than a read", slow, note, "", false},
		{"list, late reply", slow, list, unreachable, false},
		{"preview, late reply", stall, preview, unreachable, false},
		{"note, proxy 502", reply(http.StatusBadGateway, proxyPage), note, viewFirst, true},
		{"delete, proxy 504", reply(http.StatusGatewayTimeout, ""), remove, viewFirst, true},
		{"upload, proxy 502", reply(http.StatusBadGateway, proxyPage), upload, "may have been saved", true},
		{"list, proxy 502", reply(http.StatusBadGateway, proxyPage), list, "HTTP 502", false},
		{"note, daemon 502", reply(http.StatusBadGateway, `{"error":"provider failed"}`), note, "provider failed", false},
		{"creation, cut reply", reply(http.StatusOK, `{"id":`), create, "Check the board before you retry", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			if tc.handler == nil {
				srv.Close()
			}
			err := tc.call(New(srv.URL, "private-token"))
			assert.Equal(t, tc.unknown, IsCreationUncertain(err))
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "private-token")
			if tc.unknown {
				assert.NotContains(t, err.Error(), unreachable)
			}
		})
	}
}

func TestClient_SSEUnauthorizedStopsReconnecting(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	c := New(srv.URL, "wrong")
	ch := c.Subscribe(context.Background())

	select {
	case _, ok := <-ch:
		assert.False(t, ok, "channel should close, not deliver events")
	case <-time.After(2 * time.Second):
		t.Fatal("sseLoop did not stop after a 401")
	}
	assert.Equal(t, int32(1), hits.Load(), "a 401 must not trigger a reconnect")
}

func TestClient_SSEStreamEOFBacksOff(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	c := New(srv.URL, "")
	ch := c.Subscribe(ctx)
	select {
	case ev := <-ch:
		require.Equal(t, SSEConnected, ev.Type)
	case <-time.After(time.Second):
		t.Fatal("missing initial connection notification")
	}

	select {
	case ev := <-ch:
		require.Equal(t, SSEDisconnected, ev.Type)
	case <-time.After(time.Second):
		t.Fatal("missing disconnect notification before backoff")
	}
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, int32(1), hits.Load(), "a closed 200 stream should back off before reconnecting")

	cancel()
	select {
	case _, ok := <-ch:
		assert.False(t, ok)
	case <-time.After(time.Second):
		t.Fatal("sseLoop did not stop after context cancellation")
	}
}

func TestClient_RelationVerbs(t *testing.T) {
	cases := []struct {
		name        string
		call        func(c *Client) error
		wantPath    string
		wantRelated []string
	}{
		{
			name:        "dep",
			call:        func(c *Client) error { return c.Dep("tst-001", "tst-002") },
			wantPath:    "/api/tickets/tst-001/dep",
			wantRelated: []string{"tst-002"},
		},
		{
			name:        "undep",
			call:        func(c *Client) error { return c.Undep("tst-001", "tst-002") },
			wantPath:    "/api/tickets/tst-001/undep",
			wantRelated: []string{"tst-002"},
		},
		{
			name:        "link carries every related id",
			call:        func(c *Client) error { return c.Link("tst-001", []string{"tst-002", "tst-003"}) },
			wantPath:    "/api/tickets/tst-001/link",
			wantRelated: []string{"tst-002", "tst-003"},
		},
		{
			name:        "unlink",
			call:        func(c *Client) error { return c.Unlink("tst-001", []string{"tst-002"}) },
			wantPath:    "/api/tickets/tst-001/unlink",
			wantRelated: []string{"tst-002"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			var gotBody web.RelationRequest
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				_ = json.NewEncoder(w).Encode(web.TicketInfo{ID: "tst-001"})
			}))
			defer srv.Close()

			require.NoError(t, tc.call(New(srv.URL, "")))
			assert.Equal(t, tc.wantPath, gotPath)
			assert.Equal(t, tc.wantRelated, gotBody.Related)
		})
	}
}

func TestClient_RelationErrorSurfaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "dependency cycle: a would close a -> b -> a"})
	}))
	defer srv.Close()

	err := New(srv.URL, "").Dep("a", "b")
	require.ErrorContains(t, err, "dependency cycle")
}
