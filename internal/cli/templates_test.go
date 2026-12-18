package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

type fakeTemplateLookups struct {
	queries []web.PRLookupQuery
	result  web.PRLookupResult
}

func (f *fakeTemplateLookups) LookupPullRequest(q web.PRLookupQuery) (web.PRLookupResult, error) {
	f.queries = append(f.queries, q)
	return f.result, nil
}

func (f *fakeTemplateLookups) LookupBranch(string, string, string) (web.BranchLookupResult, error) {
	return web.BranchLookupResult{}, nil
}

func TestTemplatePullRequestInputForms(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	found := web.PRLookupResult{Status: "found", PR: &web.GitHubPRInfo{URL: "https://github.com/example/repo/pull/7", SHA: sha,
		Head: "feature/x", Base: "main", Path: "/repo", State: "merged", HeadRepo: "someone/repo"}}
	detail := TemplateDetail{WorkflowInputs: []config.InputDefinition{
		{ID: "pr", Label: "PR", Type: config.InputGitHubPR},
		{ID: "upstream", Label: "Upstream", Type: config.InputGitHubPRRef, Mode: config.InputModeReference},
	}}
	for _, tc := range []struct {
		name, id, value string
		result          web.PRLookupResult
		want            web.PRLookupQuery
		wantJSON        string
		wantErr         string
	}{
		{name: "link", id: "pr", value: "https://github.com/example/repo/pull/7", result: found,
			want:     web.PRLookupQuery{URL: "https://github.com/example/repo/pull/7", Mode: "checkout"},
			wantJSON: `{"base":"main","expected_branch":"feature/x","expected_path":"/repo","head":"` + sha + `","url":"https://github.com/example/repo/pull/7"}`},
		{name: "project and branch", id: "pr", value: "web:feature/x", result: found, want: web.PRLookupQuery{Project: "web", Branch: "feature/x", Mode: "checkout"}},
		{name: "source ticket reference", id: "upstream", value: "kon-abcd", result: found,
			want:     web.PRLookupQuery{Source: "kon-abcd", Mode: "reference"},
			wantJSON: `{"head_repo":"someone/repo","sha":"` + sha + `","state":"merged","url":"https://github.com/example/repo/pull/7"}`},
		{name: "ambiguous", id: "pr", value: "web:feature/x", want: web.PRLookupQuery{Project: "web", Branch: "feature/x", Mode: "checkout"},
			result: web.PRLookupResult{Status: "ambiguous", Error: "2 pull requests in example/repo have the head branch feature/x. Choose one.",
				Matches: []web.GitHubPRInfo{{URL: "https://github.com/example/repo/pull/9", State: "open"}, {URL: "https://github.com/example/repo/pull/8", State: "merged"}}},
			wantErr: "Choose one. Pass one of these links: https://github.com/example/repo/pull/9 (open); https://github.com/example/repo/pull/8 (merged)"},
		{name: "unrecognized", id: "pr", value: "not a ticket", wantErr: "expected a pull request URL, PROJECT:BRANCH or a ticket ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookups := &fakeTemplateLookups{result: tc.result}
			inputs, _, err := TemplateInputs(detail, []TemplateInputValue{{ID: tc.id, Value: tc.value}}, lookups)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []web.PRLookupQuery{tc.want}, lookups.queries)
			if tc.wantJSON != "" {
				var got, want any
				require.NoError(t, json.Unmarshal(inputs[tc.id], &got))
				require.NoError(t, json.Unmarshal([]byte(tc.wantJSON), &want))
				require.Equal(t, want, got)
			}
		})
	}
}

func TestPrintTemplateShowsScopeAndDefaults(t *testing.T) {
	detail := TemplateDetail{ID: "audit",
		Name: "Audit", Pipeline: "review", Title: "Audit", Group: "Review", Projects: []string{"api", "web"},
		Defaults: map[string]any{"scope": "docs", "dry_run": true},
		TemplateInputs: []config.InputDefinition{
			{ID: "scope", Label: "Scope", Type: config.InputText},
			{ID: "dry_run", Label: "Dry run", Type: config.InputBoolean},
		}}
	var out strings.Builder
	require.NoError(t, PrintTemplate(&out, detail))
	text := out.String()
	for _, want := range []string{"Group: Review\n", "Projects: api, web\n", "(default: docs)", "true or false (default: true)"} {
		require.Contains(t, text, want)
	}
}
