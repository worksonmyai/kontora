package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

type prLookupTestService struct {
	*mockService
	lookup func(context.Context, PRLookupQuery) PRLookupResult
}

func (s *prLookupTestService) LookupPullRequest(ctx context.Context, q PRLookupQuery) PRLookupResult {
	return s.lookup(ctx, q)
}

func TestHandlePRLookupReturnsState(t *testing.T) {
	link := "https://github.com/example/repo/pull/42/files?q=a&b=x"
	svc := &prLookupTestService{mockService: &mockService{}, lookup: func(ctx context.Context, q PRLookupQuery) PRLookupResult {
		require.NoError(t, ctx.Err())
		require.Equal(t, PRLookupQuery{URL: link}, q)
		return PRLookupResult{Status: "fork", PR: &GitHubPRInfo{URL: "https://github.com/example/repo/pull/42", Repo: "example/repo",
			Number: 42, Head: "new-branch", Base: "main", Fork: "someone/repo", State: "open", Project: "name", Path: "~/known/repo"}, Error: "Forks are not supported."}
	}}
	srv := startHandlerTestServer(t, svc)
	res := get(t, srv, "/api/pr-lookup?url="+url.QueryEscape(link))
	require.Equal(t, http.StatusOK, res.statusCode)
	var response PRLookupResult
	require.NoError(t, json.Unmarshal([]byte(res.body), &response))
	require.Equal(t, "fork", response.Status)
	require.Equal(t, "someone/repo", response.PR.Fork)
	require.Equal(t, "name", response.PR.Project)
}

func TestHandlePRLookupQueryForms(t *testing.T) {
	var got []PRLookupQuery
	svc := &prLookupTestService{mockService: &mockService{}, lookup: func(_ context.Context, q PRLookupQuery) PRLookupResult {
		got = append(got, q)
		return PRLookupResult{Status: "ambiguous", Matches: []GitHubPRInfo{{Number: 1}, {Number: 2}}}
	}}
	srv := startHandlerTestServer(t, svc)
	for _, tc := range []struct {
		query string
		want  *PRLookupQuery
	}{
		{"project=web&branch=feature%2Fa", &PRLookupQuery{Project: "web", Branch: "feature/a"}},
		{"source=kon-abcd&mode=reference&ticket=kon-efgh", &PRLookupQuery{Source: "kon-abcd", Mode: "reference", Ticket: "kon-efgh"}},
		{"project=web", nil},
		{"url=https%3A%2F%2Fgithub.com%2Fa%2Fb%2Fpull%2F1&source=kon-abcd", nil},
		{"", nil},
		{"source=kon-abcd&mode=write", nil},
	} {
		t.Run(tc.query, func(t *testing.T) {
			got = nil
			res := get(t, srv, "/api/pr-lookup?"+tc.query)
			require.Equal(t, http.StatusOK, res.statusCode)
			var response PRLookupResult
			require.NoError(t, json.Unmarshal([]byte(res.body), &response))
			if tc.want == nil {
				require.Equal(t, "invalid", response.Status)
				require.Empty(t, got, "an invalid query never reaches GitHub")
				return
			}
			require.Equal(t, []PRLookupQuery{*tc.want}, got)
			require.Len(t, response.Matches, 2)
		})
	}
}

func TestTicketTemplateRequestAndPRConflictResponses(t *testing.T) {
	want := PRLookupResult{Status: "changed", PR: &GitHubPRInfo{URL: "https://github.com/example/repo/pull/42", SHA: "new-head", Base: "release"}, Error: "Review the updated pull request."}
	conflict := fmt.Errorf("saving: %w", &PRLookupError{Result: want})
	svc := &mockService{
		createFn: func(req CreateTicketRequest) (TicketInfo, error) {
			require.Equal(t, "inspect", req.Template)
			require.Empty(t, req.Title)
			require.Empty(t, req.Path)
			require.Contains(t, req.Inputs, "pull_request")
			return TicketInfo{}, conflict
		},
		updateFn: func(id string, req UpdateTicketRequest) error {
			require.Equal(t, "tst-42", id)
			require.Equal(t, "review-pr", *req.Pipeline)
			require.Contains(t, req.Inputs, "pull_request")
			return conflict
		},
	}
	srv := startHandlerTestServer(t, svc)
	const input = `"inputs":{"pull_request":{"url":"https://github.com/example/repo/pull/42","head":"old-head","base":"main"}}`
	for _, res := range []httpResult{
		post(t, srv, "/api/tickets", `{"template":"inspect",`+input+`}`),
		put(t, srv, "/api/tickets/tst-42", `{"pipeline":"review-pr",`+input+`}`),
	} {
		require.Equal(t, http.StatusConflict, res.statusCode)
		var actual PRLookupResult
		require.NoError(t, json.Unmarshal([]byte(res.body), &actual))
		require.Equal(t, want, actual)
	}
}

func TestConfigIncludesWorkflowInputMetadataAndTemplates(t *testing.T) {
	defs := []config.InputDefinition{{ID: "pull_request", Label: "Pull request", Type: config.InputGitHubPR, Required: true, Placeholder: "Paste a PR link"}}
	tmpl := config.TicketTemplate{Name: "Inspect", Pipeline: "review-pr", Description: "Reads the PR.",
		Title: "Inspect #{{ inputs.pull_request.number }}", Body: "Inspect PR.", Inputs: []config.InputDefinition{}}
	svc := &mockService{configInfo: ConfigInfo{
		Pipelines:     []string{"review-pr"},
		PipelineInfos: []PipelineInfo{{Name: "review-pr", Stages: []string{"review"}, Inputs: defs, Pushes: true}},
		Templates:     []TemplateInfo{{ID: "inspect", TicketTemplate: tmpl}},
	}}
	srv := startHandlerTestServer(t, svc)
	res := get(t, srv, "/api/config")
	require.Equal(t, http.StatusOK, res.statusCode)
	var decoded ConfigInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &decoded))
	require.Equal(t, svc.configInfo.Templates, decoded.Templates)
	require.Equal(t, svc.configInfo.PipelineInfos, decoded.PipelineInfos)
	require.Contains(t, res.body, `"pipelines":["review-pr"]`)
	require.Contains(t, res.body, `"type":"github_pr","required":true,"placeholder":"Paste a PR link"`)
}
