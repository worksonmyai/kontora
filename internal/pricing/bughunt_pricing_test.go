package pricing

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBugHuntResolveDatedClaude(t *testing.T) {
	for name, want := range map[string]string{
		"claude-haiku-4-5-20251001":            "anthropic/claude-haiku-4.5",
		"claude-sonnet-4-20250514":             "anthropic/claude-sonnet-4",
		"anthropic/claude-sonnet-4-5-20250929": "anthropic/claude-sonnet-4.5",
		"anthropic/claude-sonnet-4.5-20250929": "anthropic/claude-sonnet-4.5",
		"claude-opus-4-5-20251101":             "anthropic/claude-opus-4.5",
		"claude-opus-4-1-20250805":             "anthropic/claude-opus-4.1",
		"claude-opus-4-6[1m]":                  "anthropic/claude-opus-4.6",
		"anthropic/claude-opus-4-6[1m]:high":   "anthropic/claude-opus-4.6",
	} {
		t.Run(name, func(t *testing.T) {
			model, ok := Resolve(name)
			require.True(t, ok)
			assert.Equal(t, want, model.ID)
		})
	}
	base := "anthropic/claude-sonnet-4"
	snapshot := "anthropic/claude-sonnet-4-20250514"
	c := catalog{models: map[string]Model{base: {ID: base}, snapshot: {ID: snapshot}}}
	for input, want := range map[string]string{snapshot: snapshot, "claude-sonnet-4-20250514": base} {
		model, ok := c.resolve(input)
		require.True(t, ok)
		assert.Equal(t, want, model.ID)
	}
	for _, name := range []string{"other/claude-haiku-4-5-20251001", "claude-opus-4-5-20259999", "claude-opus-4-6[2m]"} {
		_, ok := Resolve(name)
		assert.False(t, ok, name)
	}
}

func TestBugHuntCatalogNewModelBaseRates(t *testing.T) {
	// OpenRouter https://openrouter.ai/api/v1/models, checked 2026-12-06 UTC.
	// Match each data[].pricing base field, not long-context or 1h overrides.
	for _, tc := range []struct {
		alias, id, total string
		rates            Rates
	}{
		{"gpt-6.2-sol", "openai/gpt-6.2-sol", "14.600000", Rates{"0.000002", "0.00001", "0.0000001", "0.0000025"}},
		{"claude-fable-5-2", "anthropic/claude-fable-5.2", "58.200000", Rates{"0.000008", "0.00004", "0.0000002", "0.00001"}},
	} {
		t.Run(tc.alias, func(t *testing.T) {
			model, ok := Resolve(tc.alias)
			require.True(t, ok)
			assert.Equal(t, Model{ID: tc.id, Pricing: tc.rates}, model)
			amount, ok := Estimate(tc.alias, Usage{Input: 1_000_000, Output: 1_000_000, CacheRead: 1_000_000, CacheWrite: 1_000_000})
			require.True(t, ok)
			assert.Equal(t, tc.total, amount.String())
		})
	}
}
