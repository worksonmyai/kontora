package session

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/runoutput"
)

func TestDecodeStandaloneOutputs(t *testing.T) {
	const prefix, suffix = `{"documents":[{"title":"`, `","path":"notes.md"}]}`
	title := strings.Repeat("x", MaxResultBytes-len(prefix)-len(suffix))
	out, err := DecodeOutputs([]byte(prefix + title + suffix))
	require.NoError(t, err)
	require.Equal(t, &runoutput.Outputs{Documents: []runoutput.Document{{Title: title, Path: "notes.md"}}}, out)

	for _, tc := range []struct{ name, raw, want string }{
		{"too large", prefix + title + "x" + suffix, "result exceeds"},
		{"invalid UTF-8", prefix + "\xff" + suffix, "UTF-8"},
		{"unpaired surrogate", prefix + `\udc00` + suffix, "Unicode"},
		{"duplicate key", prefix + `one","titl\u0065":"two` + suffix, `duplicate outputs.documents[0] field "title"`},
		{"trailing data", prefix + "notes" + suffix + `{}`, "unexpected data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeOutputs([]byte(tc.raw))
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, got)
		})
	}
}

func TestValidateSavedOutputSize(t *testing.T) {
	const overhead = len(`{"documents":[{"title":"","path":"notes.md"}]}`)
	out := &runoutput.Outputs{Documents: []runoutput.Document{{Title: strings.Repeat("&", MaxResultBytes-overhead), Path: "notes.md"}}}
	require.NoError(t, ValidateOutputs(out))
	out.Documents[0].Title += "x"
	require.ErrorContains(t, ValidateOutputs(out), "result exceeds")
}

func TestStandaloneOutputsDoNotGrantAgentPermissions(t *testing.T) {
	out, err := DecodeOutputs([]byte(`{"documents":[{"title":"Guide","path":"guide.md"}]}`))
	require.NoError(t, err)
	result := Result{Outcome: "complete", Summary: "Wrote guide", Outputs: out}
	inv := Invocation{Version: GraphResultVersion, TicketID: "test"}
	require.ErrorContains(t, ValidateInvocationResult(result, inv), "outputs require a graph agent invocation")
	inv.AllowOutputs = true
	require.NoError(t, ValidateInvocationResult(result, inv))
}
