package daemon

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func creationCatalog(version int) pluginwire.TicketFieldCatalog {
	catalog := pluginwire.TicketFieldCatalog{}
	for name, kind := range map[string]string{"ready": "bool", "rank": "int", "annotation": "string"} {
		catalog["triage/"+name] = pluginwire.TicketFieldSchema{
			Identity: "test/triage", Version: version,
			Name: name, Type: kind,
		}
	}
	return catalog
}

func TestTemplateTicketFieldConfirmation(t *testing.T) {
	h, d := newTypedTemplateDaemon(t)
	cfg := *d.config()
	cfg.TicketFields = creationCatalog(1)
	d.cfg.Store(&cfg)
	req := typedTemplateRequest(h)
	req.Status = "todo"
	req.SchemaRevision = cfg.TicketFields.Revision()
	req.Fields = map[string]any{"triage/ready": false, "triage/rank": float64(0), "triage/annotation": ""}
	before := boardTickets(t, h.tasksDir)
	preview, err := d.PreviewTemplateTicket(t.Context(), req)
	require.NoError(t, err)
	require.NotEmpty(t, preview.PreviewToken)
	require.Equal(t, req.SchemaRevision, preview.SchemaRevision)
	req.PreviewToken = preview.PreviewToken
	req.Fields["triage/ready"] = true
	require.Equal(t, map[string]any{"triage/ready": false, "triage/rank": 0, "triage/annotation": ""}, preview.Fields)
	_, err = d.CreateTemplateTicket(t.Context(), req)
	require.ErrorIs(t, err, web.ErrInvalidState)
	req.Fields["triage/ready"] = "false"
	_, err = d.PreviewTemplateTicket(t.Context(), req)
	require.ErrorIs(t, err, web.ErrInvalidConfig)
	req.Fields["triage/ready"] = false

	next := cfg
	next.TicketFields = creationCatalog(2)
	d.cfg.Store(&next)
	_, err = d.CreateTemplateTicket(t.Context(), req)
	require.ErrorIs(t, err, web.ErrInvalidState)
	req.SchemaRevision = next.TicketFields.Revision()
	_, err = d.CreateTemplateTicket(t.Context(), req)
	require.ErrorContains(t, err, "changed after the preview")
	require.Equal(t, before, boardTickets(t, h.tasksDir))
	require.Zero(t, d.queue.Len())

	fresh, err := d.PreviewTemplateTicket(t.Context(), req)
	require.NoError(t, err)
	req.PreviewToken = fresh.PreviewToken
	info, err := d.CreateTemplateTicket(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, 1, d.queue.Len())
	stored := h.readTask(info.ID + ".md")
	require.Equal(t, fresh.Fields, fieldState(stored, next.TicketFields).Fields)
	require.Equal(t, fresh.Fields, fieldState(d.tickets[info.ID].ticket, next.TicketFields).Fields)
}

func TestPluginFieldPlainCreationPublication(t *testing.T) {
	h := newHarness(t)
	h.cfg.TicketFields = creationCatalog(1)
	d := h.newDaemon(h.cfg)
	cfg := d.config()
	req := web.CreateTicketRequest{Title: "Draft", Path: h.repoDir, Status: "open",
		Fields: map[string]any{"triage/ready": false}, SchemaRevision: cfg.TicketFields.Revision()}
	body, err := json.Marshal(req)
	require.NoError(t, err)
	_, err = d.pluginHost("triage").CreateTicket(t.Context(), body)
	require.ErrorContains(t, err, "direct operator")
	plan, err := planTicketCreation(t.Context(), cfg, req, d.findBranchHandover(cfg, ""))
	require.NoError(t, err)
	next := *cfg
	next.TicketFields = creationCatalog(2)
	d.cfg.Store(&next)
	_, err = d.publishTicketCreation(t.Context(), plan)
	require.ErrorIs(t, err, web.ErrInvalidState)
	require.Empty(t, boardTickets(t, h.tasksDir))
	req.SchemaRevision = next.TicketFields.Revision()
	info, err := d.CreateTicket(req)
	require.NoError(t, err)
	stored := h.readTask(info.ID + ".md")
	require.Equal(t, req.Fields, fieldState(stored, next.TicketFields).Fields)
}
