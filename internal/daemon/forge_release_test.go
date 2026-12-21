package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

const forgeReleaseID = "tst-release"

type forgeRelease struct {
	*testHarness
	clock      *workflowWaitTestClock
	configPath string
	sha        string
	checks     atomic.Int32
	delay      atomic.Bool
}

func newForgeRelease(t *testing.T, loop, webhook bool, deploy http.HandlerFunc) *forgeRelease {
	t.Helper()
	h := newHarness(t)
	f := &forgeRelease{
		testHarness: h, clock: newWorkflowWaitTestClock(),
		configPath: filepath.Join(t.TempDir(), "config.yaml"),
		sha:        eventTestGit(t, h.repoDir, "rev-parse", "HEAD"),
	}
	// The approval package measures expiry from the worker's wall clock.
	f.clock.now = time.Now().UTC().Truncate(time.Second)
	ci := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/checks/"+f.sha, r.RequestURI)
		n := f.checks.Add(1)
		if webhook {
			if n <= 2 {
				fmt.Fprint(w, `{"name":"compile","status":"pending","url":"https://example.org/build/1"}`)
				return
			}
			n -= 2
		}
		if n > 1 && !loop {
			fmt.Fprint(w, `{"name":"rebuild","status":"failed","url":"https://example.org/build/2"}`)
			return
		}
		fmt.Fprint(w, `{"name":"compile","status":"passed","url":"https://example.org/build/1"}`)
	}))
	t.Cleanup(ci.Close)
	provider := httptest.NewServer(deploy)
	t.Cleanup(provider.Close)
	installForgeCI(t, h, ci.URL)
	if webhook {
		t.Setenv("FORGE_WEBHOOK_KEY", "test-signing-key")
		h.cfg.Web = config.Web{Enabled: new(true), Host: "127.0.0.1", Port: 8080}
		forge := h.cfg.Plugins["forge"]
		forge.Grants = append(forge.Grants, "events.subscribe:build")
		forge.Webhooks = map[string]config.PluginWebhook{"updates": {Subscription: "notify", SecretEnv: "FORGE_WEBHOOK_KEY", WakeMode: "checks"}}
		h.cfg.Plugins["forge"] = forge
	}
	install := func(name string) string {
		t.Helper()
		archive := filepath.Join(t.TempDir(), name+".tar")
		digest, err := packagefs.Pack(filepath.Join("../../docs/examples/plugins", name), archive)
		require.NoError(t, err)
		path, err := packagefs.Install(archive, digest, h.cfg.PluginsDir)
		require.NoError(t, err)
		return path
	}
	h.cfg.Plugins["approval"] = config.Plugin{Package: install("approval"), Grants: []string{"state.read", "state.write", "workflows.read"}}
	h.cfg.Plugins["release"] = config.Plugin{Package: install("release"), Providers: pluginwire.ProviderPolicy{HTTP: map[string]pluginwire.HTTPProvider{
		"deploy": {Origin: provider.URL, Methods: []string{http.MethodPost}},
	}}}
	checks := config.WorkflowBinding{Node: "ci", Port: "pass"}
	graph := &config.WorkflowGraph{
		Version: 2, Entry: "publish",
		Nodes: []config.WorkflowNode{
			{ID: "publish", Type: "agent", Agent: "agent1", Stage: "step1"},
			{ID: "ci", Type: "wait", Mode: "forge/checks", Inputs: []string{"delivery.commit"}, Timeout: config.Duration{Duration: time.Hour}},
			{ID: "approve", Type: "wait", Mode: "approval/approve", Timeout: config.Duration{Duration: time.Hour},
				Bindings: map[string]config.WorkflowBinding{"checks": checks}},
			{ID: "deploy", Type: "action", Mode: "release/deploy", Timeout: config.Duration{Duration: time.Minute},
				Bindings: map[string]config.WorkflowBinding{"checks": checks, "approval": {Node: "approve", Port: "approved"}}},
			{ID: "review", Type: "end", Status: "human_review"},
			{ID: "stop", Type: "end", Status: "paused"},
		},
		Edges: []config.WorkflowEdge{
			conditionTestEdge("publish", "complete", "ci"), conditionTestEdge("publish", "failed", "stop"),
			conditionTestEdge("ci", "pass", "approve"), conditionTestEdge("ci", "fail", "stop"), conditionTestEdge("ci", "timeout", "stop"),
			conditionTestEdge("approve", "timeout", "stop"), conditionTestEdge("deploy", "done", "review"),
		},
	}
	if loop {
		graph.Nodes = append(graph.Nodes, config.WorkflowNode{ID: "again", Type: "loop", Max: 1})
		graph.Edges = append(graph.Edges, conditionTestEdge("approve", "approved", "again"),
			conditionTestEdge("again", "repeat", "publish"), conditionTestEdge("again", "exhausted", "deploy"))
	} else {
		graph.Edges = append(graph.Edges, conditionTestEdge("approve", "approved", "deploy"))
	}
	h.cfg.Pipelines["release"] = config.PipelineDefinition{Graph: graph}
	f.saveConfig()
	h.writeTicket(forgeReleaseID+".md", h.taskMD(forgeReleaseID, "todo", "release"))
	return f
}

func (f *forgeRelease) saveConfig() {
	f.t.Helper()
	data, err := yaml.Marshal(f.cfg)
	require.NoError(f.t, err)
	require.NoError(f.t, os.WriteFile(f.configPath, data, 0o600))
}

func (f *forgeRelease) start(holdDispatch bool) (*Daemon, func()) {
	t := f.t
	t.Helper()
	cfg, plugins, err := (configload.Loader{}).LoadPlugins(t.Context(), f.configPath)
	require.NoError(t, err)
	cfg.Web.Port = 0
	d := f.newDaemon(cfg, WithLoadedPlugins(plugins), WithWorkflowWaitClock(f.clock), WithRunner(func(_ context.Context, p RunnerParams) (process.Result, error) {
		report := session.Result{Outcome: "complete", Summary: "Published", Outputs: &runoutput.Outputs{Commit: runoutput.Commit{SHA: f.sha, Subject: "Published"}}}
		if p.Env["KONTORA_STAGE"] == "step2" {
			report = session.Result{Outcome: "complete", Summary: "Ready"}
			if f.delay.Swap(false) {
				report = session.Result{Outcome: "waiting", Summary: "Hold deployment", NextStep: "Resume deployment",
					Wait: &session.WaitRequest{Kind: "timer", Until: f.clock.Now().Add(time.Minute)}}
			}
		}
		return workflowWaitTestResult(f.clock, 0), publishWorkflowWaitTestResult(p, report)
	}))
	if holdDispatch {
		// Other work holds every slot. The approval probe can still save the decision before deployment starts.
		d.sem.used = d.sem.limit
	}
	return d, runDaemon(t, d)
}

func (f *forgeRelease) awaitApproval(d *Daemon, previous string) *ticket.Ticket {
	t := f.t
	t.Helper()
	parked := awaitWorkflowWaitTestTicket(t, f.testHarness, forgeReleaseID, func(tkt *ticket.Ticket) bool {
		w := workflowWait(tkt)
		return w != nil && w.NodeID == "approve" && w.ID != previous && w.PollCount > 0
	})
	require.Empty(t, parked.GraphState.Wait.ProbeError)
	require.Contains(t, parked.GraphState.Wait.ProbeSummary, f.sha)
	require.False(t, parked.GraphState.Wait.Disarmed, parked.LastError)
	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.workflowPluginPolls[parked.ID] == nil && !workflowControlPending(d.config(), parked.ID)
	}, 5*time.Second, 10*time.Millisecond)
	return parked
}

func (f *forgeRelease) command(d *Daemon, command, id string) pluginwire.CommandRequest {
	f.t.Helper()
	catalog, err := d.PluginCatalog(f.t.Context(), forgeReleaseID)
	require.NoError(f.t, err)
	return pluginwire.CommandRequest{Board: catalog.Board, Source: "primary", Ticket: forgeReleaseID,
		Revision: catalog.Revision, TargetRevision: catalog.TargetRevision, RequestID: id, Command: command}
}

func (f *forgeRelease) approvalRequest(d *Daemon, id, waitID, commit string) pluginwire.CommandRequest {
	f.t.Helper()
	req := f.command(d, "approval/approve-release", id)
	req.Args = json.RawMessage(fmt.Sprintf(`{"wait_id":%q,"commit":%q}`, waitID, commit))
	req.Confirmed = true
	return req
}

func (f *forgeRelease) requireRefused(d *Daemon, req pluginwire.CommandRequest) {
	t := f.t
	t.Helper()
	stale, err := d.RunPlugin(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, "failed", stale.Status)
	require.NotNil(t, stale.Error)
	require.Equal(t, "refused", stale.Error.Code)
}

func (f *forgeRelease) notify(d *Daemon, key, status string, want int) string {
	t := f.t
	t.Helper()
	body := fmt.Sprintf(`{"commit":%q,"status":%q}`, f.sha, status)
	require.NotNil(t, d.webAddr.Load())
	return postPluginWebhook(t, *d.webAddr.Load(), "forge/updates", key, "build-42", body, want)
}

func pruneForgeDelivery(t *testing.T, journal *event.Journal, id string) {
	t.Helper()
	// The daemon has stopped. Complete enough unrelated observations to evict the webhook row.
	for i := range 130 {
		row := event.Delivery{Subscription: "other/log", Identity: "logger",
			Event: event.Event{ID: fmt.Sprintf("other-%d", i), At: time.Now(), Kind: event.TicketCreated}}
		require.NoError(t, journal.Record([]event.Delivery{row}))
		item, ok, err := journal.Claim(time.Now())
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, row.Subscription, item.Subscription)
		require.NoError(t, journal.Finish(item, time.Now(), event.Outcome{}))
	}
	rows, err := journal.Snapshot()
	require.NoError(t, err)
	for _, row := range rows {
		require.NotEqual(t, id, row.Event.ID)
	}
}

func TestForgeRelease(t *testing.T) {
	for _, tc := range []struct {
		name      string
		interrupt bool
		webhook   bool
	}{
		{name: "failed refresh"},
		{name: "duplicate webhook", webhook: true},
		{name: "lost acknowledgement", interrupt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests int
			deployments := make(map[string]string)
			accepted := make(chan struct{})
			f := newForgeRelease(t, false, tc.webhook, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/deploy", r.RequestURI)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				key := r.Header.Get("Idempotency-Key")
				mu.Lock()
				requests++
				first := requests == 1
				if original, ok := deployments[key]; ok {
					assert.JSONEq(t, original, string(body))
				} else {
					deployments[key] = string(body)
				}
				mu.Unlock()
				if first && tc.interrupt {
					close(accepted)
					<-r.Context().Done()
					return
				}
				fmt.Fprint(w, `{"status":"deployed"}`)
			})

			d, stop := f.start(false)
			if tc.webhook {
				pending := func(count int) *ticket.WorkflowWait {
					t.Helper()
					tkt := awaitWorkflowWaitTestTicket(t, f.testHarness, forgeReleaseID, func(tkt *ticket.Ticket) bool {
						w := workflowWait(tkt)
						return w != nil && w.NodeID == "ci" && w.PollCount == count
					})
					require.Contains(t, tkt.GraphState.Wait.ProbeSummary, "pending")
					return tkt.GraphState.Wait
				}
				ci := pending(1)
				f.notify(d, "wrong-key", "passed", http.StatusUnauthorized)
				f.notify(d, "test-signing-key", "unknown", http.StatusBadRequest)
				rows, err := d.PluginDeliveries(t.Context())
				require.NoError(t, err)
				require.Empty(t, rows)
				f.clock.Advance(10 * time.Second)
				id := f.notify(d, "test-signing-key", "passed", http.StatusAccepted)
				require.Equal(t, ci.ID, pending(2).ID)
				require.True(t, f.clock.Now().Before(ci.NextPoll))
				stop()
				pruneForgeDelivery(t, d.pluginJournal, id)
				d, stop = f.start(false)
				require.Equal(t, id, f.notify(d, "test-signing-key", "passed", http.StatusAccepted))
				f.notify(d, "test-signing-key", "failed", http.StatusConflict)
				rows, err = d.PluginDeliveries(t.Context())
				require.NoError(t, err)
				for _, row := range rows {
					require.Equal(t, "other/log", row.Subscription)
				}
				f.clock.Advance(ci.Poll)
			}
			parked := f.awaitApproval(d, "")
			stop()
			wait := parked.GraphState.Wait
			checks := wait.FrozenBindings["checks"]
			require.JSONEq(t, fmt.Sprintf(`{"commit":%q,"check":"compile","url":"https://example.org/build/1"}`, f.sha), checks.Data)
			require.Len(t, parked.GraphState.WaitHistory, 1)
			require.Equal(t, parked.GraphState.WaitHistory[0].ID, checks.WaitID)
			mustGit(t, wait.Worktree, "commit", "--allow-empty", "-m", "Advance checkout")
			head := eventTestGit(t, wait.Worktree, "rev-parse", "HEAD")
			require.NotEqual(t, f.sha, head)

			d, stop = f.start(false)
			f.requireRefused(d, f.approvalRequest(d, "wrong-commit", wait.ID, head))
			decision, err := d.RunPlugin(t.Context(), f.approvalRequest(d, "approve", wait.ID, f.sha))
			require.NoError(t, err)
			require.Equal(t, "complete", decision.Status, "%v", decision.Error)
			var recorded struct {
				Commit  string `json:"commit"`
				WaitID  string `json:"wait_id"`
				Expires int64  `json:"expires"`
			}
			require.NoError(t, json.Unmarshal(decision.Result, &recorded))
			require.Equal(t, f.sha, recorded.Commit)
			require.Equal(t, wait.ID, recorded.WaitID)
			require.Greater(t, recorded.Expires, wait.NextPoll.Unix())
			stop()

			f.clock.Advance(wait.Poll)
			d, stop = f.start(true)
			ready := awaitWorkflowWaitTestTicket(t, f.testHarness, parked.ID, func(tkt *ticket.Ticket) bool {
				return tkt.Stage == "deploy" && tkt.Status == ticket.StatusTodo
			})
			state := ready.GraphState
			approval := state.FrozenBindings["approval"]
			require.Equal(t, wait.ID, approval.WaitID)
			require.JSONEq(t, string(decision.Result), approval.Data)
			require.Equal(t, checks, state.FrozenBindings["checks"])
			require.Len(t, state.Transitions, 3)
			require.Equal(t, &checks, state.Transitions[1].PluginResult)
			require.Equal(t, &approval, state.Transitions[2].PluginResult)
			refreshed, err := d.RunPlugin(t.Context(), f.command(d, "forge/refresh", "refresh"))
			require.NoError(t, err)
			require.Equal(t, "complete", refreshed.Status, "%v", refreshed.Error)
			require.JSONEq(t, fmt.Sprintf(`{"summary":"rebuild failed %s"}`, f.sha), string(refreshed.Result))
			stop()

			operation := state.ExecutionID + ":" + state.VisitID
			want := fmt.Sprintf(`{"commit":%q,"checks":%s,"approval":%s,"operation":%q}`, f.sha, checks.Data, decision.Result, operation)
			attempts := 1
			_, stop = f.start(false)
			if tc.interrupt {
				select {
				case <-accepted:
				case <-time.After(10 * time.Second):
					t.Fatal("the provider never received the deployment")
				}
				stop()
				interrupted := f.readTask(ready.ID + ".md")
				require.True(t, interrupted.IsRunning())
				d, stop = f.start(true)
				require.NoError(t, d.PauseTicket(ready.ID))
				inspection, err := d.GetTicketDetail(ready.ID)
				require.NoError(t, err)
				require.Equal(t, "deploy", inspection.Stage)
				require.Len(t, inspection.History, 2)
				require.Equal(t, interrupted.InvocationID, inspection.History[1].InvocationID)
				require.Equal(t, "failed", inspection.History[1].RunOutcome)
				require.NotNil(t, inspection.GraphExecution)
				require.Equal(t, operation, inspection.GraphExecution.ExecutionID+":"+inspection.GraphExecution.VisitID)
				mu.Lock()
				prior := deployments[operation]
				mu.Unlock()
				require.JSONEq(t, want, prior)
				stop()
				d, stop = f.start(false)
				require.NoError(t, d.RetryTicket(ready.ID))
				attempts++
			}
			finished := f.waitForStatus(ready.ID+".md", ticket.StatusHumanReview, 10*time.Second)
			stop()
			require.Len(t, finished.History, 1+attempts)
			last := finished.History[attempts]
			if tc.interrupt {
				require.NotEqual(t, finished.History[1].InvocationID, last.InvocationID)
			}
			require.Equal(t, "deploy", last.Stage)
			require.Equal(t, state.VisitID, last.NodeVisitID)
			require.Equal(t, ticket.RunOutcomeComplete, last.RunOutcome)
			if tc.webhook {
				require.EqualValues(t, 4, f.checks.Load())
			} else {
				require.EqualValues(t, 2, f.checks.Load())
			}
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, attempts, requests)
			require.Len(t, deployments, 1)
			require.JSONEq(t, want, deployments[operation])
		})
	}
}

func TestForgeReleaseWithoutApproval(t *testing.T) {
	for _, tc := range []struct {
		name string
		loop bool
	}{
		{name: "override"},
		{name: "loop", loop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newForgeRelease(t, tc.loop, false, func(http.ResponseWriter, *http.Request) {
				t.Error("the provider received a deployment without approval")
			})
			d, stop := f.start(false)
			first := f.awaitApproval(d, "")
			if !tc.loop {
				require.NoError(t, d.PauseTicket(first.ID))
				err := d.SetStage(first.ID, "deploy")
				require.ErrorIs(t, err, web.ErrInvalidState)
				require.ErrorContains(t, err, "binding")
				stop()
				require.Equal(t, "approve", f.readTask(first.ID+".md").Stage)
				return
			}

			wait := first.GraphState.Wait
			req := f.approvalRequest(d, "approve", wait.ID, f.sha)
			approved, err := d.RunPlugin(t.Context(), req)
			require.NoError(t, err)
			require.Equal(t, "complete", approved.Status, "%v", approved.Error)
			f.clock.Advance(wait.Poll)
			second := f.awaitApproval(d, wait.ID)
			require.Equal(t, 1, second.GraphState.LoopCounts["again"])
			req.RequestID = "stale-confirmation"
			_, err = d.RunPlugin(t.Context(), req)
			require.Equal(t, commandConflict(), err)
			f.requireRefused(d, f.approvalRequest(d, "stale-wait", wait.ID, f.sha))
			stop()

			d, stop = f.start(false)
			manual := eventHumanRequest(&resultFixture{tkt: second})
			manual.Port = "approved"
			_, err = d.WorkflowRelease(second.ID, manual)
			require.NoError(t, err)
			stop()
			d, stop = f.start(false)
			paused := f.readTask(second.ID + ".md")
			require.Equal(t, ticket.StatusPaused, paused.Status)
			require.Equal(t, "deploy", paused.Stage)
			require.Contains(t, paused.LastError, "approval")
			require.Len(t, paused.History, 2, "only the two publish runs should have started")
			require.Empty(t, paused.GraphState.FrozenBindings)
			require.Len(t, paused.GraphState.Transitions, 8)
			original := paused.GraphState.Transitions[2].PluginResult
			require.NotNil(t, original)
			require.Equal(t, wait.ID, original.WaitID)
			require.JSONEq(t, string(approved.Result), original.Data)
			latest := paused.GraphState.PluginResults["approve"]
			require.Equal(t, &latest, paused.GraphState.Transitions[6].PluginResult)
			require.Equal(t, second.GraphState.Wait.ID, latest.WaitID)
			require.Empty(t, latest.Data)
			require.ErrorContains(t, d.RetryTicket(second.ID), "approval")
			stop()
		})
	}
}
