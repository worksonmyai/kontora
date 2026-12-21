package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPluginPageRequests(t *testing.T) {
	for _, tc := range []struct {
		name, fields, source string
		status               int
	}{
		{"filter", `"query":{"text":"ready"}`, "", 200},
		{"ticket", `"query":{},"tickets":["a"]`, "", 400},
		{"report", `"query":{},"report_id":"report"`, "", 400},
		{"control", `"query":{"text":"\u001b"}`, "", 400},
		{"peer", `"query":{}`, "remote", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/plugins/view", strings.NewReader(`{"board":"one","revision":"rev","source":"primary","view":"ci/list",`+tc.fields+`}`))
			r.SetPathValue("source", tc.source)
			w := httptest.NewRecorder()
			_, ok := decodePluginView(w, r)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, tc.status == 200, ok)
		})
	}
}
