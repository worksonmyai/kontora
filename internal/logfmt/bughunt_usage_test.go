package logfmt

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBugHuntClaudeUsageUsesLastSamplePerMessage(t *testing.T) {
	const input = `{"type":"assistant","message":{"id":"a","model":"claude-opus-4-6","usage":{"output_tokens":4},"content":[{"type":"thinking"}]}}
{"type":"assistant","message":{"id":"a","model":"claude-opus-4-6","usage":{"output_tokens":4},"content":[{"type":"text","text":"Checking"}]}}
{"type":"assistant","message":{"id":"a","model":"claude-opus-4-6","usage":{"input_tokens":1,"output_tokens":7,"cache_creation_input_tokens":3,"cache_read_input_tokens":2},"content":[{"type":"tool_use","id":"T1","name":"Read"}]}}
{"type":"assistant","message":{"id":"a","usage":{"output_tokens":8,"cache_read_input_tokens":0},"content":[{"type":"thinking"}]}}
{"type":"assistant","message":{"id":"a","model":"claude-opus-4-6","content":[{"type":"thinking"}]}}
{"type":"assistant","message":{"model":"claude-haiku-4-5","usage":{"output_tokens":2},"content":[{"type":"text","text":"h1"}]}}
{"type":"assistant","message":{"model":"claude-haiku-4-5","usage":{"output_tokens":2},"content":[{"type":"text","text":"h2"}]}}
{"type":"system","subtype":"compact_boundary","compactMetadata":{"preTokens":30000}}
{"type":"assistant","message":{"model":"<synthetic>","usage":{"output_tokens":0},"content":[{"type":"text","text":"No response requested."}]}}`
	tape, err := Events(strings.NewReader(input))
	require.NoError(t, err)
	opus := Usage{Input: 1, Output: 8, CacheCreate: 3}
	assert.Equal(t, ClaudeUsageRevision, tape.UsageRevision)
	assert.True(t, UsageComplete(tape.Partial))
	assert.Equal(t, Usage{Input: 1, Output: 12, CacheCreate: 3}, tape.Totals)
	assert.Equal(t, map[string]Usage{"claude-opus-4-6": opus, "claude-haiku-4-5": {Output: 4}}, tape.ModelUsage)
	assert.Equal(t, "claude-haiku-4-5", tape.Model)
	require.Len(t, tape.Events, 7)
	assert.Equal(t, &opus, tape.Events[1].Usage)
	assert.Nil(t, tape.Events[2].Usage)
	assert.Equal(t, 1, tape.StableCount(), "the displayed usage can be revised on append")
	assert.Empty(t, tape.Events[6].Model, "the interruption is a text row, not a model change")
}

func TestBugHuntClaudeMessageWithNoUsageIsPartial(t *testing.T) {
	tape, err := Events(strings.NewReader(`{"type":"assistant","message":{"id":"a","model":"claude-opus-4-6","content":[{"type":"text","text":"unmeasured"}]}}`))
	require.NoError(t, err)
	assert.False(t, UsageComplete(tape.Partial))
	assert.Equal(t, "unmeasured", tape.Events[1].Text)
}

func TestBugHuntPiUsageByRecordedModel(t *testing.T) {
	const input = `{"type":"model_change","modelId":"first"}
{"type":"message","message":{"role":"assistant","usage":{"input":5,"output":2}}}
{"type":"message","message":{"role":"assistant","model":"second","usage":{"output":9}}}
{"type":"compaction","usage":{"input":1,"output":1}}`
	tape, err := EventsPi(strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, Usage{Input: 6, Output: 12}, tape.Totals)
	assert.Equal(t, map[string]Usage{"first": {Input: 5, Output: 2}, "second": {Output: 9}, "": {Input: 1, Output: 1}}, tape.ModelUsage)
}

func TestBugHuntToolSummariesKeepUTF8(t *testing.T) {
	cmd := strings.Repeat("a", 79) + "€ tail"
	arg := formatToolArg("bash", map[string]any{"command": cmd})
	assert.True(t, utf8.ValidString(arg))
	assert.Equal(t, " "+strings.Repeat("a", 79)+"...", arg)

	output := strings.Repeat("b", 56) + "€ tail\nnext line"
	summary := formatToolResultSummary("bash", output)
	assert.True(t, utf8.ValidString(summary))
	assert.Equal(t, strings.Repeat("b", 56)+"... (+1 more lines)", summary)
}
