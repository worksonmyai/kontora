package pluginsdk

import (
	"errors"
	"fmt"
	"runtime/debug"
	"strings"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func descriptor(p Plugin) (pluginwire.Descriptor, error) {
	if p.Name == "" {
		return pluginwire.Descriptor{}, errors.New("plugin name is required")
	}
	settings, err := describeSettings(p.Settings)
	if err != nil {
		return pluginwire.Descriptor{}, fmt.Errorf("plugin %q: %w", p.Name, err)
	}
	d := pluginwire.Descriptor{
		Protocol:     pluginwire.Version,
		SDK:          sdkVersion(),
		Name:         p.Name,
		Version:      p.Version,
		Settings:     settings,
		ChannelTypes: make([]pluginwire.ChannelTypeDescriptor, 0, len(p.Channels)),
		WaitModes:    make([]pluginwire.WaitModeDescriptor, 0, len(p.Waits)),
		Capabilities: []string{},
	}
	if p.Doctor != nil {
		d.Capabilities = append(d.Capabilities, pluginwire.Doctor)
	}
	names := make(map[string]bool)
	for _, w := range p.Waits {
		if err := addTypeName(names, w.Mode); err != nil {
			return d, err
		}
		mode, err := describeWait(w)
		if err != nil {
			return d, fmt.Errorf("wait mode %q: %w", w.Mode, err)
		}
		if w.Probe == nil {
			return d, fmt.Errorf("wait mode %q requires a Probe handler", w.Mode)
		}
		d.WaitModes = append(d.WaitModes, mode)
	}
	for _, c := range p.Channels {
		if err := addTypeName(names, c.Type); err != nil {
			return d, err
		}
		if c.Deliver == nil {
			return d, fmt.Errorf("channel type %q requires a Deliver handler", c.Type)
		}
		fields, err := describeSettings(c.Settings)
		if err != nil {
			return d, fmt.Errorf("channel type %q: %w", c.Type, err)
		}
		d.ChannelTypes = append(d.ChannelTypes, pluginwire.ChannelTypeDescriptor{
			Type: c.Type, Doc: c.Doc, Secret: c.Secret, Fields: fields,
		})
	}
	return d, nil
}

func describeWait(w WaitMode) (pluginwire.WaitModeDescriptor, error) {
	ports := make(map[string]bool)
	for _, port := range w.Ports {
		switch {
		case port == "":
			return pluginwire.WaitModeDescriptor{}, errors.New("port name is empty")
		case port == "timeout" || port == "released":
			return pluginwire.WaitModeDescriptor{}, fmt.Errorf("port %q is reserved", port)
		case ports[port]:
			return pluginwire.WaitModeDescriptor{}, fmt.Errorf("duplicate port %q", port)
		}
		ports[port] = true
	}
	if w.Needs & ^(NeedWorktree|NeedCommit) != 0 {
		return pluginwire.WaitModeDescriptor{}, errors.New("WaitMode.Needs accepts only NeedWorktree and NeedCommit (or zero)")
	}
	needs := make([]string, 0, 2)
	if w.Needs&NeedWorktree != 0 {
		needs = append(needs, "worktree")
	}
	if w.Needs&NeedCommit != 0 {
		needs = append(needs, "commit")
	}
	fields, err := describeSettings(w.Settings)
	if err != nil {
		return pluginwire.WaitModeDescriptor{}, err
	}
	return pluginwire.WaitModeDescriptor{
		Mode: w.Mode, Doc: w.Doc, Ports: append([]string{}, w.Ports...), Needs: needs,
		DefaultPoll: w.DefaultPoll.String(), MinPoll: w.MinPoll.String(), Fields: fields,
	}, nil
}

func addTypeName(names map[string]bool, name string) error {
	if name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("invalid plugin type %q: declare a non-empty name without a slash", name)
	}
	if names[name] {
		return fmt.Errorf("duplicate plugin type %q", name)
	}
	names[name] = true
	return nil
}

func sdkVersion() string {
	const module = "github.com/worksonmyai/kontora"
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Path == module && info.Main.Version != "" {
			return info.Main.Version
		}
		for _, dep := range info.Deps {
			if dep.Path != module {
				continue
			}
			if dep.Replace != nil {
				dep = dep.Replace
			}
			if dep.Version != "" {
				return dep.Version
			}
			break
		}
	}
	return "(devel)"
}
