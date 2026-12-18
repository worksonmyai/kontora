package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

type branchLookupTestService struct {
	*mockService
	lookup func(ctx context.Context, project, branch, base, ticketID string) BranchLookupResult
}

func (s *branchLookupTestService) LookupBranch(ctx context.Context, project, branch, base, ticketID string) BranchLookupResult {
	return s.lookup(ctx, project, branch, base, ticketID)
}

func TestHandleBranchLookupAndConflicts(t *testing.T) {
	found := BranchLookupResult{Status: "found", Branch: &GitBranchInfo{Project: "repo", Path: "~/repo", Branch: "feature/x",
		Source: "origin", SHA: "aaa", OriginSHA: "aaa", Base: "release", BaseSHA: "bbb"}}
	changed := BranchLookupResult{Status: "changed", Branch: found.Branch, Error: "Review the new values."}
	svc := &branchLookupTestService{
		mockService: &mockService{createFn: func(CreateTicketRequest) (TicketInfo, error) {
			return TicketInfo{}, fmt.Errorf("saving: %w", &BranchLookupError{Result: changed})
		}},
		lookup: func(ctx context.Context, project, branch, base, ticketID string) BranchLookupResult {
			require.NoError(t, ctx.Err())
			require.Equal(t, []string{"repo", "feature/x", "release", "kon-1"}, []string{project, branch, base, ticketID})
			return found
		},
	}
	srv := startHandlerTestServer(t, svc)
	res := get(t, srv, "/api/branch-lookup?project=repo&branch=feature%2Fx&base=release&ticket=kon-1")
	require.Equal(t, http.StatusOK, res.statusCode)
	var got BranchLookupResult
	require.NoError(t, json.Unmarshal([]byte(res.body), &got))
	require.Equal(t, found, got)

	res = post(t, srv, "/api/tickets", `{"template":"resolve","inputs":{"target":{"project":"repo","branch":"feature/x","sha":"old"}}}`)
	require.Equal(t, http.StatusConflict, res.statusCode)
	require.NoError(t, json.Unmarshal([]byte(res.body), &got))
	require.Equal(t, changed, got)
}
