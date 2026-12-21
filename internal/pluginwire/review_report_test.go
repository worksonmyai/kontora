package pluginwire

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReviewReportWire(t *testing.T) {
	report := ReviewReport{ID: "r1", Run: 2, Stage: "build", Project: "demo"}
	data, err := json.Marshal(report)
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"r1","run":2,"stage":"build","project":"demo"}`, string(data))
	report.Head = "abc"
	report.External = &ReviewReference{Repository: "org/demo", ReviewID: "42"}
	data, err = json.Marshal(ViewTicket{ID: "ticket", Review: &report})
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"ticket","source":"","title":"","status":"","stage":"","pipeline":"","review":{"id":"r1","run":2,"stage":"build","project":"demo","head":"abc","external":{"repository":"org/demo","review_id":"42"}}}`, string(data))
	for _, v := range []any{ViewRequest{ReportID: report.ID}, ControlInspection{ReportID: report.ID}} {
		data, err = json.Marshal(v)
		require.NoError(t, err)
		require.Contains(t, string(data), `"report_id":"r1"`)
	}
	for _, v := range []any{ViewRequest{}, ControlInspection{}, ViewTicket{}} {
		data, err = json.Marshal(v)
		require.NoError(t, err)
		require.NotContains(t, string(data), `"report_id"`)
		require.NotContains(t, string(data), `"review"`)
	}
}

func TestReviewReportDeadlineAndBinding(t *testing.T) {
	desc := ViewDescriptor{ID: "ci/report", Kind: "workflow_evidence", Label: "Report", Commands: []string{"ci/refresh"}, Features: []string{"view_controls", "review_report"}}
	tickets := map[string]bool{"t": true}
	data := json.RawMessage(`{"expires_at":1234,"components":[{"type":"table","columns":["Run"],"rows":[["build"]],"actions":[{"type":"button","command":"refresh","ticket":"t","row":1}]}]}`)
	model, err := DecodeView(data, desc, tickets)
	require.NoError(t, err)
	out := BindView(model, desc, []CommandDescriptor{{ID: "ci/refresh", Scope: "ticket"}}, "t", nil)
	require.Equal(t, int64(1234), out.ExpiresAt)
	out.BindReportControls("host-binding")
	require.Equal(t, "host-binding", out.Components[0].Actions[0].ReportBinding)
	_, err = DecodeView(json.RawMessage(`{"components":[{"type":"button","command":"refresh","report_binding":"fake"}]}`), desc, tickets)
	require.ErrorContains(t, err, "assigned by the host")
	_, err = DecodeView(json.RawMessage(`{"components":[],"expires_at":-1}`), desc, tickets)
	require.ErrorContains(t, err, "expires_at")
	desc.Features = []string{"view_controls"}
	_, err = DecodeView(data, desc, tickets)
	require.ErrorContains(t, err, "expires_at")
}

func TestReviewReportLocalOnly(t *testing.T) {
	review := ViewDescriptor{ID: "ci/report", Kind: "workflow_evidence", Label: "Report", Commands: []string{"ci/refresh"}, Features: []string{"view_controls", "review_report"}}
	legacy := ViewDescriptor{ID: "ci/legacy", Kind: "workflow_evidence", Label: "Legacy", Commands: []string{"ci/refresh", "ci/other"}}
	local := PluginCatalog{Views: []ViewDescriptor{review, legacy}, Commands: []CommandDescriptor{{ID: "ci/refresh", Scope: "ticket"}, {ID: "ci/other", Scope: "ticket"}}}
	peer := NewPeerCatalog(local, true, PeerViewFeatures().Negotiate("review_report", true))
	require.Empty(t, peer.Features)
	require.Equal(t, local.Commands[1:], peer.Commands)
	require.Len(t, peer.Views, 1)
	require.Equal(t, []string{"ci/other"}, peer.Views[0].Commands)
	_, err := peer.FilterView(review, ViewResponse{})
	require.ErrorContains(t, err, "unsupported peer view")
	require.Len(t, local.Views[1].Commands, 2)
}
