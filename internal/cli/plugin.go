package cli

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/bundled"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
)

func WritePluginList(ctx context.Context, w io.Writer, plugins []registry.Status) error {
	for _, name := range bundled.Names() {
		if slices.ContainsFunc(plugins, func(p registry.Status) bool { return p.Name == name }) {
			continue
		}
		plugin, err := configload.LoadScript(ctx, name, "", "")
		if err != nil {
			return err
		}
		_ = plugin.Runtime.Close(context.Background())
		status := registry.Status{Name: name, Bundled: true, State: "not_configured"}
		status.SetTypes(plugin.Descriptor)
		plugins = append(plugins, status)
	}
	if plugins == nil {
		plugins = []registry.Status{}
	}
	slices.SortFunc(plugins, func(a, b registry.Status) int { return strings.Compare(a.Name, b.Name) })
	return writePluginJSON(w, plugins)
}

func DescribePlugin(ctx context.Context, w io.Writer, configPath, target string) error {
	_, spec, err := loadPluginTarget(ctx, configPath, target, "")
	if err != nil {
		return err
	}
	defer func() { _ = spec.Runtime.Close(context.Background()) }()
	if spec.Descriptor.APIVersion == 2 {
		return writePluginJSON(w, publicPluginDescriptor(spec.Descriptor, nil))
	}
	return writePluginJSON(w, spec.Descriptor)
}

func localPluginPath(target string) (string, config.Plugin) {
	path, explicit := strings.CutPrefix(target, "package:")
	path = config.ExpandTilde(path)
	installed := filepath.Base(filepath.Dir(path)) == "packages" && len(filepath.Base(path)) == 64
	if info, err := os.Stat(path); explicit || installed || (err == nil && info.IsDir()) {
		return path, config.Plugin{Package: path}
	}
	return path, config.Plugin{Path: path}
}

func CheckPlugin(ctx context.Context, w io.Writer, path string) error {
	file, entry := localPluginPath(path)
	plugin, err := configload.LoadConfigured(ctx, "", file, entry, lua.Options{})
	if err != nil {
		return err
	}
	defer func() { _ = plugin.Runtime.Close(context.Background()) }()
	return writePluginCheck(w, path, plugin.Descriptor)
}

func writePluginCheck(w io.Writer, path string, d pluginwire.Descriptor) error {
	for _, mode := range d.WaitModes {
		if minPoll, _ := time.ParseDuration(mode.MinPoll); minPoll < 10*time.Second {
			if _, err := fmt.Fprintf(w, "Warning: wait mode %q has min_poll %s (below 10s)\n", mode.Mode, mode.MinPoll); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintf(w, "OK: %s\n", path)
	return err
}

func loadPluginTarget(ctx context.Context, configPath, target, stateDir string) (string, registry.Spec, error) {
	var name, path string
	var configured config.Plugin
	if filepath.IsAbs(target) || strings.ContainsAny(target, `/\`) || strings.HasPrefix(target, "package:") {
		path, configured = localPluginPath(target)
	} else {
		cfg, err := configload.LoadPluginConfig(configPath)
		if err != nil && !errors.Is(err, config.ErrNotFound) {
			return "", registry.Spec{}, err
		}
		if cfg != nil {
			if entry, ok := cfg.Plugins[target]; ok {
				name = target
				path, err = catalog.ConfiguredScriptPath(cfg, name)
				if err != nil {
					return "", registry.Spec{}, err
				}
				configured = entry
			}
		}
		if name == "" {
			if strings.HasSuffix(target, ".lua") {
				path = target
			} else {
				name = target
			}
		}
	}
	plugin, err := configload.LoadConfigured(ctx, name, path, configured, lua.Options{StateDir: stateDir})
	if err != nil {
		return "", registry.Spec{}, err
	}
	if name == "" {
		name = plugin.Descriptor.Name
	}
	return name, registry.Spec{
		Path: path, Descriptor: plugin.Descriptor, Runtime: plugin.Runtime,
		With: configured.With, Grants: plugin.Grants, Providers: plugin.Providers,
	}, nil
}

type PluginCallOptions struct {
	With, PluginWith, Fixture *string
	Input, StateDir, Version  string
}

func (opts PluginCallOptions) settings(method string) (settings, pluginSettings json.RawMessage, err error) {
	switch method {
	case "probe", "action", "deliver":
	case "doctor":
		if opts.Input != "" {
			return nil, nil, errors.New("doctor takes --plugin-with (or --with), not --input")
		}
		if opts.With != nil && opts.PluginWith != nil {
			return nil, nil, errors.New("doctor accepts either --plugin-with or --with, not both")
		}
	default:
		return nil, nil, fmt.Errorf("unknown plugin method %q; use probe, action, deliver, or doctor (event requires --fixture)", method)
	}
	if opts.With != nil && *opts.With != "" {
		settings, err = parsePluginSettings("--with", *opts.With)
		if err != nil {
			return nil, nil, err
		}
	}
	if opts.PluginWith != nil {
		pluginSettings, err = parsePluginSettings("--plugin-with", *opts.PluginWith)
	} else if method == "doctor" {
		pluginSettings = settings
	}
	return settings, pluginSettings, err
}

func CallPlugin(ctx context.Context, w, stderr io.Writer, configPath, target, method string, opts PluginCallOptions) (bool, error) {
	if opts.Fixture == nil {
		return callLivePlugin(ctx, w, stderr, configPath, target, method, opts)
	}
	if configPath != "" || opts.Input != "" || opts.StateDir != "" || opts.With != nil || opts.PluginWith != nil {
		return false, errors.New("--fixture cannot be combined with --config, --input, --state-dir, --with, or --plugin-with")
	}
	return callPluginFixture(ctx, w, stderr, target, method, *opts.Fixture, opts.Version)
}

func callLivePlugin(ctx context.Context, w, stderr io.Writer, configPath, target, method string, opts PluginCallOptions) (failed bool, err error) {
	settings, pluginSettings, err := opts.settings(method)
	if err != nil {
		return false, err
	}
	stateDir := config.ExpandTilde(opts.StateDir)
	if stateDir == "" {
		stateDir, err = os.MkdirTemp("", "kontora-plugin-")
		if err != nil {
			return false, err
		}
		defer func() { err = errors.Join(err, os.RemoveAll(stateDir)) }()
	}
	name, spec, err := loadPluginTarget(ctx, configPath, target, stateDir)
	if err != nil {
		return false, err
	}
	if pluginSettings != nil {
		spec.With = pluginSettings
	}
	descriptor := spec.Descriptor
	r := localPluginRegistry(ctx, stderr, name, opts.Version, spec)
	defer func() { _ = r.Close(context.Background()) }()

	var result any
	var callErr error
	switch method {
	case "probe":
		var input pluginwire.ProbeInput
		if err := decodePluginInput(opts.Input, &input); err != nil {
			return false, err
		}
		if len(descriptor.WaitModes) == 0 {
			return false, errors.New("this script defines no wait modes; cannot run probe")
		}
		if input.Mode == "" && len(descriptor.WaitModes) == 1 {
			input.Mode = descriptor.WaitModes[0].Mode
		}
		input.Mode, err = selectPluginType(name, input.Mode, "mode")
		if err != nil {
			return false, err
		}
		if settings != nil {
			input.Settings = settings
		}
		if len(input.Settings) != 0 && !isPluginSettingsObject(input.Settings) {
			return false, errors.New("--input settings must be a JSON object")
		}
		probe, err := r.Probe(ctx, input)
		callErr = err
		result = formatProbeResult(probe)
	case "action":
		input, err := pluginActionInput(name, opts.Input, settings, descriptor.Actions)
		if err != nil {
			return false, err
		}
		result, callErr = r.Action(ctx, input.Mode, input)
	case "deliver":
		var input struct {
			Channel pluginwire.Channel `json:"channel"`
			Event   pluginwire.Event   `json:"event"`
		}
		if err := decodePluginInput(opts.Input, &input); err != nil {
			return false, err
		}
		if len(descriptor.ChannelTypes) == 0 {
			return false, errors.New("this script defines no channel types; cannot run deliver")
		}
		if input.Channel.Type == "" && len(descriptor.ChannelTypes) == 1 {
			input.Channel.Type = descriptor.ChannelTypes[0].Type
		}
		input.Channel.Type, err = selectPluginType(name, input.Channel.Type, "channel.type")
		if err != nil {
			return false, err
		}
		if settings != nil {
			input.Channel.Settings = settings
		}
		if len(input.Channel.Settings) != 0 && !isPluginSettingsObject(input.Channel.Settings) {
			return false, errors.New("--input channel.settings must be a JSON object")
		}
		callErr = r.Deliver(ctx, input.Channel, input.Event)
		result = struct{}{}
	case "doctor":
		if !slices.Contains(descriptor.Capabilities, "doctor") {
			return false, fmt.Errorf("plugin %q does not define doctor", name)
		}
		result, callErr = r.Doctor(ctx, name)
	}
	return writePluginCallResult(w, result, callErr)
}

func localPluginRegistry(ctx context.Context, stderr io.Writer, name, version string, spec registry.Spec) *registry.Registry {
	r := registry.New(ctx, "", version, "", nil, nil)
	r.Replace(map[string]registry.Spec{name: spec})
	// The registry installs its own logger on Replace; local calls use stderr.
	spec.Runtime.Attach(slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelDebug})), nil)
	return r
}

func formatProbeResult(probe pluginwire.ProbeResult) any {
	return struct {
		Port       string             `json:"port,omitempty"`
		Summary    string             `json:"summary,omitempty"`
		Output     string             `json:"output,omitempty"`
		Outputs    *runoutput.Outputs `json:"outputs,omitempty"`
		Data       json.RawMessage    `json:"data,omitempty"`
		RetryAfter string             `json:"retry_after,omitempty"`
	}{probe.Port, probe.Summary, probe.Output, probe.Outputs, probe.Data, durationString(probe.RetryAfter)}
}

func writePluginCallResult(w io.Writer, result any, callErr error) (bool, error) {
	if callErr != nil {
		output := struct {
			Error      string `json:"error"`
			Permanent  bool   `json:"permanent,omitempty"`
			RetryAfter string `json:"retry_after,omitempty"`
		}{Error: callErr.Error()}
		if detail, ok := errors.AsType[*pluginwire.CallError](callErr); ok {
			output.Permanent = detail.Permanent
			output.RetryAfter = durationString(detail.RetryAfter)
		}
		return true, writePluginJSON(w, output)
	}
	return false, writePluginJSON(w, result)
}

func pluginActionInput(name, raw string, settings json.RawMessage, actions []pluginwire.ActionDescriptor) (pluginwire.ActionInput, error) {
	var input pluginwire.ActionInput
	if err := decodePluginInput(raw, &input); err != nil {
		return input, err
	}
	if len(actions) == 0 {
		return input, errors.New("this script defines no actions; cannot run action")
	}
	if input.Mode == "" && len(actions) == 1 {
		input.Mode = actions[0].Name
	}
	if settings != nil {
		input.Settings = settings
	}
	mode, err := selectPluginType(name, input.Mode, "mode")
	input.Mode = mode
	return input, err
}

func selectPluginType(name, kind, field string) (string, error) {
	if kind == "" {
		return "", fmt.Errorf("this script defines multiple types for this method; set %s in --input", field)
	}
	if prefix, suffix, qualified := strings.CutLast(kind, "/"); qualified {
		if prefix != name || suffix == "" {
			return "", fmt.Errorf("%s %q must select a type of plugin %q", field, kind, name)
		}
		return kind, nil
	}
	return name + "/" + kind, nil
}

func parsePluginSettings(flag, raw string) (json.RawMessage, error) {
	settings := json.RawMessage(raw)
	if !isPluginSettingsObject(settings) {
		return nil, fmt.Errorf("%s must be a JSON object", flag)
	}
	return settings, nil
}

func isPluginSettingsObject(raw json.RawMessage) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}

func decodePluginInput(input string, dest any) error {
	if input == "" {
		return nil
	}
	if input = strings.TrimSpace(input); !strings.HasPrefix(input, "{") || !json.Valid([]byte(input)) {
		return errors.New("--input must be a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dest); err != nil {
		return fmt.Errorf("--input: %w", err)
	}
	return nil
}

func durationString(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return d.String()
}

func writePluginJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

//go:embed plugin_template/wait.lua
var waitPluginTemplate []byte

//go:embed plugin_template/channel.lua
var channelPluginTemplate []byte

//go:embed plugin_template/action.lua
var actionPluginTemplate []byte

func NewPlugin(path, kind string) error {
	path = config.ExpandTilde(path)
	if filepath.Ext(path) != ".lua" {
		return errors.New("plugin path must end in .lua")
	}
	var data []byte
	switch kind {
	case "wait":
		data = waitPluginTemplate
	case "channel":
		data = channelPluginTemplate
	case "action":
		data = actionPluginTemplate
	default:
		return fmt.Errorf("unknown plugin template %q", kind)
	}
	parent, _ := filepath.Split(path)
	if parent == "" {
		parent = "."
	}
	dir, err := os.MkdirTemp(parent, ".kontora-plugin-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	// Keep the staging path under the same directory without cleaning symlink/...
	staged := dir + string(filepath.Separator) + "plugin.lua"
	if err := os.WriteFile(staged, data, 0o644); err != nil {
		return err
	}
	// A link publishes the complete file without replacing an existing entry.
	return os.Link(staged, path)
}
