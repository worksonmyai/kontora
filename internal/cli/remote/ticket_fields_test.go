package remote

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestTicketFieldsClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer token", r.Header.Get("Authorization"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/ticket-fields":
			_, _ = io.WriteString(w, `{"fields":{"p/flag":{"type":"bool","filterable":true}},"schema_revision":"s"}`)
		case "GET /api/tickets/t-1/fields":
			_, _ = io.WriteString(w, `{"fields":null,"field_revision":"a","schema_revision":"s","invalid":["p/old"]}`)
		case "PUT /api/tickets/t-1/fields":
			assert.JSONEq(t, `{"set":{"p/flag":false,"p/num":0,"p/text":""},"unset":["p/old"],"field_revision":"a","schema_revision":"s"}`, string(body))
			_, _ = io.WriteString(w, `{"fields":{"p/flag":false,"p/num":0,"p/text":""},"field_revision":"b","schema_revision":"s"}`)
		case "POST /api/tickets/with-fields":
			assert.JSONEq(t, `{"title":"New","path":"repo","fields":{"p/flag":false},"schema_revision":"s"}`, string(body))
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"t-2"}`)
		case "POST /api/tickets/query-fields":
			assert.JSONEq(t, `{"fields":["p/num"],"include_hidden":true,"schema_revision":"s",
				"field_filters":[{"key":"p/flag","equals":false},{"key":"p/num","in":[0,1]},{"key":"p/old","present":false}],
				"field_sort":{"key":"p/num","desc":true}}`, string(body))
			_, _ = io.WriteString(w, `[{"id":"t-2","fields":{"p/num":1}},{"id":"t-1","fields":{"p/num":0}}]`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := New(srv.URL, "token")
	ctx := t.Context()
	catalog, schema, err := client.TicketFields(ctx)
	require.NoError(t, err)
	require.Equal(t, "s", schema)
	require.Equal(t, "bool", catalog["p/flag"].Type)
	require.True(t, catalog["p/flag"].Filterable)
	state, err := client.GetTicketFields(ctx, "t-1")
	require.NoError(t, err)
	require.Equal(t, []string{"p/old"}, state.Invalid)
	patched, err := client.PatchTicketFields(ctx, "t-1", web.TicketFieldPatch{
		FieldRevision: state.FieldRevision, SchemaRevision: state.SchemaRevision,
		Set: map[string]any{"p/flag": false, "p/num": 0, "p/text": ""}, Unset: state.Invalid,
	})
	require.NoError(t, err)
	require.Equal(t, "b", patched.FieldRevision)
	require.Equal(t, map[string]any{"p/flag": false, "p/num": float64(0), "p/text": ""}, patched.Fields)
	created, err := client.CreateTicketWithFields(ctx, web.CreateTicketRequest{
		Title: "New", Path: "repo", Fields: map[string]any{"p/flag": false}, SchemaRevision: schema,
	})
	require.NoError(t, err)
	require.Equal(t, "t-2", created.ID)
	rows, err := client.ListTicketsWithFields(ctx, true, pluginwire.TicketFieldQuery{
		Fields: []string{"p/num"}, SchemaRevision: schema,
		FieldFilters: []pluginwire.TicketFieldFilter{
			{Key: "p/flag", Equals: false}, {Key: "p/num", In: []any{0, 1}}, {Key: "p/old", Present: new(false)},
		},
		FieldSort: &pluginwire.TicketFieldSort{Key: "p/num", Desc: true},
	})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "t-2", rows[0].ID)
	require.Equal(t, "t-1", rows[1].ID)
	require.Equal(t, float64(0), rows[1].Fields["p/num"])
}

func TestTicketFieldsFailClosed(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.Method + " " + r.URL.Path {
		case "GET /api/ticket-fields", "GET /api/tickets/t-1/fields":
			_, _ = io.WriteString(w, `{}`)
		case "PUT /api/tickets/t-1/fields":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"stale schema"}`)
		case "POST /api/tickets/with-fields":
			http.Redirect(w, r, "/api/tickets", http.StatusTemporaryRedirect)
		case "POST /api/tickets/query-fields":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
	}))
	defer srv.Close()
	client := New(srv.URL, "")
	ctx := t.Context()
	_, _, err := client.TicketFields(ctx)
	require.Error(t, err)
	_, err = client.GetTicketFields(ctx, "t-1")
	require.Error(t, err)
	_, err = client.PatchTicketFields(ctx, "t-1", web.TicketFieldPatch{})
	require.True(t, IsConflict(err))
	require.EqualError(t, err, "stale schema")
	_, err = client.CreateTicket(web.CreateTicketRequest{Fields: map[string]any{"p/flag": true}, SchemaRevision: "s"})
	require.Error(t, err)
	_, err = client.ListTicketsWithFields(ctx, false, pluginwire.TicketFieldQuery{Fields: []string{"p/flag"}})
	require.True(t, IsNotFound(err))
	_, err = client.GetTicketFields(ctx, "../bad")
	require.Error(t, err)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, _, err = client.TicketFields(cancelled)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualValues(t, 5, requests.Load())
}

func TestTicketFieldsRevisionlessConflictReadOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"schema_revision":"s","conflict":true}`)
	}))
	defer srv.Close()
	client := New(srv.URL, "")
	state, err := client.GetTicketFields(t.Context(), "t-1")
	require.NoError(t, err)
	require.True(t, state.Conflict)
	require.Empty(t, state.FieldRevision)
	_, err = client.PatchTicketFields(t.Context(), "t-1", web.TicketFieldPatch{FieldRevision: "r", SchemaRevision: "s"})
	require.ErrorContains(t, err, "did not return ticket field revisions")
}

func TestTicketFieldsMutationGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST /api/tickets/query-fields", r.Method+" "+r.URL.Path)
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()
	refused := errors.New("test write refused")
	client := New(srv.URL, "").GuardMutations(func(func() error) error { return refused })
	_, err := client.ListTicketsWithFields(t.Context(), false, pluginwire.TicketFieldQuery{Fields: []string{"p/flag"}})
	require.NoError(t, err)
	_, err = client.PatchTicketFields(t.Context(), "query-fields", web.TicketFieldPatch{})
	require.ErrorIs(t, err, refused)
	require.ErrorIs(t, client.UpdateTicket("query-fields", web.UpdateTicketRequest{}), refused)
	_, err = client.CreateTicketWithFields(t.Context(), web.CreateTicketRequest{})
	require.ErrorIs(t, err, refused)
	for _, req := range []web.TemplateTicketRequest{{}, {SchemaRevision: "s", Fields: map[string]any{"p/flag": true}}} {
		_, err = client.CreateTemplateTicket(req)
		require.ErrorIs(t, err, refused)
	}
}
