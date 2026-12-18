package catalog

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestCatalogNestedFieldMetadata(t *testing.T) {
	fields := []pluginwire.Field{
		{Name: "jobs", Type: "list", MinItems: new(1), Items: &pluginwire.Field{Type: "object", Fields: []pluginwire.Field{
			{Name: "token", Type: "string", Sensitive: true, Default: "private-token", Enum: []string{"private-token", "other"}},
			{Name: "key", Type: "credential", Default: "PRIVATE_KEY"},
			{Name: "enabled", Type: "bool", Default: false, Doc: "Enable checks"},
		}}, Default: []any{map[string]any{"token": "private-token"}}},
		{Name: "auth", Type: "object", Sensitive: true, Fields: []pluginwire.Field{{Name: "token", Type: "string", Default: "private-child"}}},
	}
	resolve := Resolver(t.Context(), func(context.Context, string, string) (pluginwire.Descriptor, error) {
		return pluginwire.Descriptor{APIVersion: 2, Settings: fields,
			ChannelTypes: []pluginwire.ChannelTypeDescriptor{{Type: "room", Fields: fields}},
			WaitModes:    []pluginwire.WaitModeDescriptor{{Mode: "checks", DefaultPoll: "1m", MinPoll: "1s", Fields: fields}},
			Actions:      []pluginwire.ActionDescriptor{{Name: "run", Fields: fields}},
		}, nil
	})
	c, err := resolve(&config.Config{Plugins: map[string]config.Plugin{"ci": {Package: "ci.lua"}}})
	require.NoError(t, err)
	settings, err := c.PluginSettings("ci")
	require.NoError(t, err)
	for _, got := range [][]config.PluginField{settings.Fields, c.ChannelTypes()[0].Fields, c.WaitModes()[0].Fields, c.ActionModes()[0].Fields} {
		require.True(t, got[0].Sensitive)
		require.Nil(t, got[0].Default)
		require.Equal(t, 1, *got[0].MinItems)
		require.Equal(t, "Enable checks", got[0].Items.Fields[2].Doc)
		require.Equal(t, false, got[0].Items.Fields[2].Default)
		raw, err := json.Marshal(got)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "private-")
		require.NotContains(t, string(raw), "PRIVATE_KEY")
	}
	require.NoError(t, settings.Validate(json.RawMessage(`{"jobs":[{"token":"other"}]}`)))
	err = settings.Validate(json.RawMessage(`{"jobs":[{"token":"invalid"}]}`))
	require.ErrorContains(t, err, "descriptor enum")
	require.NotContains(t, err.Error(), "private-token")
	require.Equal(t, "private-token", fields[0].Items.Fields[0].Default)
	require.NotNil(t, fields[0].Default)
}

func TestCatalogRejectsInvalidUnusedFieldSchemas(t *testing.T) {
	for _, d := range []pluginwire.Descriptor{
		{Settings: []pluginwire.Field{{Name: "key", Type: "credential"}}},
		{APIVersion: 1, Actions: []pluginwire.ActionDescriptor{{Name: "run", Fields: []pluginwire.Field{{Name: "count", Type: "int", Min: new(0)}}}}},
		{APIVersion: 2, ChannelTypes: []pluginwire.ChannelTypeDescriptor{{Type: "room", Fields: []pluginwire.Field{{Name: "names", Type: "list"}}}}},
		{APIVersion: 2, Commands: []pluginwire.CommandDescriptor{{ID: "check", Result: []pluginwire.Field{{Name: "flag", Type: "bool", Default: "true"}}}}},
	} {
		_, err := describeEntry(d)
		require.Error(t, err)
	}
}
