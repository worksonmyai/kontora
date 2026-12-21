package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"slices"
	"sync/atomic"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

const (
	pluginToolsEnv     = "KONTORA_PLUGIN_TOOLS"
	pluginToolURLEnv   = "KONTORA_PLUGIN_TOOL_URL"
	pluginToolTokenEnv = "KONTORA_PLUGIN_TOOL_TOKEN"
	maxPluginToolCalls = 32
)

type boundPluginTool struct {
	qualified, generation string
	descriptor            pluginwire.ToolDescriptor
	snapshot              json.RawMessage
}

type pluginToolCapability struct {
	ctx      context.Context
	cancel   context.CancelFunc
	expected executionIdentity
	file     string
	reported func() bool
	tools    map[string]boundPluginTool
	bindings map[string]config.WorkflowBinding
	calls    atomic.Int32
}

type piPluginTool struct {
	Name        string         `json:"name"`
	Label       string         `json:"label"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

func piToolParameters(fields []pluginwire.Field) map[string]any {
	properties := make(map[string]any, len(fields))
	required := []string{}
	for _, f := range fields {
		kind := f.Type
		switch kind {
		case "bool":
			kind = "boolean"
		case "int":
			kind = "integer"
		}
		p := map[string]any{"type": kind}
		if f.Doc != "" {
			p["description"] = f.Doc
		}
		if len(f.Enum) != 0 {
			p["enum"] = f.Enum
		}
		for k, n := range map[string]*int{"minimum": f.Min, "maximum": f.Max, "minLength": f.MinLength, "maxLength": f.MaxLength} {
			if n != nil {
				p[k] = *n
			}
		}
		properties[f.Name] = p
		if f.Required {
			required = append(required, f.Name)
		}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

func (d *Daemon) bindPluginTools(ctx context.Context, t *ticket.Ticket, p spawnAgentParams, params *RunnerParams, rec *executionRecord) (func(), error) {
	node, graph, err := executionGraphNode(t, p)
	if err != nil || !graph || node.Type != "agent" || rec == nil || !executionMatches(t, rec) || !p.agentCfg.IsPi() {
		return nil, web.ErrPluginToolDenied
	}
	addr := d.webAddr.Load()
	if addr == nil {
		return nil, errors.New("plugin tools require a running web listener")
	}
	local := assistantLoopbackAddr(*addr)
	host, _, err := net.SplitHostPort(local)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("plugin tools require a loopback connection")
	}
	values, err := app.ValidateWorkflowBindings(p.cfg.Pipelines[t.Pipeline].Graph, t, t.GraphState, node)
	if err != nil {
		return nil, err
	}
	// Reload publishes the config and runtime generations together under d.mu.
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.pluginRuntime.Load()
	if r == nil || ctx.Err() != nil || params.TerminalReported == nil || params.TerminalReported() {
		return nil, web.ErrPluginToolDenied
	}
	if cfg := d.config(); cfg != p.cfg {
		current := cfg.Pipelines[t.Pipeline].Graph
		if current == nil {
			return nil, web.ErrPluginToolDenied
		}
		if fingerprint, err := workflowFingerprint(cfg, t, current); err != nil || fingerprint != rec.Invocation.DefinitionFingerprint {
			return nil, web.ErrPluginToolDenied
		}
	}
	tools := make(map[string]boundPluginTool)
	var descriptions []piPluginTool
	for _, alias := range slices.Sorted(maps.Keys(p.stageCfg.PluginTools)) {
		qualified := p.stageCfg.PluginTools[alias]
		tool, generation, ok := r.LookupTool(qualified)
		if !ok || generation == "" || !tool.Snapshot.Equal(node.Accepts[alias]) || len(values[alias]) == 0 {
			return nil, web.ErrPluginToolDenied
		}
		tools[alias] = boundPluginTool{qualified, generation, tool, values[alias]}
		descriptions = append(descriptions, piPluginTool{alias, tool.Label, tool.Description, piToolParameters(tool.Fields)})
	}
	data, err := json.Marshal(descriptions)
	if err != nil || len(data) > 32<<10 {
		return nil, errors.New("plugin tool descriptions exceed 32 KiB")
	}
	token := web.PluginToolTokenPrefix + rand.Text()
	key := sha256.Sum256([]byte(token))
	active, cancel := context.WithCancel(ctx)
	revoke := func() {
		cancel()
		d.pluginToolCapabilities.Delete(key)
	}
	// Share the runner's latched observation: even a report removed before
	// the next check ends tool access and prevents exit-code fallback.
	reported := params.TerminalReported
	params.TerminalReported = func() bool {
		if !reported() {
			return false
		}
		revoke()
		return true
	}
	d.pluginToolCapabilities.Store(key, &pluginToolCapability{
		ctx: active, cancel: cancel, expected: executionOf(t), file: p.filePath,
		reported: params.TerminalReported, tools: tools, bindings: node.Bindings,
	})
	// Keep the credential out of the live-run snapshot and session metadata.
	params.Env = maps.Clone(params.Env)
	for _, key := range []string{"KONTORA_TOKEN", "KONTORA_OPERATOR_TOKEN", config.ServerTokenEnvVar, supervisorTokenEnv, supervisorURLEnv} {
		params.Env[key] = ""
	}
	params.Env[pluginToolsEnv] = string(data)
	params.Env[pluginToolURLEnv] = "http://" + local + "/api/plugin-tools"
	params.Env[pluginToolTokenEnv] = token
	return revoke, nil
}

func (d *Daemon) pluginToolsInstalled(c *pluginToolCapability) bool {
	r := d.pluginRuntime.Load()
	graph := d.config().Pipelines[c.expected.pipeline].Graph
	if r == nil || graph == nil {
		return false
	}
	node, ok := graph.Node(c.expected.stage)
	selected := d.config().Stages[node.Stage].PluginTools
	if !ok || len(selected) != len(c.tools) || !maps.Equal(c.bindings, node.Bindings) {
		return false
	}
	for alias, tool := range c.tools {
		_, gen, ok := r.LookupTool(tool.qualified)
		if !ok || gen != tool.generation || selected[alias] != tool.qualified {
			return false
		}
	}
	return true
}

func (d *Daemon) retirePluginTools() {
	d.pluginToolCapabilities.Range(func(key, value any) bool {
		c := value.(*pluginToolCapability)
		if !d.pluginToolsInstalled(c) {
			c.cancel()
			d.pluginToolCapabilities.Delete(key)
		}
		return true
	})
}

func (d *Daemon) pluginToolCurrent(ctx context.Context, c *pluginToolCapability) bool {
	err := d.withTicketMutationScope(ctx, notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(c.expected.id)
		if err != nil || st.FilePath != c.file || executionOf(st.Ticket) != c.expected || !st.Ticket.IsRunning() || st.Ticket.HasOwnershipMetadata() ||
			d.executions[c.expected.id] != executionFrom(c.ctx) || !d.pluginToolsInstalled(c) {
			return web.ErrPluginToolDenied
		}
		graph := d.config().Pipelines[c.expected.pipeline].Graph
		node, _ := graph.Node(c.expected.stage)
		values, err := app.ValidateWorkflowBindings(graph, st.Ticket, st.Ticket.GraphState, node)
		if err != nil {
			return err
		}
		for alias, tool := range c.tools {
			if !slices.Equal(tool.snapshot, values[alias]) {
				return web.ErrPluginToolDenied
			}
		}
		return nil
	})
	return !c.reported() && err == nil && ctx.Err() == nil && c.ctx.Err() == nil
}

func (d *Daemon) UsePluginTool(ctx context.Context, token string, req web.PluginToolRequest) (pluginwire.ToolResult, error) {
	var empty pluginwire.ToolResult
	value, ok := d.pluginToolCapabilities.Load(sha256.Sum256([]byte(token)))
	if !ok {
		return empty, web.ErrPluginToolDenied
	}
	c := value.(*pluginToolCapability)
	tool, selected := c.tools[req.Tool]
	if c.reported() || !selected || req.TicketID != c.expected.id || req.InvocationID != c.expected.invocation || req.VisitID != c.expected.visit || c.ctx.Err() != nil {
		return empty, web.ErrPluginToolDenied
	}
	args, err := pluginwire.ValidateToolArgs(tool.descriptor, req.Args)
	if err != nil || c.calls.Add(1) > maxPluginToolCalls {
		return empty, web.ErrPluginToolDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	current := func(ctx context.Context) bool { return d.pluginToolCurrent(ctx, c) }
	if !current(ctx) {
		return empty, web.ErrPluginToolDenied
	}
	r := d.pluginRuntime.Load()
	if r == nil {
		return empty, web.ErrPluginToolDenied
	}
	input := pluginwire.ToolInput{Snapshot: tool.snapshot, Args: args}
	result, err := r.InvokeToolIfCurrent(ctx, tool.qualified, tool.generation, input, current)
	// Even a failed callback may have raced a terminal report.
	if !current(ctx) || err != nil {
		return empty, web.ErrPluginToolDenied
	}
	return result, nil
}
