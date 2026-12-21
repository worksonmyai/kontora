package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
)

func TestWorkflowSimulateRecipe(t *testing.T) {
	const (
		implement = `{"node":"implement"}`
		pass      = `{"node":"tests","exit_code":0}`
		fail      = `{"node":"tests","exit_code":1}`
		exitTwo   = `{"node":"tests","exit_code":2}`
		repair    = `{"node":"repair"}`
		approve   = `{"node":"review","verdict":"approved"}`
		findings  = `{"node":"review","verdict":"changes_requested"}`
		release   = `{"node":"release","wait":"released"}`
		timeout   = `{"node":"release","wait":"timeout"}`

		handoff    = "Final: handoff (end, status=human_review)"
		inspection = "Final: inspection (end, status=paused)"
	)
	for _, tc := range []struct {
		name        string
		events      []string
		final       string
		portsInPath []string
		repairs     int
		rejected    bool
	}{
		{name: "clean success", events: []string{implement, pass, approve, release}, final: handoff,
			portsInPath: []string{"implement --complete--> tests", "tests --pass--> review", "review --complete--> approved", "approved --true--> release", "release --released--> handoff"}},
		{name: "repair then release", events: []string{implement, fail, repair, pass, approve, release}, final: handoff, repairs: 1,
			portsInPath: []string{"tests --fail--> repairable", "repairable --true--> repair-budget", "repair-budget --repeat--> repair (loop count 1)", "repair --complete--> tests", "tests --pass--> review", "approved --true--> release", "release --released--> handoff"}},
		{name: "two repairs can succeed", events: []string{implement, fail, repair, fail, repair, pass, approve, release}, final: handoff, repairs: 2},
		{name: "two repairs then exhaustion", events: []string{implement, fail, repair, fail, repair, fail}, final: inspection + ": loop repair-budget exhausted", repairs: 2,
			portsInPath: []string{"repair-budget --repeat--> repair (loop count 1)", "repair-budget --repeat--> repair (loop count 2)", "repair-budget --exhausted--> inspection (loop count 2)"}},
		{name: "exit two goes straight to inspection", events: []string{implement, exitTwo}, final: inspection,
			portsInPath: []string{"tests --fail--> repairable", "repairable --false--> inspection"}},
		{name: "findings are not approval", events: []string{implement, pass, findings}, final: inspection, portsInPath: []string{"approved --false--> inspection"}},
		{name: "wait timeout", events: []string{implement, pass, approve, timeout}, final: inspection, portsInPath: []string{"release --timeout--> inspection"}},
		{name: "implement failure", events: []string{`{"node":"implement","outcome":"failed"}`}, final: inspection, portsInPath: []string{"implement --failed--> inspection"}},
		{name: "repair failure", events: []string{implement, fail, `{"node":"repair","outcome":"failed"}`}, final: inspection, repairs: 1, portsInPath: []string{"repair --failed--> inspection"}},
		{name: "review failure", events: []string{implement, pass, `{"node":"review","outcome":"failed"}`}, final: inspection, portsInPath: []string{"review --failed--> inspection"}},
		{name: "waiting", events: []string{implement, pass, approve}, final: "Final: release (waiting, status=paused)"},
		{name: "missing input", events: []string{implement}, final: "Final: tests (missing input, status=todo)"},
		{name: "wrong node", events: []string{implement, approve}, final: `Final: tests (rejected, status=paused): event 2: expected node "tests", got "review"`, rejected: true},
		{name: "undeclared verdict", events: []string{implement, pass, `{"node":"review","verdict":"other"}`}, final: "event 3: undeclared agent verdict", rejected: true},
		{name: "invalid wait outcome", events: []string{implement, pass, approve, `{"node":"release","wait":"approved"}`}, final: `event 4: wait "release": unknown port "approved"; available ports: "released", "timeout"`, rejected: true},
		{name: "wait with null outcome", events: []string{implement, pass, approve, `{"node":"release","wait":"released","outcome":null}`}, final: "event 4: expected a wait outcome (released or timeout) without completion fields", rejected: true},
		{name: "wait with empty outcome", events: []string{implement, pass, approve, `{"node":"release","wait":"released","outcome":""}`}, final: "event 4: expected a wait outcome (released or timeout) without completion fields", rejected: true},
		{name: "wait with null verdict", events: []string{implement, pass, approve, `{"node":"release","wait":"released","verdict":null}`}, final: "event 4: expected a wait outcome (released or timeout) without completion fields", rejected: true},
		{name: "wait with empty verdict", events: []string{implement, pass, approve, `{"node":"release","wait":"released","verdict":""}`}, final: "event 4: expected a wait outcome (released or timeout) without completion fields", rejected: true},
		{name: "wait with null exit code", events: []string{implement, pass, approve, `{"node":"release","wait":"released","exit_code":null}`}, final: "event 4: expected a wait outcome (released or timeout) without completion fields", rejected: true},
		{name: "check with wait instead of exit code", events: []string{implement, `{"node":"tests","wait":"released"}`}, final: "event 2: wait is only valid at a declared wait", rejected: true},
		{name: "check without exit code", events: []string{implement, `{"node":"tests"}`}, final: "event 2: check completion requires exit_code", rejected: true},
		{name: "agent with empty wait", events: []string{`{"node":"implement","wait":""}`}, final: "event 1: wait is only valid at a declared wait", rejected: true},
		{name: "agent with null wait", events: []string{`{"node":"implement","wait":null}`}, final: "event 1: wait is only valid at a declared wait", rejected: true},
		{name: "extra event", events: []string{implement, exitTwo, release}, final: `event 3: no input expected after end node "inspection"`, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			scenario := filepath.Join(dir, "scenario.json")
			data := "[" + strings.Join(tc.events, ",") + "]"
			require.NoError(t, os.WriteFile(scenario, []byte(data), 0o644))
			env := []string{
				"HOME=" + dir, "XDG_CONFIG_HOME=" + dir,
				config.PathEnvVar + "=" + filepath.Join(dir, "not-created.yaml"),
				config.TicketsDirEnvVar + "=" + filepath.Join(dir, "not-created-store"),
				"PATH=" + dir,
			}
			stdout, stderr, err := runCLISeparated(t, env, nil, "workflow-simulate", "--recipe", "implement-test-review", "--scenario", scenario)
			if tc.rejected {
				require.Error(t, err)
				assert.Contains(t, stderr, "scenario transition rejected")
			} else {
				require.NoError(t, err, stderr)
				assert.Empty(t, stderr)
			}
			assert.Contains(t, stdout, tc.final)
			assert.Equal(t, tc.repairs, strings.Count(stdout, "repair-budget --repeat--> repair"))
			rest := stdout
			for _, edge := range tc.portsInPath {
				_, remaining, found := strings.Cut(rest, edge)
				require.True(t, found, "expected edge %q in order in %s", edge, stdout)
				rest = remaining
			}
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 1, "simulation must not create config, tickets, worktrees, or logs")
			assert.Equal(t, "scenario.json", entries[0].Name())
		})
	}
	stdout, stderr, err := runCLISeparated(t, nil, nil, "workflow-simulate", "--recipe", "implement-test-review", "--preflight")
	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, "Preflight found no rejected paths")
}

func TestWorkflowSimulateExplicitConfigOffline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("offline command contacted daemon: %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	command := "touch " + filepath.Join(dir, "runner-or-hook-ran")
	data := fmt.Sprintf(`default_agent: fake
agents:
  fake: {binary: does-not-exist}
tickets_dir: %q
worktrees_dir: %q
logs_dir: %q
hooks:
  stage_start:
    - run: %q
pipelines:
  mixed:
    version: 2
    entry: tests
    nodes:
      - {id: tests, type: check, command: %q, timeout: 1m}
      - {id: decision, type: condition, when: {field: exit_code, equals: 0}}
      - {id: ok, type: end, status: done}
      - {id: no, type: end, status: paused}
    edges:
      - {from: {node: tests, port: pass}, to: decision}
      - {from: {node: tests, port: fail}, to: no}
      - {from: {node: decision, port: 'true'}, to: ok}
      - {from: {node: decision, port: 'false'}, to: no}
`, filepath.Join(dir, "tickets"), filepath.Join(dir, "worktrees"), filepath.Join(dir, "logs"), command, command)
	require.NoError(t, os.WriteFile(path, []byte(data), 0o644))
	// Ambient config and the configured daemon must not override explicit offline inputs.
	env := []string{"KONTORA_URL=" + server.URL, config.PathEnvVar + "=" + filepath.Join(dir, "missing.yaml")}
	stdout, stderr, err := runCLISeparated(t, env, nil, "workflow-simulate", "--config", path, "--pipeline", "mixed", "--preflight")
	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, `Warning at "decision": condition branch never taken: "false"`)
	assert.NotContains(t, stdout, "Witness")

	scenario := filepath.Join(dir, "scenario.json")
	require.NoError(t, os.WriteFile(scenario, []byte(`[{"node":"tests","exit_code":2}]`), 0o644))
	stdout, stderr, err = runCLISeparated(t, env, nil, "workflow-simulate", "--config", path, "--pipeline", "mixed", "--scenario", scenario)
	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, "Final: no (end, status=paused)")
	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, data, string(contents))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 2, "no runtime artifacts or command side effects")
}

func TestWorkflowSimulatePluginResults(t *testing.T) {
	dir := t.TempDir()
	plugin := filepath.Join(dir, "release.lua")
	require.NoError(t, os.WriteFile(plugin, []byte(`local k = require('kontora')
local function offline() error('simulation called a plugin callback') end
local check = {version = 1, fields = {{name = 'build', type = 'int', required = true}}}
local decision = {version = 1, fields = {{name = 'decision', type = 'string', required = true}}}
return k.plugin {
  api_version = 2, name = 'release', required_features = {'workflow_bindings'},
  actions = {
    {name = 'checks', ports = {'pass'}, produces = {pass = check}, run = offline},
    {name = 'deploy', ports = {'ok'}, accepts = {approval = decision, checks = check}, run = offline},
  },
  waits = {{mode = 'review', ports = {'approved'}, default_poll = '1m', probe = offline,
            accepts = {checks = check}, produces = {approved = decision}}},
}`), 0o600))
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte(fmt.Sprintf(`
agents: {test: {binary: test}}
plugins: {release: {package: %q}}
pipelines:
  release:
    version: 2
    entry: ci
    nodes:
      - {id: ci, type: action, mode: release/checks}
      - id: approve
        type: wait
        mode: release/review
        timeout: 1h
        bindings:
          checks: {node: ci, port: pass}
      - id: deploy
        type: action
        mode: release/deploy
        bindings:
          checks: {node: ci, port: pass}
          approval: {node: approve, port: approved}
      - {id: done, type: end, status: done}
    edges:
      - {from: {node: ci, port: pass}, to: approve}
      - {from: {node: approve, port: approved}, to: deploy}
      - {from: {node: approve, port: timeout}, to: done}
      - {from: {node: deploy, port: ok}, to: done}
`, plugin)), 0o600))
	args := []string{"workflow-simulate", "--config", cfg, "--pipeline", "release"}
	stdout, stderr, err := runCLISeparated(t, nil, nil, append(args, "--preflight")...)
	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, `Binding "approval" at "deploy": node "approve", port "approved"`)
	assert.Contains(t, stdout, "Preflight found no rejected paths")
	assert.NotContains(t, stdout, "Paused")

	const checks = `{"node":"ci","port":"pass","data":{"build":42}}`
	for _, tc := range []struct {
		name, scenario, want string
		reject               bool
	}{
		{"bound", `[` + checks + `,{"node":"approve","wait":"approved","data":{"decision":"sample-decision"}},{"node":"deploy","port":"ok"}]`, "Final: done (end, status=done)", false},
		{"missing", `[` + checks + `,{"node":"approve","wait":"approved"}]`, "Final: deploy (paused, status=paused):", false},
		{"invalid", `[` + checks + `,{"node":"approve","wait":"approved","data":{"decision":false}}]`, "event 2:", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scenario := filepath.Join(dir, "scenario.json")
			require.NoError(t, os.WriteFile(scenario, []byte(tc.scenario), 0o600))
			stdout, stderr, err := runCLISeparated(t, nil, nil, append(args, "--scenario", scenario)...)
			if tc.reject {
				require.Error(t, err)
			} else {
				require.NoError(t, err, stderr)
			}
			assert.Contains(t, stdout, tc.want)
			assert.Contains(t, stdout, `Binding "checks" at "approve": node "ci", port "pass" (run-1)`)
			assert.NotContains(t, stdout+stderr, "sample-decision")
			if tc.name == "bound" {
				assert.Contains(t, stdout, `Binding "approval" at "deploy": node "approve", port "approved" (wait-2)`)
			} else {
				assert.NotContains(t, stdout, "deploy --ok-->")
			}
		})
	}
}

func TestWorkflowSimulateDefaultFailurePause(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	scenario := filepath.Join(dir, "scenario.json")
	const data = `
agents:
  fake: {binary: does-not-exist}
stages:
  work: {prompt: implement}
pipelines:
  work:
    version: 2
    entry: implement
    nodes:
      - {id: implement, type: agent, stage: work, agent: fake, completion: exit_code}
      - {id: tests, type: check, command: "true", timeout: 1m}
      - {id: done, type: end, status: done}
    edges:
      - {from: {node: implement, port: complete}, to: tests}
      - {from: {node: tests, port: pass}, to: done}
`
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	args := []string{"workflow-simulate", "--config", path, "--pipeline", "work"}
	for _, tc := range []struct{ node, events, reason string }{
		{"implement", `[{"node":"implement","exit_code":7}]`, `agent "implement" exited with code 7 (no failed edge)`},
		{"tests", `[{"node":"implement","exit_code":0},{"node":"tests","exit_code":2}]`, `check "tests" exited with code 2 (no fail edge)`},
	} {
		t.Run(tc.node, func(t *testing.T) {
			require.NoError(t, os.WriteFile(scenario, []byte(tc.events), 0o600))
			stdout, stderr, err := runCLISeparated(t, nil, nil, append(args, "--scenario", scenario)...)
			require.NoError(t, err, stderr)
			assert.Contains(t, stdout, fmt.Sprintf("Final: %s (paused, status=paused): %s", tc.node, tc.reason))
			assert.NotContains(t, stdout, "--> done")
		})
	}

	stdout, stderr, err := runCLISeparated(t, nil, nil, append(args, "--preflight")...)
	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, `Paused at "implement": agent "implement" exited with code 1 (no failed edge)`)
	assert.Contains(t, stdout, `Paused at "tests": check "tests" exited with code 1 (no fail edge)`)
	assert.Contains(t, stdout, "implement --complete--> tests")
	assert.Contains(t, stdout, "Preflight found no rejected paths")
	assert.NotContains(t, stdout, "Rejected at")
}

func TestWorkflowSimulateBlockedAgent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	scenario := filepath.Join(dir, "scenario.json")
	require.NoError(t, os.WriteFile(scenario, []byte(`[{"node":"implement","outcome":"blocked","exit_code":7}]`), 0o600))
	const data = `
agents:
  fake: {binary: does-not-exist}
stages:
  work: {prompt: implement}
pipelines:
  work:
    version: 2
    entry: implement
    nodes:
      - {id: implement, type: agent, stage: work, agent: fake}
      - {id: review, type: agent, stage: work, agent: fake}
      - {id: stop, type: end, status: paused}
    edges:
      - {from: {node: implement, port: complete}, to: review}
      - {from: {node: implement, port: failed}, to: stop}
      - {from: {node: review, port: complete}, to: stop}
      - {from: {node: review, port: failed}, to: stop}
`
	for _, tc := range []struct {
		name, edge, final string
		steps             int
	}{
		{"no edge", "", "Final: implement (rejected, status=paused)", 5},
		{"configured edge", "      - {from: {node: implement, port: blocked}, to: review}\n", "Final: review (missing input, status=todo)", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, []byte(data+tc.edge), 0o600))
			args := []string{"workflow-simulate", "--config", path, "--pipeline", "work"}
			stdout, stderr, err := runCLISeparated(t, nil, nil, append(args, "--scenario", scenario)...)
			if tc.edge == "" {
				require.Error(t, err)
				assert.Contains(t, stdout, "event 1: executable blocked")
				assert.NotContains(t, stdout, "--blocked-->")
			} else {
				require.NoError(t, err, stderr)
				assert.Contains(t, stdout, "implement --blocked--> review")
			}
			assert.Contains(t, stdout, tc.final)

			stdout, stderr, err = runCLISeparated(t, nil, nil, append(args, "--preflight")...)
			require.NoError(t, err, stderr)
			assert.Contains(t, stdout, fmt.Sprintf("Preflight found no rejected paths in %d interpreter steps.", tc.steps))
		})
	}
}

func TestWorkflowSimulateCheckoutPreflight(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ci.lua"), []byte(`
local function wait(mode, needs)
  return {mode=mode, ports={'ready'}, default_poll='1m', needs=needs,
    probe=function() error('preflight must not run a probe') end}
end
return require('kontora').plugin {name='ci', waits={
  wait('build', {'commit'}), wait('artifact', {'worktree'}), wait('receipt', nil),
}}
`), 0o600))
	for _, tc := range []struct {
		mode string
		warn bool
	}{
		{"build", true}, {"artifact", true}, {"receipt", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			data := fmt.Sprintf(`agents: {test: {binary: "true"}}
plugins_dir: %q
plugins: {ci: {path: ci.lua}}
pipelines:
  deploy:
    version: 2
    entry: approval
    nodes:
      - {id: approval, type: wait, mode: human}
      - {id: evidence, type: wait, mode: ci/%s, timeout: 1h}
      - {id: end, type: end, status: done}
    edges:
      - {from: {node: approval, port: released}, to: evidence}
      - {from: {node: evidence, port: ready}, to: end}
      - {from: {node: evidence, port: timeout}, to: end}
`, dir, tc.mode)
			require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
			stdout, stderr, err := runCLISeparated(t, []string{"PATH=" + dir}, nil, "workflow-simulate", "--config", path, "--pipeline", "deploy", "--preflight")
			require.NoError(t, err, stderr)
			assert.Empty(t, stderr)
			if tc.warn {
				assert.Contains(t, stdout, `Warning at "evidence":`)
				assert.Contains(t, stdout, `requires an existing checkout`)
				assert.Contains(t, stdout, `Witness (entry "approval"):`)
				assert.Contains(t, stdout, `approval --released--> evidence`)
			} else {
				assert.NotContains(t, stdout, "Warning")
			}
		})
	}
}

func TestWorkflowSimulateCommandCondition(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	scenario := filepath.Join(dir, "scenario.json")
	marker := filepath.Join(dir, "condition-ran")
	data := fmt.Sprintf(`default_agent: fake
agents:
  fake: {binary: does-not-exist}
pipelines:
  probe:
    version: 2
    entry: tests
    nodes:
      - {id: tests, type: check, command: 'exit 1', timeout: 1m}
      - {id: decision, type: condition, command: %q}
      - {id: yes, type: end, status: done}
      - {id: no, type: end, status: paused}
    edges:
      - {from: {node: tests, port: pass}, to: decision}
      - {from: {node: tests, port: fail}, to: no}
      - {from: {node: decision, port: 'true'}, to: yes}
      - {from: {node: decision, port: 'false'}, to: no}
`, fmt.Sprintf("touch %q", marker))
	require.NoError(t, os.WriteFile(path, []byte(data), 0o644))
	args := []string{"workflow-simulate", "--config", path, "--pipeline", "probe"}
	stdout, stderr, err := runCLISeparated(t, nil, nil, append(args, "--preflight")...)
	require.NoError(t, err, stderr)
	assert.Contains(t, stdout, "Preflight uses only synthetic exit codes 0 and 1 for command conditions.")
	assert.Contains(t, stdout, "Preflight found no rejected paths in 5 interpreter steps.")
	assert.NoFileExists(t, marker)

	const (
		check = `{"node":"tests","exit_code":0}`
		shape = "event 2: command condition requires exit_code without outcome, verdict, or wait"
	)
	for _, tc := range []struct {
		name, event, want string
		reject            bool
	}{
		{name: "missing input", want: "Final: decision (missing input, status=todo)"},
		{name: "true", event: `{"node":"decision","exit_code":0}`, want: "decision --true--> yes\nFinal: yes (end, status=done)"},
		{name: "false", event: `{"node":"decision","exit_code":1}`, want: "decision --false--> no\nFinal: no (end, status=paused)"},
		{name: "wrong node", event: `{"node":"no","exit_code":0}`, want: `event 2: expected node "decision", got "no"`, reject: true},
		{name: "other exit", event: `{"node":"decision","exit_code":2}`, want: "event 2: condition decision exited with code 2", reject: true},
		{name: "missing exit code", event: `{"node":"decision"}`, want: shape, reject: true},
		{name: "null exit code", event: `{"node":"decision","exit_code":null}`, want: shape, reject: true},
		{name: "outcome", event: `{"node":"decision","exit_code":0,"outcome":"complete"}`, want: shape, reject: true},
		{name: "null outcome", event: `{"node":"decision","exit_code":0,"outcome":null}`, want: shape, reject: true},
		{name: "verdict", event: `{"node":"decision","exit_code":0,"verdict":"approved"}`, want: shape, reject: true},
		{name: "empty verdict", event: `{"node":"decision","exit_code":0,"verdict":""}`, want: shape, reject: true},
		{name: "wait", event: `{"node":"decision","exit_code":0,"wait":"released"}`, want: shape, reject: true},
		{name: "null wait", event: `{"node":"decision","exit_code":0,"wait":null}`, want: shape, reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := []string{check}
			if tc.event != "" {
				events = append(events, tc.event)
			}
			require.NoError(t, os.WriteFile(scenario, []byte("["+strings.Join(events, ",")+"]"), 0o644))
			stdout, stderr, err := runCLISeparated(t, nil, nil, append(args, "--scenario", scenario)...)
			if tc.reject {
				require.Error(t, err)
				assert.Contains(t, stderr, "scenario transition rejected")
				assert.Contains(t, stdout, "Final: decision (rejected, status=paused)")
				assert.NotContains(t, stdout, "decision --")
			} else {
				require.NoError(t, err, stderr)
			}
			assert.Contains(t, stdout, "tests --pass--> decision")
			assert.Contains(t, stdout, tc.want)
			assert.NoFileExists(t, marker)
		})
	}
}

func TestWorkflowSimulateConditionHelp(t *testing.T) {
	out, err := runCLI(t, nil, "workflow-simulate", "--help")
	require.NoError(t, err, out)
	assert.Contains(t, out, "Path to JSON scenario (command condition events require node and exit_code only)")
	assert.Contains(t, out, "Check modeled routes for rejections (command condition exits: 0 and 1)")
}

func TestWorkflowSimulateInvalidInput(t *testing.T) {
	dir := t.TempDir()
	scenario := filepath.Join(dir, "scenario.json")
	const recipe = "--recipe=implement-test-review"
	for _, tc := range []struct {
		name, input, want string
		args              []string
	}{
		{name: "no source", args: []string{"--preflight"}, want: "select either --recipe"},
		{name: "no mode", args: []string{recipe}, want: "select exactly one"},
		{name: "two modes", args: []string{recipe, "--preflight", "--scenario", scenario}, want: "select exactly one"},
		{name: "two sources", args: []string{recipe, "--preflight", "--config", "missing.yaml"}, want: "--recipe cannot be combined"},
		{name: "no explicit config", args: []string{"--pipeline=mixed", "--preflight"}, want: "both --config FILE and --pipeline NAME"},
		{name: "no explicit pipeline", args: []string{"--config=missing.yaml", "--preflight"}, want: "both --config FILE and --pipeline NAME"},
		{name: "legacy recipe", args: []string{"--recipe=plan-only", "--preflight"}, want: "unknown graph recipe"},
		{name: "unknown field", input: `[{"node":"implement","command":"exit 2"}]`, want: `event 1: unknown field "command"`},
		{name: "duplicate node", input: `[{"node":"implement"},{"node":"other","node":"tests","exit_code":0}]`, want: `event 2: duplicate field "node"`},
		{name: "duplicate wait", input: `[{"node":"release","wait":"timeout","wait":"released"}]`, want: `event 1: duplicate field "wait"`},
		{name: "duplicate wait with different case", input: `[{"node":"release","wait":"timeout","WAIT":"released"}]`, want: `event 1: duplicate field "WAIT": matches earlier field "wait" (case-insensitive)`},
		{name: "null event", input: `[{"node":"implement"},null]`, want: `event 2: expected a JSON object`},
		{name: "malformed event", input: `[{"node":"implement"},{"node":}]`, want: `event 2: invalid character`},
		{name: "trailing input", input: `[] []`, want: "unexpected data after scenario array"},
		{name: "null input", input: `null`, want: "expected a JSON array"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.args
			if tc.input != "" {
				require.NoError(t, os.WriteFile(scenario, []byte(tc.input), 0o644))
				args = []string{recipe, "--scenario", scenario}
			}
			stdout, stderr, err := runCLISeparated(t, nil, nil, append([]string{"workflow-simulate"}, args...)...)
			require.Error(t, err)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, tc.want)
		})
	}
}
