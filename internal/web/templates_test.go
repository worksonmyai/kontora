package web

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

type templateMockService struct {
	*mockService
	preview func(TemplateTicketRequest) (TemplateTicketPreview, error)
	create  func(TemplateTicketRequest) (TicketInfo, error)
}

func (m *templateMockService) PreviewTemplateTicket(_ context.Context, req TemplateTicketRequest) (TemplateTicketPreview, error) {
	return m.preview(req)
}

func (m *templateMockService) CreateTemplateTicket(_ context.Context, req TemplateTicketRequest) (TicketInfo, error) {
	return m.create(req)
}

func TestTemplateTicketAPI(t *testing.T) {
	valid := `{"template":"handoff","path":"/repo","inputs":{"feature":"Chat","dry_run":false,"example":"  a\n  b"}}`
	withToken := `{"template":"handoff","path":"/repo","inputs":{"feature":"Chat","dry_run":false,"example":"  a\n  b"},"preview_token":"token"}`
	for _, tc := range []struct {
		name, path, body string
		err              error
		noDaemon         bool
		status           int
		wantErr          string
	}{
		{name: "preview", path: "preview", body: valid, status: http.StatusOK},
		{name: "create", path: "create", body: withToken, status: http.StatusCreated},
		{name: "create without token", path: "create", body: valid, status: http.StatusBadRequest, wantErr: "preview the ticket first"},
		{name: "stale preview", path: "create", body: withToken, err: ErrInvalidState, status: http.StatusConflict},
		{name: "invalid input", path: "preview", body: valid, err: ErrInvalidConfig, status: http.StatusBadRequest},
		{name: "duplicate input key", path: "preview", body: `{"template":"handoff","inputs":{"feature":"a","feature":"b"}}`, status: http.StatusBadRequest, wantErr: "duplicate key inputs.feature"},
		{name: "duplicate field", path: "preview", body: `{"template":"handoff","template":"other"}`, status: http.StatusBadRequest, wantErr: "duplicate key template"},
		{name: "title override", path: "preview", body: `{"template":"handoff","title":"Mine"}`, status: http.StatusBadRequest, wantErr: "title cannot be set"},
		{name: "description override", path: "create", body: `{"template":"handoff","description":"x","preview_token":"t"}`, status: http.StatusBadRequest, wantErr: "description cannot be set"},
		{name: "epic", path: "preview", body: `{"template":"handoff","kind":"epic"}`, status: http.StatusBadRequest, wantErr: "kind cannot be set"},
		{name: "unknown field", path: "preview", body: `{"template":"handoff","preview":true}`, status: http.StatusBadRequest, wantErr: "unknown field"},
		{name: "missing template", path: "preview", body: `{"path":"/repo"}`, status: http.StatusBadRequest, wantErr: "template is required"},
		{name: "bad status", path: "preview", body: `{"template":"handoff","status":"done"}`, status: http.StatusBadRequest},
		{name: "not an object", path: "preview", body: `[]`, status: http.StatusBadRequest},
		{name: "without daemon", path: "preview", body: valid, noDaemon: true, status: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			base := &mockService{createFn: func(CreateTicketRequest) (TicketInfo, error) {
				t.Fatal("template routes must not fall back to ordinary creation")
				return TicketInfo{}, nil
			}}
			var svc TicketService = &templateMockService{mockService: base,
				preview: func(req TemplateTicketRequest) (TemplateTicketPreview, error) {
					calls++
					assert.Equal(t, json.RawMessage(`false`), req.Inputs["dry_run"])
					return TemplateTicketPreview{Template: req.Template, PreviewToken: "token"}, tc.err
				},
				create: func(req TemplateTicketRequest) (TicketInfo, error) {
					calls++
					assert.Equal(t, "token", req.PreviewToken)
					return TicketInfo{ID: "t-001", Status: "open"}, tc.err
				}}
			if tc.noDaemon {
				svc = base
			}
			srv := startHandlerTestServer(t, svc)
			res := post(t, srv, "/api/templates/"+tc.path, tc.body)
			assert.Equal(t, tc.status, res.statusCode, res.body)
			if tc.wantErr != "" {
				assert.Contains(t, res.body, tc.wantErr)
			}
			if tc.status == http.StatusBadRequest && tc.err == nil || tc.noDaemon {
				assert.Zero(t, calls)
			} else {
				assert.Equal(t, 1, calls)
			}
		})
	}
}
