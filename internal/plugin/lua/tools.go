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
	var result pluginwire.ToolResult
	err := p.callIsolated(ctx, callbackKey{"tool", id}, toolTimeout, func(v *vm, handler callback) error {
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
