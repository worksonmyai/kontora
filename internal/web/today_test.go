package web

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

type todayTestService struct {
	mockService
	read, write atomic.Int32
}

func (s *todayTestService) GetToday(project string) (TodayInfo, error) {
	s.read.Add(1)
	if project != "my repo" {
		return TodayInfo{}, ErrTodayProject
	}
	return TodayInfo{Shipped: 2}, nil
}

func (s *todayTestService) RewriteToday(_ context.Context, project string) (TodayBriefing, error) {
	s.write.Add(1)
	switch project {
	case "busy":
		return TodayBriefing{}, ErrTodayBriefingBusy
	case "unavailable":
		return TodayBriefing{}, ErrTodayBriefingUnavailable
	default:
		return TodayBriefing{Headline: "Two tickets shipped."}, nil
	}
}

func TestTodayRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body string
		status, read, write      int
		authorized               bool
	}{
		{"read without writing", "GET", "/api/today?project=my+repo", `"shipped":2`, 200, 1, 0, true},
		{"invalid project", "GET", "/api/today?project=bad", "unknown Today project", 400, 1, 0, true},
		{"write on request", "POST", "/api/today/briefing?project=my+repo", "Two tickets shipped.", 200, 0, 1, true},
		{"write at capacity", "POST", "/api/today/briefing?project=busy", "already being written", 409, 0, 1, true},
		{"no assistant", "POST", "/api/today/briefing?project=unavailable", "not configured", 503, 0, 1, true},
		{"reject anonymous read", "GET", "/api/today", "", 401, 0, 0, false},
		{"reject anonymous write", "POST", "/api/today/briefing", "", 401, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &todayTestService{}
			srv := startAuthTestServer(t, svc, "secret")
			res := doAuthRequest(t, srv, tc.path, func(r *http.Request) {
				r.Method = tc.method
				if tc.authorized {
					r.Header.Set("Authorization", "Bearer secret")
				}
			})
			assert.Equal(t, tc.status, res.statusCode)
			assert.Contains(t, res.body, tc.body)
			assert.Equal(t, int32(tc.read), svc.read.Load())
			assert.Equal(t, int32(tc.write), svc.write.Load())
		})
	}
}
