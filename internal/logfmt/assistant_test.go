package logfmt

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScanAssistantTextSessionFormats(t *testing.T) {
	since := time.UnixMilli(1754870864744)
	tests := []struct {
		name, jsonl string
		pi          bool
		want        []string
	}{
		{
			name: "Claude session and stream-json",
			jsonl: `{"type":"assistant","timestamp":"2025-08-11T00:00:00Z","message":{"content":[{"type":"text","text":"previous attempt"}]}}
{"type":"system","subtype":"init","model":"not assistant text"}
{"type":"assistant","timestamp":"2025-08-12T00:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"current attempt"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"stream output"}]}}`,
			want: []string{"current attempt", "stream output"},
		},
		{
			name: "Pi v1 without a tree",
			pi:   true,
			jsonl: `{"type":"session","version":1}
{"type":"message","message":{"role":"assistant","timestamp":1754870864743,"content":[{"type":"text","text":"previous attempt"}]}}
{"type":"message","message":{"role":"user","timestamp":1754870864744,"content":"user prompt"}}
{"type":"message","message":{"role":"assistant","timestamp":1754870864744,"content":[{"type":"text","text":"current attempt"}]}}`,
			want: []string{"current attempt"},
		},
		{
			name: "Pi v2 with a tree and hook messages",
			pi:   true,
			jsonl: `{"type":"session","version":2}
{"type":"message","id":"m1","parentId":null,"timestamp":"2025-08-11T00:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"previous attempt"}]}}
{"type":"message","id":"m2","parentId":"m1","timestamp":"2025-08-12T00:00:00Z","message":{"role":"assistant","timestamp":1754870864743,"content":[{"type":"text","text":"current attempt"}]}}
{"type":"message","id":"m3","parentId":"m2","message":{"role":"hookMessage","content":[{"type":"text","text":"hook output"}]}}`,
			want: []string{"current attempt"},
		},
		{
			name: "Pi v3 with numeric entry timestamps and undated records",
			pi:   true,
			jsonl: `{"type":"session","version":3}
{"type":"message","id":"m1","parentId":null,"timestamp":1754870864743,"message":{"role":"assistant","content":[{"type":"text","text":"previous attempt"}]}}
{"type":"message","id":"m2","parentId":"m1","timestamp":1754870864744,"message":{"role":"assistant","usage":{"input":"not a number"},"content":[{"type":"thinking","thinking":"not assistant text"},{"type":"text","text":"current attempt"}]}}
{"type":"message","id":"m3","parentId":"m2","message":{"role":"assistant","content":[{"type":"text","text":"undated output"}]}}`,
			want: []string{"current attempt", "undated output"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			err := ScanAssistantText(strings.NewReader(tt.jsonl), tt.pi, since, func(text string) bool {
				got = append(got, text)
				return true
			})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestScanAssistantTextPreservesPrefixOnReadError(t *testing.T) {
	r := io.MultiReader(
		strings.NewReader(`{"type":"assistant","message":{"content":[{"type":"text","text":"earlier failure"}]}}`+"\n"),
		iotest.ErrReader(io.ErrUnexpectedEOF),
	)
	var got []string
	err := ScanAssistantText(r, false, time.Time{}, func(text string) bool {
		got = append(got, text)
		return true
	})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, []string{"earlier failure"}, got)
}
