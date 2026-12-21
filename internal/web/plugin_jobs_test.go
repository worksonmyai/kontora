package web

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type pluginJobStub struct {
	TicketService
	calls []string
	rows  []pluginwire.JobStatus
}

func (s *pluginJobStub) PluginJobs(context.Context) ([]pluginwire.JobStatus, error) {
	s.calls = append(s.calls, "list")
	return s.rows, nil
}

func (s *pluginJobStub) PluginJob(_ context.Context, id string) (pluginwire.JobStatus, error) {
	s.calls = append(s.calls, "read "+id)
	if id != s.rows[0].ID {
		return pluginwire.JobStatus{}, &pluginwire.ResourceError{Code: "not_found", Message: "job not found"}
	}
	return s.rows[0], nil
}

func (s *pluginJobStub) CancelPluginJob(_ context.Context, id string) (pluginwire.JobStatus, error) {
	s.calls = append(s.calls, "cancel "+id)
	s.rows[0].Status = "cancelled"
	return s.rows[0], nil
}

func TestPluginJobRoutes(t *testing.T) {
	svc := &pluginJobStub{}
	srv := pluginTestServer(t, svc, "secret")
	open := pluginTestServer(t, svc, "")
	for _, tc := range []struct{ path, body string }{{"jobs", ""}, {"jobs/j-1", ""}, {"jobs/j-1/cancel", "{}"}} {
		for _, server := range []*Server{srv, open} {
			w := pluginHTTP(server, tc.path, tc.body)
			require.Equal(t, 401, w.Code, tc.path)
		}
	}
	for _, tc := range []struct{ path, body string }{
		{"jobs?board=other", ""}, {"jobs/a%2Fb", ""}, {"jobs/j-1?source=other", ""},
		{"jobs/a%2Fb/cancel", "{}"}, {"jobs/j-1/cancel", `{"id":"other"}`},
	} {
		w := pluginHTTP(srv, tc.path, tc.body, "Authorization", "Bearer secret")
		require.Equal(t, 400, w.Code, tc.path)
	}
	require.Empty(t, svc.calls)
	check := func(path, body, want string) {
		t.Helper()
		w := pluginHTTP(srv, path, body, "Authorization", "Bearer secret")
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.JSONEq(t, want, w.Body.String())
	}
	check("jobs", "", "[]")
	svc.rows = []pluginwire.JobStatus{{ID: "j-1", RequestID: "r1", Plugin: "ci", Job: "scan", Status: "running", Attempt: 2, Progress: "halfway"}}
	const row = `{"id":"j-1","request_id":"r1","plugin":"ci","job":"scan","status":"running","attempt":2,"progress":"halfway"}`
	check("jobs", "", "["+row+"]")
	check("jobs/j-1", "", row)
	check("jobs/j-1/cancel", "{}", `{"id":"j-1","request_id":"r1","plugin":"ci","job":"scan","status":"cancelled","attempt":2,"progress":"halfway"}`)
	w := pluginHTTP(srv, "jobs/expired", "", "Authorization", "Bearer secret")
	require.Equal(t, 404, w.Code)
	require.Equal(t, []string{"list", "list", "read j-1", "cancel j-1", "read expired"}, svc.calls)
}
