package configload

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestTicketFieldsResolvePerInstance(t *testing.T) {
	input := fmt.Sprintf(`agents: {agent: {binary: agent}}
plugins_dir: %q
plugins: {triage: {package: provider}, mirror: {package: provider}}
`, t.TempDir())
	cfg, err := LoadRemoteDraft(strings.NewReader(input))
	require.NoError(t, err)
	require.Nil(t, cfg.TicketFields)
	require.Nil(t, cfg.PluginCatalog().TicketFields())

	desc := pluginwire.Descriptor{
		APIVersion: 2, RequiredFeatures: []string{"ticket_fields"}, Name: "provider", Version: "1.0", PackageIdentity: "digest",
		TicketFields: []pluginwire.TicketField{{
			Name: "priority", Type: "string", Enum: []string{"low", "high"}, MaxLength: new(10),
			Label: "Priority", Filterable: true, Sortable: true,
		}},
	}
	loader := Loader{Describe: func(context.Context, string, string) (pluginwire.Descriptor, error) { return desc, nil }}
	require.NoError(t, loader.Validate(cfg))
	want := pluginwire.TicketFieldSchema{TicketField: desc.TicketFields[0].Clone(), Identity: "provider", Version: 1}
	require.Equal(t, pluginwire.TicketFieldCatalog{"triage/priority": want, "mirror/priority": want}, cfg.TicketFields)

	desc.TicketFields[0].Enum[0] = "changed"
	*desc.TicketFields[0].MaxLength = 12
	fields := cfg.PluginCatalog().TicketFields()
	fields["triage/priority"].Enum[0] = "mutated"
	*fields["triage/priority"].MaxLength = 11
	delete(fields, "mirror/priority")
	require.Equal(t, want, cfg.TicketFields["triage/priority"])
	require.Equal(t, cfg.TicketFields, cfg.PluginCatalog().TicketFields())

	longKey := strings.Repeat("a", pluginwire.MaxLocalIDLength+1)
	_, err = loader.LoadReader(strings.NewReader(strings.Replace(input, "triage:", longKey+":", 1)))
	require.ErrorContains(t, err, "instance key")
	desc.TicketFields = append(desc.TicketFields, desc.TicketFields[0])
	require.ErrorContains(t, loader.Validate(cfg), "duplicate ticket field")
	require.Equal(t, want, cfg.TicketFields["mirror/priority"])
	clear(cfg.Plugins)
	require.NoError(t, loader.Validate(cfg))
	require.Empty(t, cfg.TicketFields)
	require.Nil(t, cfg.PluginCatalog())
}
