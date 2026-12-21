package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginFieldCatalogReload(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "provider.lua")
	write := func(version, choices string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, `return require('kontora').plugin{
 name='provider',version='%s',api_version=2,required_features={'ticket_fields'},
 ticket_fields={{name='priority',type='string',enum={%s},sortable=true}}}`, version, choices), 0o600))
	}
	write("1", "'low','high'")
	extra := fmt.Sprintf("plugins_dir: %q\nplugins: {triage: {package: %q}}\n", dir, path)
	content := h.yaml(configOpts{extra: extra})
	d := h.newDaemonWithConfig(t, content, WithDebounce(time.Hour))
	startPluginHostTestDaemon(t, h, d)
	peer := startPluginCommandPeer(t, d)
	api := remoteActionAPI{base: strings.TrimSuffix(peer, "peer/v1/plugins/"), token: "local"}
	headers := http.Header{"X-Kontora-Plugin-Features": {"ticket_fields"}}
	var applied struct {
		Revision       string                        `json:"revision"`
		Fields         pluginwire.TicketFieldCatalog `json:"ticket_fields"`
		SchemaRevision string                        `json:"ticket_field_revision"`
	}
	api.requestWithHeaders(t, "GET", "plugins/catalog", nil, headers, http.StatusOK, &applied)
	require.Equal(t, d.config().TicketFields, applied.Fields)
	require.Equal(t, applied.Fields.Revision(), applied.SchemaRevision)
	const id = "triage/priority"
	require.Equal(t, "provider", applied.Fields[id].Identity)
	require.Equal(t, 1, applied.Fields[id].Version)
	legacy, _ := api.requestWithHeaders(t, "GET", "plugins/catalog", nil, nil, http.StatusOK, nil)
	require.NotContains(t, string(legacy), "ticket_fields")
	peerAPI := remoteActionAPI{base: peer, token: "first"}
	headers.Set("X-Kontora-Board", "owner")
	remote, _ := peerAPI.requestWithHeaders(t, "GET", "catalog", nil, headers, http.StatusOK, nil)
	require.NotContains(t, string(remote), "ticket_fields")
	require.NotContains(t, string(remote), id)

	write("2", "'low','low'")
	require.Error(t, d.reloadConfig())
	fields, err := d.TicketFieldCatalog(applied.Revision)
	require.NoError(t, err)
	require.Equal(t, applied.Fields, fields)
	fields[id].Enum[0] = "mutated"
	require.Equal(t, applied.Fields, d.config().TicketFields)

	write("2", "'high','low'")
	require.NoError(t, d.reloadConfig())
	_, err = d.TicketFieldCatalog(applied.Revision)
	require.Error(t, err)
	updated := d.config().TicketFields
	require.NotEqual(t, applied.SchemaRevision, updated.Revision())
	require.Equal(t, "provider", updated[id].Identity)
	require.Equal(t, 1, updated[id].Version)
	require.Equal(t, []string{"high", "low"}, updated[id].Enum)

	h.writeConfig(t, h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\n", dir)}))
	require.NoError(t, d.reloadConfig())
	require.Empty(t, d.config().TicketFields)
	var disabled struct {
		Fields pluginwire.TicketFieldCatalog `json:"ticket_fields"`
	}
	api.requestWithHeaders(t, "GET", "plugins/catalog", nil, headers, http.StatusOK, &disabled)
	require.Equal(t, pluginwire.TicketFieldCatalog{}, disabled.Fields)
	h.writeConfig(t, content)
	require.NoError(t, d.reloadConfig())
	require.Equal(t, updated, d.config().TicketFields)
}
