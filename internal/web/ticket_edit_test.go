package web

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

type ticketEditorMock struct{ *secondaryMockService }

func (m ticketEditorMock) EditTicket(_ context.Context, id string, req EditTicketRequest) (TicketInfo, error) {
	return m.EditSecondaryTicket("primary", id, req)
}

func (m ticketEditorMock) EditSecondaryTicket(source, id string, req EditTicketRequest) (TicketInfo, error) {
	if req.ExpectedEditRevision != "before" {
		return TicketInfo{}, ErrInvalidState
	}
	return TicketInfo{Source: source, ID: id, Branch: *req.Branch, Description: req.Description, EditRevision: "saved"}, nil
}

func TestTicketEditorHTTP(t *testing.T) {
	mock := newSecondaryMock()
	server := startHandlerTestServer(t, ticketEditorMock{mock})
	unsupported := startHandlerTestServer(t, mock)
	for source, path := range map[string]string{"primary": "/api/tickets/same/edit", "team": "/api/sources/team/tickets/same/edit"} {
		t.Run(source, func(t *testing.T) {
			const prefix = `{"expected_edit_revision":"before",`
			const valid = prefix + `"description":"# Edited","branch":" work "}`
			for _, bad := range []string{
				`{"description":"missing revision"}`, `{"expected_edit_revision":"before"}`,
				`{"expected_edit_revision":" ","branch":"work"}`, valid + ` {}`,
				prefix + `"branch":"work","description":null}`, prefix + `"branch":"work","branch":"other"}`,
				prefix + `"branch":"work","status":"done"}`, prefix + `"branch":"work","inputs":{}}`,
				prefix + `"branch":"work","body":"full"}`, prefix + `"branch":"work","notify":[]}`,
				prefix + `"branch":"work","Agent":"x"}`, prefix + `"branch":"work","description":"## Notes"}`,
				prefix + `"branch":"bad name"}`, prefix + `"base_branch":".."}`, prefix + `"path":"two\nlines"}`,
				prefix + `"agent":"agent\u0000"}`, prefix + `"branch":"work\n"}`, prefix + `"pipeline":12}`,
			} {
				response := put(t, server, path, bad)
				require.Equal(t, http.StatusBadRequest, response.statusCode, bad)
			}
			require.Equal(t, http.StatusNotImplemented, put(t, unsupported, path, valid).statusCode)
			require.Equal(t, http.StatusConflict, put(t, server, path, `{"expected_edit_revision":"stale","branch":"work"}`).statusCode)
			response := put(t, server, path, valid)
			require.Equal(t, http.StatusOK, response.statusCode, response.body)
			var saved TicketInfo
			require.NoError(t, json.Unmarshal([]byte(response.body), &saved))
			require.Equal(t, source, saved.Source)
			require.Equal(t, "same", saved.ID)
			require.Equal(t, "saved", saved.EditRevision)
			require.Equal(t, "work", saved.Branch)
			require.Equal(t, new("# Edited"), saved.Description)
		})
	}
	require.Empty(t, mock.calls)
}
