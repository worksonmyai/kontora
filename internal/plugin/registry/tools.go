package registry

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func (r *Registry) tool(name, id string) (*entry, pluginwire.ToolDescriptor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.entries[name]
	if e != nil && e.Descriptor.APIVersion == 2 && e.life.Err() == nil {
		for _, tool := range e.Descriptor.Tools {
			if tool.ID == id {
				return e, tool
			}
		}
	}
	return nil, pluginwire.ToolDescriptor{}
}

// LookupTool returns an immutable declaration and the generation that owns it.
func (r *Registry) LookupTool(qualified string) (pluginwire.ToolDescriptor, string, bool) {
	e, tool := r.tool(splitPluginType(qualified))
	if e == nil {
		return pluginwire.ToolDescriptor{}, "", false
	}
	return tool, e.identity.InstallID, true
}

func (r *Registry) InvokeTool(ctx context.Context, qualified, generation string, input pluginwire.ToolInput) (pluginwire.ToolResult, error) {
	return r.InvokeToolIfCurrent(ctx, qualified, generation, input, nil)
}

// InvokeToolIfCurrent rechecks the caller's scope after acquiring the tool
// slot, without holding the registry lock. Offline fixtures have no live scope.
func (r *Registry) InvokeToolIfCurrent(ctx context.Context, qualified, generation string, input pluginwire.ToolInput, current func(context.Context) bool) (pluginwire.ToolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var empty pluginwire.ToolResult
	name, id := splitPluginType(qualified)
	expected, tool := r.tool(name, id)
	if expected == nil || expected.identity.InstallID != generation {
		return empty, ErrUnavailable
	}
	var err error
	input.Snapshot, err = tool.Snapshot.ValidateData(input.Snapshot)
	if err != nil {
		return empty, err
	}
	input.Args, err = pluginwire.ValidateToolArgs(tool, input.Args)
	if err != nil {
		return empty, err
	}
	data, err := json.Marshal(input)
	if err != nil {
		return empty, err
	}
	result, err := call(ctx, r, name, "tool", nil, expected, func(ctx context.Context, e *entry, _ pluginwire.PluginContext) (pluginwire.ToolResult, error) {
		if current != nil && !current(ctx) || e.life.Err() != nil {
			return empty, ErrUnavailable
		}
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		raw, err := e.Runtime.Invoke(ctx, "tool", id, data)
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		if err != nil {
			return empty, err
		}
		var out pluginwire.ToolResult
		if jsonv2.Unmarshal(raw, &out, jsonv2.RejectUnknownMembers(true)) != nil {
			return empty, errors.New("invalid plugin tool result")
		}
		if err := out.Validate(); err != nil {
			return empty, err
		}
		return out, nil
	})
	// A runtime can finish after cancellation, even when it returns a valid result.
	if expected.life.Err() != nil {
		return empty, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return result, err
}
