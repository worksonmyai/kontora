package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestPluginFieldCreationRoutes(t *testing.T) {
	calls := 0
	check := func(fields map[string]any, schema string) {
		calls++
		assert.Equal(t, map[string]any{"triage/ready": false, "triage/rank": json.Number("1.0000000000000001")}, fields)
		assert.Equal(t, "v1", schema)
	}
	svc := &templateMockService{
		mockService: &mockService{createFn: func(req CreateTicketRequest) (TicketInfo, error) {
			check(req.Fields, req.SchemaRevision)
			return TicketInfo{}, nil
		}},
		preview: func(req TemplateTicketRequest) (TemplateTicketPreview, error) {
			check(req.Fields, req.SchemaRevision)
			return TemplateTicketPreview{Fields: req.Fields, SchemaRevision: req.SchemaRevision}, nil
		},
		create: func(req TemplateTicketRequest) (TicketInfo, error) {
			check(req.Fields, req.SchemaRevision)
			return TicketInfo{}, nil
		},
	}
	srv := startHandlerTestServer(t, svc)
	access := config.RemoteAccess{ID: "studio", Clients: []config.RemoteClient{{Name: "laptop", TokenFile: peerTokenFile(t, "private")}}}
	peer, err := New(svc, NewSSEBroker(), "127.0.0.1", 0, "operator", nil, "", slog.Default(), WithPeers(access, nil))
	require.NoError(t, err)
	t.Cleanup(peer.stopPeers)
	olderOwner := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("field data reached the peer")
	}))
	t.Cleanup(olderOwner.Close)
	proxy := peerBoard(t, olderOwner.URL, svc)
	for _, tc := range []struct {
		path, base string
		want       int
	}{
		{"tickets", `{"title":"draft","path":"/repo",`, http.StatusCreated},
		{"templates/preview", `{"template":"handoff",`, http.StatusOK},
		{"templates/create", `{"template":"handoff","preview_token":"token",`, http.StatusCreated},
	} {
		t.Run(tc.path, func(t *testing.T) {
			calls = 0
			path := "/api/" + tc.path
			valid := tc.base + `"fields":{"triage/ready":false,"triage/rank":1.0000000000000001},"schema_revision":"v1"}`
			for _, suffix := range []string{"", "/with-fields"} {
				forward := serverRequest(proxy, http.MethodPost, "server-studio/"+tc.path+suffix, valid)
				require.Contains(t, []int{400, 404, 405}, forward.Code, forward.Body.String())
				r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+peerPrefix+tc.path+suffix, strings.NewReader(valid))
				r.RemoteAddr = "127.0.0.1:1234"
				r.Header.Set("Authorization", "Bearer private")
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set(peerBoardHeader, "studio")
				w := httptest.NewRecorder()
				peer.httpSrv.Handler.ServeHTTP(w, r)
				require.Contains(t, []int{400, 404, 405}, w.Code, w.Body.String())
			}
			for _, body := range []string{valid, tc.base + `"Fields":null}`, tc.base + `"schema_revision":"v1"}`} {
				require.Equal(t, 400, post(t, srv, path, body).statusCode)
			}
			path += "/with-fields"
			if tc.path == "tickets" {
				bypass := strings.Replace(valid, `"title"`, `"template":"handoff","title"`, 1)
				require.Equal(t, 400, post(t, srv, path, bypass).statusCode)
			}
			for _, body := range []string{
				valid + `{}`, strings.Replace(valid, `false`, `null`, 1),
				strings.Replace(valid, `false`, `false,"triage/ready":true`, 1),
				strings.Replace(valid, `"fields"`, `"Fields"`, 1),
				strings.Replace(valid, `"fields"`, `"unknown":1,"fields"`, 1),
				tc.base + `"fields":{"triage/ready":false}}`, tc.base + `"schema_revision":"v1"}`,
			} {
				require.Equal(t, 400, post(t, srv, path, body).statusCode, body)
			}
			require.Zero(t, calls)
			res := post(t, srv, path, valid)
			require.Equal(t, tc.want, res.statusCode, res.body)
			require.Equal(t, 1, calls)
		})
	}
}
