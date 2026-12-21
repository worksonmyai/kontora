package lua

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

const toolTimeout = 3 * time.Second

func (d *declaration) describeTool(id string) (pluginwire.ToolDescriptor, error) {
	d.checkKeys("id", "label", "description", "fields", "snapshot", "run")
	tool := pluginwire.ToolDescriptor{ID: id, Label: d.text("label"), Description: d.text("description")}
	snapshot := field[*glua.LTable](d, "snapshot")
	if d.err != nil {
		return tool, d.err
	}
	if snapshot == nil {
		return tool, errors.New("snapshot is required")
	}
	var err error
	tool.Snapshot, err = d.contract(snapshot)
	if err != nil {
		return tool, fmt.Errorf("snapshot: %w", err)
	}
	tool.Fields, err = d.fields("fields", 1)
	if err != nil {
		return tool, fmt.Errorf("fields: %w", err)
	}
	return tool, nil
}

func (p *Plugin) invokeTool(ctx context.Context, id string, raw json.RawMessage) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	if err := p.acquire(ctx); err != nil {
		return nil, err
	}
	defer func() { <-p.lock }()
	if p.opts.PackageFiles == nil {
		return nil, errors.New("tools require API 2")
	}
	// A previous callback can leave settings or credentials in a Lua closure.
	// Share only compiled code and the descriptor, never the running VM or host.
	isolated := &Plugin{
		path: p.path, chunk: p.chunk, modules: p.modules, descriptor: p.descriptor,
		toolOnly: true, lock: make(chan struct{}, 1),
		opts: Options{
			Name: p.opts.Name, PackageFiles: p.opts.PackageFiles,
			CallStackSize: p.opts.CallStackSize, RegistryMaxSize: p.opts.RegistryMaxSize,
		},
	}
	defer isolated.discard()
	var result pluginwire.ToolResult
	err := isolated.call(ctx, "tool "+id, toolTimeout, func(v *vm) error {
		handler, ok := v.callbacks[callbackKey{"tool", id}]
		if !ok {
			return fmt.Errorf("unknown tool callback %q", id)
		}
		var input pluginwire.ToolInput
		if err := jsonv2.Unmarshal(raw, &input, jsonv2.RejectUnknownMembers(true)); err != nil {
			return fmt.Errorf("invalid tool input: %w", err)
		}
		var err error
		input.Snapshot, err = handler.tool.Snapshot.ValidateData(input.Snapshot)
		if err != nil {
			return fmt.Errorf("snapshot: %w", err)
		}
		input.Args, err = pluginwire.ValidateToolArgs(*handler.tool, input.Args)
		if err != nil {
			return err
		}
		return v.invoke(handler.fn, []any{input}, glua.MultRet, func(value glua.LValue) error {
			text, ok := value.(glua.LString)
			if !ok {
				return errors.New("tool must return a string")
			}
			result.Text = string(text)
			return result.Validate()
		})
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}
