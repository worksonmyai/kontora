package remote

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowClientActions(t *testing.T) {
	for _, action := range []string{"restart", "recover"} {
		t.Run(action, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/tickets/graph-1/workflow-"+action, r.URL.Path)
				assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
				if action == "recover" {
					assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
					var body struct {
						ExecutionID string `json:"execution_id"`
						Revision    uint64 `json:"revision"`
					}
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					assert.Equal(t, "execution", body.ExecutionID)
					assert.Equal(t, uint64(18446744073709551615), body.Revision)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			client := New(srv.URL, "secret")
			if action == "restart" {
				require.NoError(t, client.WorkflowRestart("graph-1"))
			} else {
				require.NoError(t, client.WorkflowRecover("graph-1", "execution", 18446744073709551615))
			}
		})
	}
}

func TestWorkflowClientPropagatesConflict(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, `{"error":"workflow revision changed"}`)
	}))
	defer srv.Close()
	client := New(srv.URL, "")
	assert.EqualError(t, client.WorkflowRecover("graph-1", "execution", 12), "workflow revision changed")
	assert.EqualError(t, client.WorkflowRestart("graph-1"), "workflow revision changed")
}

func TestWorkflowRestartFromClient(t *testing.T) {
	for _, tc := range []struct {
		name    string
		respond func(w http.ResponseWriter, r *http.Request)
		want    error
		wantMsg string
	}{
		{name: "current daemon", respond: func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = fmt.Fprint(w, `{"node":"fix-review","preview_token":"token"}`)
				return
			}
			var body web.WorkflowRestartFromRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: "token"}, body)
			_, _ = fmt.Fprint(w, `{"id":"graph-1","status":"todo"}`)
		}},
		{name: "older daemon", respond: func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		}, want: ErrRestartFromUnsupported},
		{name: "ticket not found", respond: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"error":"ticket not found"}`)
		}, wantMsg: "ticket not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.Path)
				tc.respond(w, r)
			}))
			defer srv.Close()
			client := New(srv.URL, "")
			preview, err := client.WorkflowRestartPreview("graph-1", "fix-review")
			if err == nil {
				_, err = client.WorkflowRestartFrom("graph-1", web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: preview.PreviewToken})
			}
			switch {
			case tc.want != nil:
				require.ErrorIs(t, err, tc.want)
				_, err = client.WorkflowRestartFrom("graph-1", web.WorkflowRestartFromRequest{Node: "fix-review", PreviewToken: "token"})
				require.ErrorIs(t, err, tc.want)
			case tc.wantMsg != "":
				require.EqualError(t, err, tc.wantMsg)
				assert.NotErrorIs(t, err, ErrRestartFromUnsupported)
			default:
				require.NoError(t, err)
				assert.Equal(t, []string{"GET /api/tickets/graph-1/workflow-restart-preview", "POST /api/tickets/graph-1/workflow-restart-from"}, paths)
			}
			assert.NotContains(t, paths, "POST /api/tickets/graph-1/workflow-restart")
		})
	}
}
