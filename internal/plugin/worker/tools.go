package worker

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const toolBudget = 3 * time.Second

func (p *Plugin) invokeTool(ctx context.Context, id string, raw json.RawMessage) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, toolBudget)
	defer cancel()
	i := slices.IndexFunc(p.tools, func(t pluginwire.ToolDescriptor) bool { return t.ID == id })
	if i < 0 {
		return nil, errors.New("unknown plugin tool")
	}
	tool := p.tools[i]
	var input pluginwire.ToolInput
	if len(raw) > maxFrame || jsonv2.Unmarshal(raw, &input, jsonv2.RejectUnknownMembers(true)) != nil {
		return nil, errors.New("invalid plugin tool input")
	}
	var err error
	input.Snapshot, err = tool.Snapshot.ValidateData(input.Snapshot)
	if err != nil {
		return nil, err
	}
	input.Args, err = pluginwire.ValidateToolArgs(tool, input.Args)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	if err := p.call(ctx, toolBudget, request{Method: "invoke", Kind: "tool", ID: id, Input: data}, &out); err != nil {
		return nil, err
	}
	if err := p.life.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func checkToolResult(raw json.RawMessage) error {
	var result pluginwire.ToolResult
	if jsonv2.Unmarshal(raw, &result, jsonv2.RejectUnknownMembers(true)) != nil {
		return errors.New("invalid plugin tool result")
	}
	return result.Validate()
}
