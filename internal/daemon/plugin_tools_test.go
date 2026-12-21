package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func forgeToolGraph(t *testing.T) (*forgeRelease, *config.Config, configload.Plugins) {
	t.Helper()
	f := newForgeRelease(t, false, false, http.NotFound)
	f.cfg.Web = config.Web{Enabled: new(true), Host: "127.0.0.1", Port: 8080, Token: config.WebTokenSource{Literal: "test-operator"}}
	f.cfg.Agents["pi"] = config.Agent{Binary: "pi", Environment: map[string]string{"KONTORA_TOKEN": "test-operator"}}
	f.cfg.Stages["inspect"] = config.Stage{Prompt: "Inspect the accepted check", PluginTools: map[string]string{"ci": "forge/explain"}}
	graph := f.cfg.Pipelines["release"].Graph
	graph.Nodes = []config.WorkflowNode{graph.Nodes[0], graph.Nodes[1], {
		ID: "explain", Type: "agent", Agent: "pi", Stage: "inspect",
		Bindings: map[string]config.WorkflowBinding{"ci": {Node: "ci", Port: "pass"}},
	}, graph.Nodes[4], graph.Nodes[5]}
	graph.Edges = []config.WorkflowEdge{
		conditionTestEdge("publish", "complete", "ci"), conditionTestEdge("publish", "failed", "stop"),
		conditionTestEdge("ci", "pass", "explain"), conditionTestEdge("ci", "fail", "stop"), conditionTestEdge("ci", "timeout", "stop"),
		conditionTestEdge("explain", "complete", "review"), conditionTestEdge("explain", "failed", "stop"),
	}
	data, err := yaml.Marshal(f.cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.configPath, data, 0o600))
	cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), f.configPath)
	require.NoError(t, err)
	cfg.Web.Port = 0
	return f, cfg, plugins
}

func TestPluginToolAgentOverride(t *testing.T) {
	_, cfg, plugins := forgeToolGraph(t)
	defer plugins.Close()
	graph := cfg.Pipelines["release"].Graph
	_, err := workflowFingerprint(cfg, &ticket.Ticket{Agent: "agent1"}, graph)
	require.ErrorContains(t, err, "explain")
	_, err = workflowFingerprint(cfg, &ticket.Ticket{Agent: "pi"}, graph)
	require.NoError(t, err)
}

type reportingToolRuntime struct {
	pluginwire.Runtime
	report <-chan RunnerParams
	fail   bool
}

func (r reportingToolRuntime) Invoke(ctx context.Context, kind, id string, input json.RawMessage) (json.RawMessage, error) {
	if kind == "tool" {
		select {
		case p := <-r.report:
			if err := publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "Inspected"}); err != nil {
				return nil, err
			}
			if r.fail {
				return nil, context.Canceled
			}
		default:
		}
	}
	return r.Runtime.Invoke(ctx, kind, id, input)
}

func TestForgePluginTool(t *testing.T) {
	for _, retirement := range []string{"terminal report", "report during tool", "report during failed tool", "package replacement", "runner exit", "cancellation", "call limit"} {
		t.Run(retirement, func(t *testing.T) {
			t.Setenv(pluginToolTokenEnv, "inherited")
			f, cfg, plugins := forgeToolGraph(t)
			var duringTool chan RunnerParams
			if retirement == "report during tool" || retirement == "report during failed tool" {
				duringTool = make(chan RunnerParams, 1)
				forge := plugins["forge"]
				forge.Runtime = reportingToolRuntime{forge.Runtime, duringTool, retirement == "report during failed tool"}
				plugins["forge"] = forge
			}
			started := make(chan RunnerParams, 1)
			finish := make(chan struct{})
			d := f.newDaemon(cfg, WithConfigPath(f.configPath), WithDebounce(time.Hour), WithLoadedPlugins(plugins), WithWorkflowWaitClock(f.clock), WithRunner(func(ctx context.Context, p RunnerParams) (process.Result, error) {
				if p.Env[session.ResultStageEnvVar] == "publish" {
					assert.Empty(t, p.Env[pluginToolTokenEnv])
					report := session.Result{Outcome: "complete", Summary: "Published", Outputs: &runoutput.Outputs{Commit: runoutput.Commit{SHA: f.sha, Subject: "Published"}}}
					return workflowWaitTestResult(f.clock, 0), publishWorkflowWaitTestResult(p, report)
				}
				started <- p
				select {
				case <-ctx.Done():
				case <-finish:
				}
				return workflowWaitTestResult(f.clock, 0), nil
			}))
			stop := runDaemon(t, d)
			defer stop()
			var p RunnerParams
			select {
			case p = <-started:
			case <-time.After(12 * time.Second):
				t.Fatal("tool runner did not start: ", f.readTask(forgeReleaseID+".md").LastError)
			}
			token := p.Env[pluginToolTokenEnv]
			require.True(t, strings.HasPrefix(token, web.PluginToolTokenPrefix))
			for _, key := range []string{"KONTORA_TOKEN", config.ServerTokenEnvVar, "KONTORA_OPERATOR_TOKEN", supervisorTokenEnv} {
				require.Empty(t, p.Env[key])
			}
			var defs []piPluginTool
			require.NoError(t, json.Unmarshal([]byte(p.Env[pluginToolsEnv]), &defs))
			require.Len(t, defs, 1)
			require.Equal(t, "ci", defs[0].Name)
			require.NotContains(t, p.Env[pluginToolsEnv], f.sha)
			inv, err := session.InvocationFromEnv(func(key string) string { return p.Env[key] })
			require.NoError(t, err)
			endpoint := p.Env[pluginToolURLEnv]
			call := func(url, credential string, req web.PluginToolRequest, status int) string {
				t.Helper()
				body, err := json.Marshal(req)
				require.NoError(t, err)
				r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(body))
				require.NoError(t, err)
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", "Bearer "+credential)
				res, err := http.DefaultClient.Do(r)
				require.NoError(t, err)
				defer res.Body.Close()
				payload, err := io.ReadAll(res.Body)
				require.NoError(t, err)
				require.Equal(t, status, res.StatusCode, "%s", payload)
				return string(payload)
			}
			req := web.PluginToolRequest{TicketID: forgeReleaseID, InvocationID: inv.ID, VisitID: inv.NodeVisitID, Tool: "ci", Args: json.RawMessage(`{"detail":true}`)}
			forgeCalls := func() int64 {
				for _, plugin := range d.ListPlugins() {
					if plugin.Name == "forge" {
						return plugin.Calls
					}
				}
				t.Fatal("missing forge runtime")
				return 0
			}
			before := forgeCalls()
			for _, change := range []func(*web.PluginToolRequest){
				func(r *web.PluginToolRequest) { r.TicketID = "other-ticket" },
				func(r *web.PluginToolRequest) { r.InvocationID = "another-invocation" },
				func(r *web.PluginToolRequest) { r.VisitID = "another-visit" },
				func(r *web.PluginToolRequest) { r.Tool = "explain" },
				func(r *web.PluginToolRequest) { r.Args = json.RawMessage(`{"commit":"untrusted"}`) },
			} {
				bad := req
				change(&bad)
				call(endpoint, token, bad, http.StatusForbidden)
			}
			call(endpoint, "test-operator", req, http.StatusUnauthorized)
			call(strings.TrimSuffix(endpoint, "plugin-tools")+"tickets", token, req, http.StatusForbidden)
			call(endpoint, token+"x", req, http.StatusForbidden)
			require.Equal(t, before, forgeCalls())
			require.JSONEq(t, `{"text":"compile passed for commit `+f.sha+`. Build: https://example.org/build/1"}`, call(endpoint, token, req, http.StatusOK))
			require.EqualValues(t, 1, f.checks.Load())
			key := sha256.Sum256([]byte(token))
			value, ok := d.pluginToolCapabilities.Load(key)
			require.True(t, ok)
			revoked := func() bool {
				_, active := d.pluginToolCapabilities.Load(key)
				return !active && value.(*pluginToolCapability).ctx.Err() != nil
			}
			switch retirement {
			case "terminal report", "report during tool", "report during failed tool":
				if retirement == "terminal report" {
					require.NoError(t, publishWorkflowWaitTestResult(p, session.Result{Outcome: "complete", Summary: "Inspected"}))
				} else {
					duringTool <- p
				}
				call(endpoint, token, req, http.StatusForbidden)
				require.True(t, revoked())
				require.NoError(t, os.Remove(inv.ResultPath))
				call(endpoint, token, req, http.StatusForbidden)
				require.True(t, p.TerminalReported(), "runner must retain the tool's observation")
				return
			case "package replacement":
				provider := f.cfg.Plugins["release"].Providers.HTTP["deploy"]
				provider.Methods = []string{http.MethodGet}
				f.cfg.Plugins["forge"].Providers.HTTP["ci"] = provider
				data, err := yaml.Marshal(f.cfg)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(f.configPath, data, 0o600))
				require.NoError(t, d.reloadConfig())
			case "runner exit":
				close(finish)
				require.Eventually(t, revoked, 5*time.Second, 10*time.Millisecond)
			case "call limit":
				for i := 1; i < maxPluginToolCalls; i++ {
					_, err := d.UsePluginTool(t.Context(), token, req)
					require.NoError(t, err)
				}
				require.Equal(t, before+maxPluginToolCalls, forgeCalls())
			case "cancellation":
				require.NoError(t, d.MoveTicket(forgeReleaseID, "paused"))
			}
			call(endpoint, token, req, http.StatusForbidden)
		})
	}
}
