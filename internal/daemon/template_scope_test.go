package daemon

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestTemplateProjectScopeUsesTheResolvedTarget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		projects []string
		allowed  bool
	}{
		{"global template", nil, true},
		{"scoped to the PR's project", []string{"local"}, true},
		{"scoped to another project", []string{"other"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newTicketInputDaemon(t)
			h.cfg.Projects["other"] = config.Project{Path: t.TempDir()}
			tmpl := h.cfg.Templates["address-review"]
			tmpl.Projects = tc.projects
			h.cfg.Templates["address-review"] = tmpl
			d := h.newDaemon(h.cfg)
			inputs := prInputPatch(prTestSHA, "main")
			inputs["scope"] = json.RawMessage(`"all"`)
			// The client names the other project's path; the pull request decides the target.
			req := web.TemplateTicketRequest{Template: "address-review", Path: h.cfg.Projects["other"].Path, Inputs: inputs}
			preview, err := d.PreviewTemplateTicket(t.Context(), req)
			legacy := web.CreateTicketRequest{Template: "address-review", Path: req.Path, Inputs: inputs}
			_, legacyErr := d.CreateTicket(legacy)
			if !tc.allowed {
				require.ErrorIs(t, err, web.ErrInvalidConfig)
				require.ErrorContains(t, err, "only for projects other, not local")
				require.ErrorContains(t, legacyErr, "only for projects other, not local", "the older create route applies the same rule")
				require.Empty(t, d.ListTickets(web.ListTicketsOptions{}))
				return
			}
			require.NoError(t, err)
			require.NoError(t, legacyErr)
			require.Equal(t, "local", preview.Project)
			req.PreviewToken = preview.PreviewToken
			_, err = d.CreateTemplateTicket(t.Context(), req)
			require.NoError(t, err)
		})
	}
}

func TestTemplateDefaultsFillOnlyOmittedInputs(t *testing.T) {
	h, _ := newTicketInputDaemon(t)
	tmpl := h.cfg.Templates["address-review"]
	tmpl.Defaults = map[string]any{"scope": "every comment"}
	h.cfg.Templates["address-review"] = tmpl
	d := h.newDaemon(h.cfg)
	for _, tc := range []struct {
		name, scope, want string
	}{
		{"omitted", "", "every comment"},
		{"explicit", `"only nits"`, "only nits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs := prInputPatch(prTestSHA, "main")
			if tc.scope != "" {
				inputs["scope"] = json.RawMessage(tc.scope)
			}
			preview, err := d.PreviewTemplateTicket(t.Context(), web.TemplateTicketRequest{Template: "address-review", Inputs: inputs})
			require.NoError(t, err)
			require.Contains(t, preview.Body, "Handle "+tc.want+" on")
			require.Equal(t, tc.want, preview.Inputs["scope"])
		})
	}
	preview, err := d.PreviewTemplateTicket(t.Context(), web.TemplateTicketRequest{Template: "address-review", Inputs: prInputPatch(prTestSHA, "main")})
	require.NoError(t, err)
	created, err := d.CreateTemplateTicket(t.Context(), web.TemplateTicketRequest{Template: "address-review", Inputs: prInputPatch(prTestSHA, "main"), PreviewToken: preview.PreviewToken})
	require.NoError(t, err)
	require.Equal(t, "every comment", h.readTask(created.ID + ".md").Inputs["scope"], "the default is stored like a typed value")
}
