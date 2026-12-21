package pluginwire

import (
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/ticket"
)

// Iterate declarations rather than stored keys so disabled packages and unknown
// fields never appear in values or diagnostics.
func ProjectTicketFields(c TicketFieldCatalog, raw map[string]ticket.PluginFieldNamespace) (map[string]any, []string) {
	var values map[string]any
	var invalid []string
	for key, schema := range c {
		instance, name, _ := strings.Cut(key, "/")
		ns, ok := raw[instance]
		if !ok {
			continue
		}
		if ns.Identity != schema.Identity || ns.Version != schema.Version {
			invalid = append(invalid, key)
			continue
		}
		v, exists := ns.Values[name]
		if !exists {
			continue
		}
		value, err := ValidateTicketFieldValue(schema.Field, v)
		if err != nil {
			invalid = append(invalid, key)
			continue
		}
		if values == nil {
			values = make(map[string]any)
		}
		values[key] = value
	}
	slices.Sort(invalid)
	return values, invalid
}
