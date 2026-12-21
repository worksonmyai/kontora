package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/hook"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func writeHookPlugin(t *testing.T, dir, name, source string) string {
	t.Helper()
	path := filepath.Join(dir, name+".lua")
	require.NoError(t, os.WriteFile(path, []byte("local k=require('kontora')\n"+source), 0o600))
	return path
}

func TestPluginHooksOrderAndContext(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	alpha := writeHookPlugin(t, dir, "first", `
return k.plugin{name='first', api_version=2, permissions={'tickets.read','tickets.write','state.write','state.read'},
 settings={{name='mode', type='string', default='gate'}}, hooks={
 {id='setup', event='worktree_created', run=function(i)
   assert(i.event=='worktree_created' and i.id=='alpha/setup' and i.plugin.name=='alpha')
   assert(i.plugin.settings.mode=='gate' and i.stage=='step1' and i.agent=='agent1' and i.project=='repo')
   assert(i.ticket_id=='tst-hooks' and i.source=='primary' and i.ticket_file:match('tst%-hooks.md$'))
   assert(i.repo_path~='' and i.branch~='' and i.worktree~='' and i.exit_code==nil)
   local t=k.tickets.get(i.ticket_id)
   local ok,err=pcall(k.tickets.pause,{id=i.ticket_id, source=i.source, revision=t.revision, request_id='self'})
   assert(not ok and err.code=='denied')
   k.state.set('prepared',i.worktree)
 end},
 {id='z', event='stage_start', on_failure='warn', run=function() error('private-message') end},
 {id='policy',event='stage_start',on_failure='warn',run=function() return k.json.decode('{"allowed":null}').allowed end},
 {id='a', event='stage_start', run=function(i) return i.worktree==k.state.get('prepared') end},
 {id='cleanup', event='stage_end', run=function() return false end},
 {id='verify', event='stage_end', on_failure='pause', run=function(i)
   assert(i.exit_code==0 and i.event=='stage_end' and i.run_outcome~=nil)
 end}
}}`)
	zeta := writeHookPlugin(t, dir, "last", `return k.plugin{name='last', api_version=2, hooks={
 {id='start', event='stage_start', run=function() return true end}
}}`)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf(`plugins_dir: %q
plugins:
  zeta: {package: %q}
  alpha: {package: %q, grants: [tickets.read, tickets.write, state.read, state.write]}
hooks:
  stage_start: [{name: global, run: 'true'}]
projects:
  repo:
    path: %q
    hooks:
      stage_start: [{name: project, run: 'true'}]
`, dir, zeta, alpha, h.repoDir)}))
	stop := startDaemon(t, d)
	defer stop()
	h.writeTicket("tst-hooks.md", h.taskMD("tst-hooks", "todo", "one-stage"))
	got := h.waitForStatus("tst-hooks.md", ticket.StatusDone, 15*time.Second)
	require.Empty(t, got.LastError)
	var names []string
	for _, line := range readLines(t, hookLogPath(d.config(), got.ID)) {
		fields := strings.Fields(line)
		require.Len(t, fields, 5)
		names = append(names, fields[3])
	}
	require.Equal(t, []string{"alpha/setup", "global", "project", "alpha/z", "alpha/policy", "alpha/a", "zeta/start", "alpha/cleanup", "alpha/verify"}, names)
	require.Contains(t, h.logBuf.String(), "hook alpha/z")
	require.Contains(t, h.logBuf.String(), "hook alpha/policy")
	require.Contains(t, h.logBuf.String(), "hook alpha/cleanup")
	require.NotContains(t, h.logBuf.String(), "private-message")
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "alpha", TicketID: got.ID})
	require.NoError(t, err)
	want := []struct {
		id, policy        string
		outcome, decision pluginwire.Reason
	}{
		{"verify", "pause", pluginwire.OK, pluginwire.Allowed},
		{"cleanup", "warn", pluginwire.OK, pluginwire.Refused},
		{"a", "pause", pluginwire.OK, pluginwire.Allowed},
		{"policy", "warn", pluginwire.Error, pluginwire.Rejected},
		{"z", "warn", pluginwire.Error, pluginwire.Failed},
		{"setup", "pause", pluginwire.OK, pluginwire.Allowed},
	}
	require.Len(t, history.Attempts, len(want))
	for i, a := range history.Attempts {
		require.Equal(t, "hook", a.Kind)
		require.Equal(t, "alpha/"+want[i].id, a.Callback)
		require.Equal(t, want[i].outcome, a.Outcome)
		require.Equal(t, pluginwire.Resolution{Decision: want[i].decision, Policy: want[i].policy}, a.Resolution)
		trace, err := d.pluginHistory.Trace(a.TraceID)
		require.NoError(t, err)
		require.NotContains(t, fmt.Sprintf("%+v", trace), "private-message")
	}
}

func TestPluginHooksRefuseBeforeLaunch(t *testing.T) {
	for _, tc := range []struct{ name, timeout, code, want string }{
		{"refused", "5s", "return false", "plugin refused"},
		{"failed", "5s", "error('private-message')", "plugin callback failed"},
		{"invalid", "5s", "return 'yes'", "plugin hook must return nil or a boolean"},
		{"null", "5s", `return k.json.decode('{"allowed":null}').allowed`, "plugin hook must return nil or a boolean"},
		{"timeout", "300ms", "while true do end", "timed out after 300ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReloadHarness(t)
			dir := t.TempDir()
			called := filepath.Join(dir, "launched")
			path := writeHookPlugin(t, dir, "ci", `return k.plugin{name='ci', api_version=2, hooks={
 {id='gate',event='stage_start',timeout='`+tc.timeout+`',run=function() `+tc.code+` end},
 {id='later',event='stage_start',run=function() end},
 {id='cleanup',event='stage_end',run=function() end}
}}`)
			d := h.newDaemonWithConfig(t, h.yaml(configOpts{
				agent1Binary: writeScript(t, fmt.Sprintf("touch %q\n", called)),
				extra:        fmt.Sprintf("plugins_dir: %q\nplugins: {checks: {package: %q}}\n", dir, path),
			}))
			stop := startDaemon(t, d)
			defer stop()
			h.writeTicket("tst-veto.md", h.taskMD("tst-veto", "todo", "one-stage"))
			got := h.waitForStatus("tst-veto.md", ticket.StatusPaused, 15*time.Second)
			require.Contains(t, got.LastError, "hook checks/gate: "+tc.want)
			require.NotContains(t, got.Body, "private-message")
			require.NoFileExists(t, called)
			require.Empty(t, got.History)
			require.Len(t, readLines(t, hookLogPath(d.config(), got.ID)), 1)
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: got.ID, Failures: true})
			require.NoError(t, err)
			require.Len(t, history.Attempts, 1)
			require.Equal(t, "checks/gate", history.Attempts[0].Callback)
			require.Equal(t, "pause", history.Attempts[0].Policy)
		})
	}
}

func TestPluginHooksFrozenAutomation(t *testing.T) {
	for _, removed := range []bool{false, true} {
		t.Run(fmt.Sprintf("removed=%t", removed), func(t *testing.T) {
			_, d, def, cfg := frozenAutomationFixture(t, "repo")
			path := writeHookPlugin(t, t.TempDir(), "ci", `return k.plugin{name='ci', api_version=2, hooks={
 {id='check',event='stage_start',run=function(i)
   assert(i.automation_id~='' and i.run_number==1 and i.ticket_id=='')
   return false
 end}
}}`)
			entry := config.Plugin{Package: path}
			cfg.Plugins = map[string]config.Plugin{"ci": entry}
			plugin, err := configload.LoadConfigured(t.Context(), "ci", path, entry, lua.Options{})
			require.NoError(t, err)
			stop, err := d.startPlugins(t.Context(), cfg, configload.Plugins{"ci": plugin})
			require.NoError(t, err)
			t.Cleanup(stop)
			run := freezeTestAutomation(t, d, def, cfg, "first")
			want := "plugin refused"
			if removed {
				d.pluginRuntime.Load().Replace(nil)
				want = registry.ErrUnavailable.Error()
			}
			d.runner = func(context.Context, RunnerParams) (process.Result, error) {
				t.Fatal("automation ran after hook refusal")
				return process.Result{}, nil
			}
			require.True(t, executeFrozenAutomation(d, run))
			got, err := d.automationStore.GetRun(def.ID, run.N)
			require.NoError(t, err)
			require.Equal(t, "failed", got.Outcome)
			require.Contains(t, got.Result, want)
			history, err := d.pluginHistory.History(pluginwire.HistoryQuery{Plugin: "ci"})
			require.NoError(t, err)
			require.Len(t, history.Attempts, 1)
			a := history.Attempts[0]
			require.Equal(t, "ci/check", a.Callback)
			require.Equal(t, "pause", a.Policy)
			if removed {
				require.Empty(t, a.InstallID)
				require.Equal(t, pluginwire.Unavailable, a.Outcome)
				require.Equal(t, pluginwire.Discarded, a.Decision)
			} else {
				require.Equal(t, pluginwire.OK, a.Outcome)
				require.Equal(t, pluginwire.Refused, a.Decision)
			}
		})
	}
}

func TestPluginHooksPinGenerationBeforeShellCommand(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := writeHookPlugin(t, dir, "ci", `return k.plugin{name='ci', api_version=2, hooks={
 {id='gate',event='stage_start',run=function() return false end}
}}`)
	d := h.newDaemonWithConfig(t, h.yaml(configOpts{extra: fmt.Sprintf(`plugins_dir: %q
plugins: {ci: {package: %q}}
hooks:
  stage_start:
    - run: touch started; while [ ! -f release ]; do sleep 0.02; done
`, dir, path)}))
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	defer stop()
	old := d.pluginRuntime.Load().Interactive()[0].Generation
	hc := hook.Context{TicketID: "tst-reload", Event: config.HookStageStart, RepoPath: h.repoDir, Worktree: h.wtDir}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- d.runHooks(ctx, d.config(), d.log, hc) }()
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(h.wtDir, "started"))
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
	writeHookPlugin(t, dir, "ci", `return k.plugin{name='ci', api_version=2, hooks={
 {id='gate',event='stage_start',run=function() return true end}
}}`)
	require.NoError(t, d.ReloadPlugin(ctx, "ci"))
	require.NoError(t, os.WriteFile(filepath.Join(h.wtDir, "release"), nil, 0o600))
	require.ErrorIs(t, <-done, registry.ErrUnavailable)
	require.NoError(t, d.runHooks(ctx, d.config(), d.log, hc))
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: hc.TicketID})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 2)
	current, stale := history.Attempts[0], history.Attempts[1]
	require.Equal(t, old, stale.InstallID)
	require.Equal(t, pluginwire.Unavailable, stale.Outcome)
	require.Equal(t, pluginwire.Discarded, stale.Decision)
	require.NotEqual(t, old, current.InstallID)
	require.Equal(t, pluginwire.Allowed, current.Decision)
}

func TestPluginHooksRecoverCheckoutBeforeFirstCallback(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := writeHookPlugin(t, dir, "ci", `return k.plugin{name='ci', api_version=2, permissions={'state.read','state.write'}, hooks={
 {id='setup',event='worktree_created',run=function(i)
   assert(not k.state.get('prepared'))
   k.state.set('prepared',i.worktree)
 end},
 {id='start',event='stage_start',run=function(i) assert(k.state.get('prepared')==i.worktree) end}
}}`)
	yaml := h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {package: %q, grants: [state.read, state.write]}}\n", dir, path)})
	d := h.newDaemonWithConfig(t, yaml)
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	t.Cleanup(stop)
	const id = "tst-prep"
	h.writeTicket(id+".md", h.taskMD(id, "todo", "two-stage"))
	wt, created, err := d.createTicketWorktree(d.config(), worktree.CreateOpts{
		RepoPath: h.repoDir, RepoName: h.repoName, TaskID: id, Branch: autoTicketBranch(d.config(), h.readTask(id+".md")),
	})
	require.NoError(t, err)
	require.True(t, created)
	require.True(t, worktreeUnprepared(d.config(), id, wt))
	require.NoFileExists(t, filepath.Join(h.logsDir, id, "worktree.creating"))
	stop()

	restarted := h.newDaemonWithConfig(t, yaml)
	defer startDaemon(t, restarted)()
	h.waitForStatus(id+".md", ticket.StatusDone, 15*time.Second)
	require.NoFileExists(t, unpreparedMarkerPath(restarted.config(), id))
	require.Len(t, readLines(t, hookLogPath(restarted.config(), id)), 3)
}

func TestPluginVisitAttemptAfterWake(t *testing.T) {
	rec := &executionRecord{Continuation: true}
	rec.Invocation.WorkflowExecutionID, rec.Invocation.NodeVisitID = "exec", "visit"
	tk := &ticket.Ticket{History: []ticket.HistoryEntry{
		{WorkflowExecutionID: "exec", NodeVisitID: "previous"},
		{WorkflowExecutionID: "exec", NodeVisitID: "visit", RunOutcome: ticket.RunOutcomeWaiting},
		{WorkflowExecutionID: "exec", NodeVisitID: "visit", Continuation: true, RunOutcome: ticket.RunOutcomeWaiting},
	}}
	require.Equal(t, 1, pluginVisitAttempt(tk, rec))
	rec.Continuation = false
	require.Equal(t, 2, pluginVisitAttempt(tk, rec))
}

func TestPluginHooksGraphRetryAttempt(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: workflowTestGraph()}
	path := writeHookPlugin(t, t.TempDir(), "ci", `return k.plugin{name='ci', api_version=2, hooks={
 {id='guard', event='stage_start', on_failure='pause', run=function() return false end}
}}`)
	entry := config.Plugin{Package: path}
	h.cfg.Plugins = map[string]config.Plugin{"ci": entry}
	plugin, err := configload.LoadConfigured(t.Context(), "ci", path, entry, lua.Options{})
	require.NoError(t, err)
	d := h.newDaemon(h.cfg)
	stop, err := d.startPlugins(t.Context(), h.cfg, configload.Plugins{"ci": plugin})
	require.NoError(t, err)
	defer stop()
	const id = "tst-hook-retry"
	h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
	require.NoError(t, d.initialScan(h.tasksDir))
	d.runTicket(t.Context(), id)
	require.NoError(t, d.RetryTicket(id))
	d.runTicket(t.Context(), id)
	history, err := d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: id})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 2)
	retry, first := history.Attempts[0], history.Attempts[1]
	require.Equal(t, 1, first.Attempt)
	require.Equal(t, 2, retry.Attempt)
	require.Equal(t, first.ExecutionID, retry.ExecutionID)
	require.NotEqual(t, first.InvocationID, retry.InvocationID)
}

func TestPluginHooksUncertainTerminationRetainsWorkflow(t *testing.T) {
	f := newWorkflowRecoveryFixture(t)
	path := writeHookPlugin(t, t.TempDir(), "ci", `return k.plugin{name='ci', api_version=2, permissions={'exec:/test'}, hooks={
 {id='guard', event='stage_start', on_failure='warn', run=function() pcall(k.exec,{cmd={'/test'}}) end},
 {id='later', event='stage_start', run=function() end}
}}`)
	entry := config.Plugin{Package: path, Grants: []string{"exec:/test"}}
	f.h.cfg.Plugins = map[string]config.Plugin{"ci": entry}
	var pending atomic.Bool
	plugin, err := configload.LoadConfigured(t.Context(), "ci", path, entry, lua.Options{Exec: func(context.Context, lua.ExecRequest) (lua.ExecResult, error) {
		rec, err := loadExecution(f.h.cfg, f.tkt.ID)
		pending.Store(err == nil && rec.HookTermination == "pending")
		return lua.ExecResult{}, process.ErrTerminationUncertain
	}})
	require.NoError(t, err)
	stop, err := f.d.startPlugins(t.Context(), f.h.cfg, configload.Plugins{"ci": plugin})
	require.NoError(t, err)
	defer stop()
	ctx := context.WithValue(t.Context(), ordinaryReservationKey{}, &atomic.Bool{})
	ctx = context.WithValue(ctx, workflowExecutionKey{}, f.rec)
	warnings, err := f.d.runHooksWithWarnings(ctx, f.h.cfg, f.d.log, hook.Context{
		TicketID: f.tkt.ID, TicketFile: f.path, Event: config.HookStageStart, RepoPath: f.h.repoDir, Worktree: f.h.wtDir,
	})
	require.ErrorIs(t, err, process.ErrTerminationUncertain)
	require.True(t, pending.Load())
	require.True(t, ordinaryReservationRetained(ctx))
	require.Empty(t, warnings)
	require.Len(t, readLines(t, hookLogPath(f.h.cfg, f.tkt.ID)), 1)
	history, err := f.d.pluginHistory.History(pluginwire.HistoryQuery{TicketID: f.tkt.ID})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 1)
	a := history.Attempts[0]
	require.Equal(t, pluginwire.Trigger{Plugin: "ci", Kind: "hook", Callback: "ci/guard", TicketID: f.tkt.ID,
		Workflow: f.rec.Pipeline, ExecutionID: f.rec.Invocation.WorkflowExecutionID, NodeID: f.rec.TicketStage,
		InvocationID: f.rec.Invocation.ID, Attempt: 1}, a.Trigger)
	require.Equal(t, pluginwire.Resolution{Decision: pluginwire.Uncertain, Policy: "warn"}, a.Resolution)
	got := f.reconcile(t)
	require.Equal(t, ticket.StatusPaused, got.Status)
	require.Contains(t, got.LastError, "hook termination is unconfirmed")
	require.Contains(t, f.d.recoveredReservations, got.ID)
}
