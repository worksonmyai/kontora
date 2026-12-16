package lua

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestWebViewDeclaration(t *testing.T) {
	source := `return require('kontora').plugin {
  name = 'script-name',
  web_views = {
    {id = 'review', kind = 'human_review_queue', label = 'Review <outcomes> & notes'},
    {id = 'review-ci', kind = 'human_review_queue', label = 'Résultats CI'},
  },
}`
	p, desc, err := Load(t.Context(), scriptFS("review.lua", source), "review.lua", Options{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Close(context.Background())) })
	require.Equal(t, []pluginwire.WebViewDescriptor{
		{ID: "review", Kind: pluginwire.WebViewKindHumanReviewQueue, Label: "Review <outcomes> & notes"},
		{ID: "review-ci", Kind: pluginwire.WebViewKindHumanReviewQueue, Label: "Résultats CI"},
	}, desc.WebViews)
}

func TestWebViewDeclarationErrors(t *testing.T) {
	const view = `{id='review', kind='human_review_queue', label='Review outcomes'}`
	for _, tc := range []struct{ name, declaration, want string }{
		{"not an array", `fn`, "web_views must be a table"},
		{"hole", `{` + view + `, [3]=` + view + `}`, "array keys must be consecutive integers"},
		{"mapped view", `{review=` + view + `}`, "array keys must be consecutive integers"},
		{"mixed keys", `{` + view + `, review=` + view + `}`, "array keys must be consecutive integers"},
		{"not a view", `{fn}`, "web_views[1] must be a table"},
		{"duplicate", `{` + view + `, ` + view + `}`, `web_views[2]: duplicate id "review"`},
		{"unknown field", `{{id='review', kind='human_review_queue', label='Review', url='https://example.invalid'}}`, `unknown key "url"`},
		{"numeric field key", `{{'review', kind='human_review_queue', label='Review'}}`, "descriptor keys must be strings"},
		{"function field", `{{id='review', kind='human_review_queue', label=fn}}`, "label must be a string; got function"},
		{"numeric ID", `{{id=1, kind='human_review_queue', label='Review'}}`, "id must be a string; got number"},
		{"table kind", `{{id='review', kind={}, label='Review'}}`, "kind must be a string; got table"},
		{"missing ID", `{{kind='human_review_queue', label='Review'}}`, "web_views[1].id"},
		{"qualified ID", `{{id='plugin/review', kind='human_review_queue', label='Review'}}`, "must be a lowercase slug"},
		{"missing kind", `{{id='review', label='Review'}}`, `web_views[1].kind: unknown kind ""`},
		{"unknown kind", `{{id='review', kind='custom', label='Review'}}`, `unknown kind "custom"`},
		{"missing label", `{{id='review', kind='human_review_queue'}}`, "web_views[1].label"},
		{"blank label", `{{id='review', kind='human_review_queue', label=' '}}`, "plain text"},
		{"long label", `{{id='review', kind='human_review_queue', label=string.rep('é', 65)}}`, "plain text"},
		{"line break in label", `{{id='review', kind='human_review_queue', label='Review\nOutcomes'}}`, "plain text"},
		{"invalid UTF-8", `{{id='review', kind='human_review_queue', label=string.char(255)}}`, "plain text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := `local function fn() end
return require('kontora').plugin {name='script-name', web_views=` + tc.declaration + `}`
			_, _, err := Load(t.Context(), scriptFS("review.lua", source), "review.lua", Options{})
			require.ErrorContains(t, err, tc.want)
			require.ErrorIs(t, err, ErrInvalidDescriptor)
		})
	}
}
