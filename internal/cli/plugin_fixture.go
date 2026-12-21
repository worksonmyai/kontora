package cli

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/fixture"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func callPluginFixture(ctx context.Context, w, stderr io.Writer, target, method, file, version string) (bool, error) {
	if file == "" {
		return false, errors.New("--fixture requires a file path")
	}
	switch method {
	case "probe", "action", "deliver", "doctor", "event":
	default:
		return false, fmt.Errorf("unknown plugin method %q; use probe, action, deliver, doctor, or event", method)
	}
	f, err := fixture.Load(config.ExpandTilde(file))
	if err != nil {
		return false, err
	}
	name, path := target, ""
	var entry config.Plugin
	if filepath.Ext(target) == ".lua" || strings.HasPrefix(target, "package:") || strings.ContainsAny(target, `/\`) {
		name = ""
		path, entry = localPluginPath(target)
	}
	plugin, err := configload.LoadConfigured(ctx, name, path, entry, f.Options())
	if err != nil {
		return false, err
	}
	if name == "" {
		name = plugin.Descriptor.Name
	}
	dispatch, err := prepareFixtureCall(f, name, method, plugin.Descriptor)
	if err != nil {
		_ = plugin.Runtime.Close(context.Background())
		return false, err
	}
	r := localPluginRegistry(ctx, stderr, name, version, registry.Spec{
		Path: path, Descriptor: plugin.Descriptor, Runtime: plugin.Runtime, With: f.PluginWith,
	})
	defer func() { _ = r.Close(context.Background()) }()
	result, callErr := dispatch(ctx, r)
	if err := f.Check(); err != nil {
		return false, err
	}
	return writePluginCallResult(w, result, callErr)
}

type fixtureDispatch func(context.Context, *registry.Registry) (any, error)

func prepareFixtureCall(f *fixture.Fixture, name, method string, desc pluginwire.Descriptor) (fixtureDispatch, error) {
	if err := validateFixtureWith("plugin_with", f.PluginWith, desc.Settings); err != nil {
		return nil, err
	}
	if len(f.With) != 0 && (method == "doctor" || method == "event") {
		return nil, fmt.Errorf("fixture with is not allowed for %s", method)
	}
	switch method {
	case "probe":
		var input pluginwire.ProbeInput
		if err := decodeFixtureInput(f.Input, method, &input); err != nil {
			return nil, err
		}
		const maxLuaInteger int64 = 1<<53 - 1
		if n := int64(input.PollCount); n < -maxLuaInteger || n > maxLuaInteger {
			return nil, fmt.Errorf("fixture input.poll_count must be an integer in [%d, %d]", -maxLuaInteger, maxLuaInteger)
		}
		mode, wait, err := selectFixtureType(name, input.Mode, "mode", desc.WaitModes, func(w pluginwire.WaitModeDescriptor) string { return w.Mode })
		if err != nil {
			return nil, err
		}
		if err := validateFixtureWith("with", f.With, wait.Fields); err != nil {
			return nil, err
		}
		input.Bindings, err = pluginwire.ValidateBindings(wait.Accepts, input.Bindings)
		if err != nil {
			return nil, fmt.Errorf("fixture input.bindings: %w", err)
		}
		input.Mode, input.Settings = mode, f.With
		return func(ctx context.Context, r *registry.Registry) (any, error) {
			result, err := r.Probe(ctx, input)
			return formatProbeResult(result), err
		}, nil
	case "action":
		var input pluginwire.ActionInput
		if err := decodeFixtureInput(f.Input, method, &input); err != nil {
			return nil, err
		}
		mode, action, err := selectFixtureType(name, input.Mode, "mode", desc.Actions, func(a pluginwire.ActionDescriptor) string { return a.Name })
		if err != nil {
			return nil, err
		}
		if err := validateFixtureWith("with", f.With, action.Fields); err != nil {
			return nil, err
		}
		input.Bindings, err = pluginwire.ValidateBindings(action.Accepts, input.Bindings)
		if err != nil {
			return nil, fmt.Errorf("fixture input.bindings: %w", err)
		}
		input.Settings = f.With
		return func(ctx context.Context, r *registry.Registry) (any, error) { return r.Action(ctx, mode, input) }, nil
	case "deliver":
		return prepareFixtureDelivery(f, name, desc.ChannelTypes)
	case "event":
		var input struct {
			event.Event
			At        *time.Time      `json:"at"`
			ViaPlugin json.RawMessage `json:"via_plugin"`
		}
		if err := decodeFixtureInput(f.Input, method, &input); err != nil {
			return nil, err
		}
		if strings.TrimSpace(input.ID) == "" || strings.TrimSpace(input.TicketID) == "" || input.At == nil {
			return nil, errors.New("fixture event requires id, ticket_id, and at")
		}
		if _, offset := input.At.Zone(); offset != 0 {
			return nil, errors.New("fixture event at must be a UTC timestamp")
		}
		if input.ViaPlugin != nil && !bytes.Equal(bytes.TrimSpace(input.ViaPlugin), []byte("false")) {
			return nil, errors.New("fixture input.via_plugin must be false if set")
		}
		if !slices.Contains(desc.Events, string(input.Kind)) {
			return nil, fmt.Errorf("plugin %q does not subscribe to event %q", name, input.Kind)
		}
		input.Event.At = input.At.UTC()
		return func(ctx context.Context, r *registry.Registry) (any, error) {
			return struct{}{}, r.HandleEvent(ctx, name, input.Event)
		}, nil
	case "doctor":
		if err := decodeFixtureObject(f.Input, "input", &struct{}{}); err != nil {
			return nil, err
		}
		if !slices.Contains(desc.Capabilities, "doctor") {
			return nil, fmt.Errorf("plugin %q does not define doctor", name)
		}
		return func(ctx context.Context, r *registry.Registry) (any, error) { return r.Doctor(ctx, name) }, nil
	default:
		return nil, fmt.Errorf("unknown fixture method %q", method)
	}
}

func prepareFixtureDelivery(f *fixture.Fixture, name string, channels []pluginwire.ChannelTypeDescriptor) (fixtureDispatch, error) {
	var input struct {
		Channel json.RawMessage `json:"channel"`
		Event   json.RawMessage `json:"event"`
	}
	if err := decodeFixtureObject(f.Input, "input", &input); err != nil {
		return nil, err
	}
	var channel struct {
		Name   string          `json:"name"`
		Type   string          `json:"type"`
		Secret json.RawMessage `json:"secret"`
	}
	if err := decodeFixtureObject(input.Channel, "input.channel", &channel); err != nil {
		return nil, err
	}
	var notification pluginwire.Event
	if err := decodeFixtureObject(input.Event, "input.event", &notification); err != nil {
		return nil, err
	}
	kind, desc, err := selectFixtureType(name, channel.Type, "channel.type", channels, func(c pluginwire.ChannelTypeDescriptor) string { return c.Type })
	if err != nil {
		return nil, err
	}
	var secret string
	if channel.Secret != nil {
		if !bytes.HasPrefix(bytes.TrimSpace(channel.Secret), []byte(`"`)) || jsonv2.Unmarshal(channel.Secret, &secret) != nil {
			return nil, errors.New("fixture input.channel.secret must be a string")
		}
	}
	if desc.Secret && secret == "" {
		return nil, errors.New("fixture input.channel.secret must be nonempty for this channel type")
	}
	if err := validateFixtureWith("with", f.With, desc.Fields); err != nil {
		return nil, err
	}
	return func(ctx context.Context, r *registry.Registry) (any, error) {
		ch := pluginwire.Channel{Name: channel.Name, Type: kind, Secret: secret, Settings: f.With}
		return struct{}{}, r.Deliver(ctx, ch, notification)
	}, nil
}

func decodeFixtureInput(raw json.RawMessage, method string, dst any) error {
	var fields map[string]json.RawMessage
	if err := decodeFixtureObject(raw, "input", &fields); err != nil {
		return err
	}
	if method == "event" && (fields["version"] != nil || fields["data"] != nil) {
		return errors.New("fixture input.version and input.data require a topic subscription")
	}
	if bindings, ok := fields["bindings"]; ok && !bytes.HasPrefix(bytes.TrimSpace(bindings), []byte("{")) {
		return errors.New("fixture input.bindings must be a JSON object")
	}
	for _, key := range []string{"plugin", "settings"} {
		if _, ok := fields[key]; ok {
			setting := "plugin_with or with"
			if method == "event" || method == "subscription" {
				setting = "plugin_with"
			}
			return fmt.Errorf("fixture input.%s is not allowed; set %s at the fixture root", key, setting)
		}
	}
	return decodeFixtureObject(raw, "input", dst)
}

func decodeFixtureObject(raw json.RawMessage, field string, dst any) error {
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return fmt.Errorf("fixture %s must be a JSON object", field)
	}
	if err := jsonv2.Unmarshal(raw, dst, jsonv2.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("fixture %s: %w", field, err)
	}
	return nil
}

func selectFixtureType[T any](name, kind, field string, types []T, localName func(T) string) (string, T, error) {
	var zero T
	if kind == "" {
		switch len(types) {
		case 0:
			return "", zero, fmt.Errorf("plugin %q declares no types for fixture %s", name, field)
		case 1:
			kind = localName(types[0])
		default:
			return "", zero, fmt.Errorf("plugin %q declares multiple types; set %s in fixture input", name, field)
		}
	}
	qualified, err := selectPluginType(name, kind, field)
	if err != nil {
		return "", zero, err
	}
	local := strings.TrimPrefix(qualified, name+"/")
	for _, typ := range types {
		if localName(typ) == local {
			return qualified, typ, nil
		}
	}
	return "", zero, fmt.Errorf("fixture %s %q is not declared by plugin %q", field, kind, name)
}

func validateFixtureWith(label string, raw json.RawMessage, fields []pluginwire.Field) error {
	if err := (config.PluginSettings{Fields: catalog.Fields(fields)}).Validate(raw); err != nil {
		return fmt.Errorf("fixture %s: %w", label, err)
	}
	return nil
}
