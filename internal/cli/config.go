package cli

import (
	"encoding/json"
	"io"
	"maps"
	"net/url"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// RedactedToken is what ShowConfig prints in place of a credential.
const RedactedToken = "<redacted>"

// ShowConfig writes the effective configuration as YAML, redacting credentials,
// executable arguments, environment values and sensitive plugin settings. Without a
// descriptor, ShowConfig masks every with value at that scope.
// `kontora config edit` shows the original file.
func ShowConfig(cfg *config.Config, w io.Writer) error {
	redacted := *cfg
	if redacted.Web.Token.Literal != "" {
		redacted.Web.Token.Literal = RedactedToken
	}
	redacted.Notifications.Channels = redactNotifyChannels(cfg.Notifications.Channels, cfg.PluginCatalog())
	redacted.Plugins = redactPlugins(cfg.Plugins, cfg.PluginCatalog())
	redacted.Pipelines = redactPluginNodes(cfg.Pipelines, cfg.PluginCatalog())
	cfg = &redacted

	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(cfg); err != nil {
		return err
	}
	return enc.Close()
}

// A webhook credential can be part of the URL.
func redactNotifyChannels(channels map[string]config.NotifyChannel, catalog config.Catalog) map[string]config.NotifyChannel {
	if len(channels) == 0 {
		return channels
	}
	out := make(map[string]config.NotifyChannel, len(channels))
	for name, ch := range channels {
		if len(ch.Headers) > 0 {
			hdr := make(map[string]string, len(ch.Headers))
			for k := range ch.Headers {
				hdr[k] = RedactedToken
			}
			ch.Headers = hdr
		}
		ch.URL = redactURLPath(ch.URL)
		if config.IsPluginType(ch.Type) && len(ch.With) > 0 {
			var typ *config.PluginChannelType
			if catalog != nil {
				typ, _ = catalog.ChannelType(ch.Type)
			}
			if typ == nil {
				ch.With = redactSettings(ch.With, nil, true)
			} else {
				ch.With = redactSettings(ch.With, typ.Fields, false)
			}
		}
		out[name] = ch
	}
	return out
}

func redactPlugins(plugins map[string]config.Plugin, catalog config.Catalog) map[string]config.Plugin {
	out := maps.Clone(plugins)
	for name, plugin := range out {
		plugin.Providers = redactProviders(plugin.Providers)
		if len(plugin.With) == 0 {
			out[name] = plugin
			continue
		}
		var settings *config.PluginSettings
		if catalog != nil {
			settings, _ = catalog.PluginSettings(name)
		}
		if settings == nil {
			plugin.With = redactSettings(plugin.With, nil, true)
		} else {
			plugin.With = redactSettings(plugin.With, settings.Fields, false)
		}
		out[name] = plugin
	}
	return out
}

func redactProviders(p pluginwire.ProviderPolicy) pluginwire.ProviderPolicy {
	p.HTTP = maps.Clone(p.HTTP)
	for name, h := range p.HTTP {
		if h.Credential != "" {
			h.Credential = RedactedToken
			p.HTTP[name] = h
		}
	}
	p.Exec = maps.Clone(p.Exec)
	for name, profile := range p.Exec {
		profile.Args = [][]string{{RedactedToken}}
		profile.Env = maps.Clone(profile.Env)
		for key := range profile.Env {
			profile.Env[key] = RedactedToken
		}
		p.Exec[name] = profile
	}
	return p
}

func redactPluginNodes(pipelines map[string]config.PipelineDefinition, catalog config.Catalog) map[string]config.PipelineDefinition {
	out := maps.Clone(pipelines)
	for name, pipeline := range out {
		if !pipeline.IsGraph() {
			continue
		}
		var nodes []config.WorkflowNode
		for i, node := range pipeline.Graph.Nodes {
			if len(node.With) == 0 {
				continue
			}
			if nodes == nil {
				nodes = slices.Clone(pipeline.Graph.Nodes)
			}
			fields, known := node.PluginFields(catalog)
			node.With = redactSettings(node.With, fields, !known)
			nodes[i] = node
		}
		if nodes != nil {
			graph := *pipeline.Graph
			graph.Nodes = nodes
			pipeline.Graph = &graph
			out[name] = pipeline
		}
	}
	return out
}

func redactSettings(raw json.RawMessage, fields []config.PluginField, all bool) json.RawMessage {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil
	}
	marker, _ := json.Marshal(RedactedToken)
	if all {
		for name := range values {
			values[name] = marker
		}
	} else {
		for _, field := range fields {
			if _, ok := values[field.Name]; ok && field.Sensitive {
				values[field.Name] = marker
			}
		}
	}
	redacted, _ := json.Marshal(values)
	return redacted
}

// redactURLPath keeps the scheme and the host of raw and replaces the rest.
func redactURLPath(raw string) string {
	if raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return RedactedToken
	}
	return u.Scheme + "://" + u.Host + "/" + RedactedToken
}
