package web

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecodeFollowUpRequest(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, body, want string
	}{
		{"linked from ticket", `{"source":"kon-1","mode":"linked","template":"fix"}`, ""},
		{"in place from commit", `{"source":"kon-1","mode":"in_place","template":"fix","delivery":{"kind":"commit","invocation":"inv","sha":"` + sha + `"},"preview_token":"t"}`, ""},
		{"title is decided by the template", `{"source":"kon-1","mode":"linked","template":"fix","title":"x"}`, "title cannot be set"},
		{"path is decided by the source", `{"source":"kon-1","mode":"linked","template":"fix","path":"/tmp"}`, "path cannot be set"},
		{"status is always open", `{"source":"kon-1","mode":"linked","template":"fix","status":"todo"}`, "status cannot be set"},
		{"unknown field", `{"source":"kon-1","mode":"linked","template":"fix","extra":1}`, "unknown field"},
		{"duplicate key", `{"source":"kon-1","mode":"linked","template":"fix","template":"other"}`, "duplicate key template"},
		{"unknown mode", `{"source":"kon-1","mode":"fork","template":"fix"}`, "mode must be linked or in_place"},
		{"unsafe source", `{"source":"../x","mode":"linked","template":"fix"}`, "source must be a ticket ID"},
		{"delivery without invocation", `{"source":"kon-1","mode":"linked","template":"fix","delivery":{"kind":"commit","sha":"` + sha + `"}}`, "needs the invocation"},
		{"pull request without url", `{"source":"kon-1","mode":"linked","template":"fix","delivery":{"kind":"pull_request","invocation":"inv"}}`, "pull request URL"},
		{"unknown delivery kind", `{"source":"kon-1","mode":"linked","template":"fix","delivery":{"kind":"tag","invocation":"inv"}}`, "delivery kind"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var req FollowUpRequest
			err := DecodeFollowUpRequest(strings.NewReader(tc.body), &req)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}
