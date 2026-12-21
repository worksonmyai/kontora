package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestWorkflowControlWaitUnderSaturation(t *testing.T) {
	h := newHarness(t)
	h.cfg.Pipelines["control"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "approval", Nodes: []config.WorkflowNode{{ID: "approval", Type: "wait", Mode: "human"}, {ID: "done", Type: "end", Status: "done"}}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "approval", Port: "released"}, To: "done"}}}}
	d := h.newDaemon(h.cfg, WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
		t.Error("control wait launched a runner")
		return process.Result{}, nil
	}))
	d.sem.used = d.sem.limit
	h.writeTicket("tst-control.md", h.taskMD("tst-control", "todo", "control"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() { cancel(); require.NoError(t, <-done) })
	parked := h.waitForStatus("tst-control.md", ticket.StatusPaused, 5*time.Second)
	require.NotNil(t, parked.GraphState.Wait)
	require.Equal(t, "human", parked.GraphState.Wait.Kind)
	require.Zero(t, parked.GraphState.Visit)
	require.Empty(t, parked.History)
	d.mu.Lock()
	require.Equal(t, d.sem.limit, d.sem.used)
	d.mu.Unlock()
}

func TestWorkflowControlPickupLogging(t *testing.T) {
	for _, tc := range []struct {
		name       string
		entry      string
		badCursor  bool
		readOnly   bool
		wantStatus ticket.Status
		admitted   bool
	}{
		{name: "wait", entry: "approval", wantStatus: ticket.StatusPaused, admitted: true},
		{name: "end", entry: "done", wantStatus: ticket.StatusDone, admitted: true},
		{name: "rejected cursor", entry: "approval", badCursor: true, wantStatus: ticket.StatusPaused},
		{name: "save failed", entry: "approval", readOnly: true, wantStatus: ticket.StatusTodo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.readOnly && os.Geteuid() == 0 {
				t.Skip("root can write read-only tickets")
			}
			h := newHarness(t)
			graph := &config.WorkflowGraph{Version: 2, Entry: tc.entry, Nodes: []config.WorkflowNode{
				{ID: "approval", Type: "wait", Mode: "human"},
				{ID: "done", Type: "end", Status: "done"},
			}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "approval", Port: "released"}, To: "done"}}}
			if tc.entry == "done" {
				graph.Nodes, graph.Edges = graph.Nodes[1:], nil
			}
			h.cfg.Pipelines["control"] = config.PipelineDefinition{Graph: graph}
			const id = "tst-control"
			const filename = id + ".md"
			path := h.writeTicket(filename, h.taskMD(id, "todo", "control"))
			if tc.badCursor {
				before := h.readTask(filename)
				fingerprint, err := workflowFingerprint(h.cfg, before, graph)
				require.NoError(t, err)
				require.NoError(t, before.SetField("graph_state", &ticket.GraphState{
					Version: 2, ExecutionID: "exec", DefinitionFingerprint: fingerprint, Revision: 1,
				}))
				require.NoError(t, before.SetField("stage", "missing"))
				data, err := before.Marshal()
				require.NoError(t, err)
				h.writeTicket(filename, string(data))
			}
			if tc.readOnly {
				require.NoError(t, os.Chmod(path, 0444))
			}
			var logs bytes.Buffer
			pickupLogged := make(chan struct{}, 1)
			logger := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
				line := string(p)
				if strings.Contains(line, "ticket="+id) && (strings.Contains(line, "picked up without a runner") || strings.Contains(line, "pickup refused")) {
					select {
					case pickupLogged <- struct{}{}:
					default:
					}
				}
				return logs.Write(p)
			}), nil))
			d := h.newDaemon(h.cfg, WithLogger(logger), WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				t.Error("control pickup launched a runner")
				return process.Result{}, nil
			}))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- d.Run(ctx) }()
			stop := sync.OnceFunc(func() { cancel(); require.NoError(t, <-done) })
			defer stop()
			select {
			case <-pickupLogged:
				stop()
			case <-time.After(5 * time.Second):
				stop()
				t.Fatalf("no pickup outcome logged:\n%s", logs.String())
			}

			saved := h.readTask(filename)
			require.Equal(t, tc.wantStatus, saved.Status)
			require.Empty(t, saved.History)
			if tc.admitted {
				require.Equal(t, tc.entry, saved.Stage)
				if tc.entry == "approval" {
					require.NotNil(t, saved.GraphState.Wait)
					require.Equal(t, "pending", saved.GraphState.Wait.Phase)
				}
				require.NotContains(t, logs.String(), "pickup refused")
				require.Contains(t, logs.String(), "picked up without a runner")
			} else {
				require.Contains(t, logs.String(), "pickup refused")
				require.NotContains(t, logs.String(), "picked up without a runner")
				if tc.badCursor {
					require.Equal(t, "unknown graph cursor", saved.LastError)
				} else {
					require.Nil(t, saved.GraphState)
				}
			}
		})
	}
}

func TestWorkflowReleasedContinuationControls(t *testing.T) {
	f := workflowEventFixture(t, "human", false)
	_, err := f.d.WorkflowRelease(f.tkt.ID, eventHumanRequest(f))
	require.NoError(t, err)
	ready := f.h.readTask("tst-release.md")
	require.True(t, ready.HasWorkflowWaitAuthority())
	require.Nil(t, ready.GraphState.Wait)
	require.Error(t, f.d.DeleteTicket(ready.ID))
	require.Error(t, f.d.MoveTicket(ready.ID, "done"))
	require.NoError(t, f.d.PauseTicket(ready.ID))
	paused := f.h.readTask("tst-release.md")
	require.Equal(t, ticket.StatusPaused, paused.Status)
	require.True(t, paused.GraphState.Continuation)
	require.NoError(t, f.d.RetryTicket(ready.ID))
	require.Equal(t, ticket.StatusTodo, f.h.readTask("tst-release.md").Status)
	require.NoError(t, f.d.MoveTicket(ready.ID, "cancelled"))
	require.False(t, f.h.readTask("tst-release.md").HasWorkflowWaitAuthority())
}

func TestWorkflowGraphStageWaitConflicts(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"armed wait", "pause the workflow wait"},
		{"active probe", "wait for execution"},
		{"unconfirmed launch", "previous ticket launch is not confirmed stopped"},
		{"active review", "wait for execution and review to stop"},
		{"probe journal", "has not stopped or retired"},
		{"condition journal", "condition is unresolved"},
		{"invocation journal", "invocation or condition is unresolved"},
		{"control journal", "control journal is present"},
		{"accepted release", "accepted release receipt"},
		{"foreign claim", "owned by another instance"},
		{"fingerprint", "definition changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := workflowEventFixture(t, "human", false)
			if tc.name != "armed wait" {
				require.NoError(t, f.d.PauseTicket(f.tkt.ID))
				f.tkt = f.h.readTask("tst-release.md")
			}
			var journal string
			switch tc.name {
			case "active probe":
				f.d.workflowProbes[f.tkt.ID] = &workflowProbe{}
			case "unconfirmed launch":
				f.d.journalRunner = true
				launches, err := f.d.ticketLaunchJournal()
				require.NoError(t, err)
				require.NoError(t, launches.Replace(nil, launchjournal.Record{TicketID: f.tkt.ID,
					Instance: f.d.instanceName, Generation: "unfinished-launch", State: launchjournal.Intent}))
			case "active review":
				f.d.plannotator[f.tkt.ID] = func() { t.Error("override cancelled the review") }
			case "probe journal":
				journal = workflowProbePath(f.h.cfg, f.tkt.ID)
			case "condition journal":
				journal = workflowConditionPath(f.h.cfg, f.tkt.ID)
			case "invocation journal":
				journal = executionPath(f.h.cfg, f.tkt.ID)
			case "control journal":
				journal = workflowControlPath(f.h.cfg, f.tkt.ID)
			case "accepted release":
				// Record the release receipt without saving the resulting ticket transition.
				armed := f.tkt.Clone()
				armed.GraphState.Wait.Disarmed = false
				path, event := manualReleaseEvent(t, f.d, armed, f.path, eventHumanRequest(f))
				require.NoError(t, saveWorkflowEvent(path, event))
			case "foreign claim":
				require.NoError(t, f.tkt.SetField("claimed_by", "other-instance"))
				f.write(t)
			case "fingerprint":
				state := f.tkt.GraphState.Clone()
				state.DefinitionFingerprint = "changed"
				require.NoError(t, f.tkt.SetField("graph_state", state))
				f.write(t)
			}
			if journal != "" {
				require.NoError(t, os.MkdirAll(filepath.Dir(journal), 0700))
				require.NoError(t, os.WriteFile(journal, []byte("{}"), 0600))
			}
			before, err := os.ReadFile(f.path)
			require.NoError(t, err)
			require.ErrorContains(t, f.d.SetStage(f.tkt.ID, "work"), tc.want)
			after, err := os.ReadFile(f.path)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Empty(t, f.d.queued)
		})
	}
}

func TestWorkflowGraphStageRetiresWait(t *testing.T) {
	for _, released := range []bool{false, true} {
		t.Run(fmt.Sprintf("released=%t", released), func(t *testing.T) {
			f := workflowEventFixture(t, "human", false)
			old := f.tkt.Clone()
			req := eventHumanRequest(f)
			var receipt *ticket.WorkflowReceipt
			if released {
				var err error
				receipt, err = f.d.WorkflowRelease(old.ID, req)
				require.NoError(t, err)
				require.True(t, f.h.readTask("tst-release.md").HasWorkflowWaitAuthority())
				f.d.reconcileControlTransitions()
				require.ErrorContains(t, f.d.SetStage(old.ID, "work"), "pause the workflow continuation")
				// Reselecting work is a no-op. Skip changes nodes and tests whether
				// the override retires the continuation.
			}
			require.NoError(t, f.d.PauseTicket(old.ID))
			lateRelease := make(chan error, 1)
			go func() {
				_, err := f.d.WorkflowRelease(old.ID, req)
				lateRelease <- err
			}()
			if released {
				require.NoError(t, f.d.SkipStage(old.ID))
				require.NoError(t, <-lateRelease, "accepted request returns its old receipt")
			} else {
				require.NoError(t, f.d.SetStage(old.ID, "work"))
				require.ErrorIs(t, <-lateRelease, web.ErrInvalidState)
			}
			got := f.h.readTask("tst-release.md")
			require.False(t, got.HasWorkflowWaitAuthority())
			require.Nil(t, got.GraphState.Wake)
			require.Nil(t, got.GraphState.Wait)
			require.Len(t, got.GraphState.WaitHistory, 1)
			require.Equal(t, old.GraphState.Wait.ID, got.GraphState.WaitHistory[0].ID)
			require.Equal(t, receipt, got.GraphState.WaitHistory[0].Receipt)
			_, err := f.d.patchWorkflowWait(old, f.path, func(*ticket.Ticket) error {
				t.Error("old wait snapshot was allowed to write")
				return nil
			})
			require.ErrorIs(t, err, errExecutionChanged)
			require.Equal(t, got.GraphState, f.h.readTask("tst-release.md").GraphState)
		})
	}
}

func TestWorkflowControlTimeoutFrozenRecovery(t *testing.T) {
	h := newHarness(t)
	h.cfg.Pipelines["control"] = config.PipelineDefinition{Graph: &config.WorkflowGraph{Version: 2, Entry: "approval", Nodes: []config.WorkflowNode{{ID: "approval", Type: "wait", Mode: "human", Timeout: config.Duration{Duration: time.Hour}}, {ID: "done", Type: "end", Status: "done"}}, Edges: []config.WorkflowEdge{{From: config.WorkflowPort{Node: "approval", Port: "released"}, To: "done"}, {From: config.WorkflowPort{Node: "approval", Port: "timeout"}, To: "done"}}}}
	clock := newWorkflowWaitTestClock()
	first := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
	path := h.writeTicket("tst-control.md", h.taskMD("tst-control", "todo", "control"))
	first.installTicketLocked("tst-control", newTicketState(h.readTask("tst-control.md"), path))
	first.runTicket(context.Background(), "tst-control")
	require.Equal(t, ticket.StatusPaused, h.readTask("tst-control.md").Status)
	require.NoError(t, os.Chmod(path, 0444))
	t.Cleanup(func() { require.NoError(t, os.Chmod(path, 0644)) })
	clock.Advance(time.Hour)
	first.reconcileWorkflowWaits(context.Background())
	data, err := os.ReadFile(workflowControlPath(h.cfg, "tst-control"))
	require.NoError(t, err)
	var journal workflowControlTransition
	require.NoError(t, json.Unmarshal(data, &journal))
	journal.Path = journalTicketAlias(t, path)
	data, err = json.Marshal(journal)
	require.NoError(t, err)
	require.NoError(t, atomicWriteFile(workflowControlPath(h.cfg, "tst-control"), data, 0600))
	require.Equal(t, ticket.StatusDone, journal.Status)
	require.NotNil(t, journal.CompletedAt)
	require.Equal(t, ticket.StatusPaused, h.readTask("tst-control.md").Status)
	require.NoError(t, os.Chmod(path, 0644))
	clock.Advance(time.Hour)
	second := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
	require.NoError(t, second.initialScan(h.tasksDir))
	second.reconcileControlTransitions()
	got := h.readTask("tst-control.md")
	require.Equal(t, ticket.StatusDone, got.Status)
	require.Equal(t, journal.CompletedAt, got.CompletedAt)
	require.Equal(t, journal.After, got.GraphState)
	require.Empty(t, got.History)
	require.NoFileExists(t, workflowControlPath(h.cfg, got.ID))
}

func TestWorkflowReleaseRejectsCompetingAcceptedReceipt(t *testing.T) {
	f := workflowEventFixture(t, "human", false)
	req := eventHumanRequest(f)
	receipt := &ticket.WorkflowReceipt{ID: workflowEventKey("human", req.RequestID), RequestID: req.RequestID, Reason: req.Reason, AcceptedAt: time.Now().UTC()}
	application, err := f.d.releaseApplication(f.tkt, f.path, receipt, "released")
	require.NoError(t, err)
	event := &workflowEvent{Version: 1, Kind: "human", Human: &req, TicketID: f.tkt.ID, Receipt: receipt, Applications: []*workflowEventApplication{application}}
	require.NoError(t, saveWorkflowEvent(f.d.workflowEventPath("human", req.RequestID), event))
	competing := req
	competing.RequestID = "different-request"
	_, err = f.d.WorkflowRelease(f.tkt.ID, competing)
	require.Error(t, err)
	got, err := f.d.WorkflowRelease(f.tkt.ID, req)
	require.NoError(t, err)
	require.Equal(t, receipt, got)
	require.Len(t, f.h.readTask("tst-release.md").GraphState.Transitions, 1)
}

func TestWorkflowWaitForeignClaim(t *testing.T) {
	for _, kind := range []string{"timer", "check"} {
		t.Run(kind, func(t *testing.T) {
			h, owner, clock, path := newWorkflowWaitTestFixture(t, kind)
			before := h.readTask("tst-wait.md")
			require.Equal(t, owner.instanceName, before.ClaimedBy)
			cfg := *h.cfg
			cfg.InstanceName = "peer"
			cfg.AutoPickUp = new(kind == "check")
			peer := h.newDaemon(&cfg, WithWorkflowWaitClock(clock))
			require.NoError(t, peer.initialScan(h.tasksDir))
			if kind == "timer" {
				clock.Advance(time.Hour)
			}

			checkout := before.GraphState.Wait.Worktree
			require.NoError(t, os.Rename(checkout, checkout+"-missing"))
			next := peer.reconcileWorkflowWaits(t.Context())
			require.Equal(t, before, h.readTask("tst-wait.md"))
			require.Equal(t, clock.Now().Add(time.Minute), next)
			peer.workflowWaitRetries = map[workflowWaitKey]time.Time{currentWorkflowWaitKey(before): clock.Now().Add(time.Second)}
			require.Equal(t, time.Minute, peer.nextWorkflowWait(clock.Now()))
			clock.Advance(time.Second)

			// The watcher has not seen the new claim yet. The pause must check the file again.
			require.NoError(t, peer.tickets[before.ID].ticket.SetField("claimed_by", peer.instanceName))
			peer.reconcileWorkflowWaits(t.Context())
			require.Equal(t, before, h.readTask("tst-wait.md"))
			require.NoError(t, os.Rename(checkout+"-missing", checkout))
			peer.tickets[before.ID] = newTicketState(before.Clone(), path)
			peer.reconcileWorkflowWaits(t.Context())
			require.Empty(t, peer.workflowProbeJobs)
			require.Empty(t, peer.queuedIDs())

			owner.reconcileWorkflowWaits(t.Context())
			if kind == "check" {
				require.Len(t, owner.workflowProbeJobs, 1)
				owner.runner = func(context.Context, RunnerParams) (process.Result, error) {
					return workflowWaitTestResult(clock, 0), nil
				}
				require.True(t, owner.runWorkflowProbe(t.Context(), owner.workflowProbeJobs[0]))
			}
			ready := h.readTask("tst-wait.md")
			require.True(t, ready.GraphState.Continuation)
			require.Equal(t, before.GraphState.Wait.ID, ready.GraphState.Wake.WaitID)
			require.Equal(t, owner.instanceName, ready.ClaimedBy)
			peer.handleFileChanged(path)
			peer.reconcileWorkflowWaits(t.Context())
			require.Empty(t, peer.queuedIDs())

			// Simulate a queued continuation whose new claim has not reached the watcher yet.
			require.NoError(t, peer.tickets[ready.ID].ticket.SetField("claimed_by", peer.instanceName))
			_, cancel, _, _, _, err := peer.claimExecution(t.Context(), peer.config(), ready.ID, peer.ticketLog(ready.ID))
			if cancel != nil {
				cancel()
			}
			require.ErrorIs(t, err, errExecutionChanged)
			require.Equal(t, ready, h.readTask("tst-wait.md"))
		})
	}
}

func TestWorkflowWaitUnclaimedTimer(t *testing.T) {
	h, _, clock, path := newWorkflowWaitTestFixture(t, "timer")
	before := h.readTask("tst-wait.md")
	require.NoError(t, before.DeleteField("claimed_by"))
	saveWorkflowWaitTestTicket(t, path, before)
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
	require.NoError(t, d.initialScan(h.tasksDir))
	clock.Advance(time.Hour)
	d.reconcileWorkflowWaits(t.Context())
	ready := h.readTask("tst-wait.md")
	require.True(t, ready.GraphState.Continuation)
	require.Equal(t, "timer", ready.GraphState.Wake.Reason)
	require.Empty(t, ready.ClaimedBy)
}

func TestWorkflowWaitProbeRecoveryForeignClaim(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped=%t", stopped), func(t *testing.T) {
			h, owner, clock, path := newWorkflowWaitTestFixture(t, "check")
			_, journal := saveLaunchedWorkflowProbeFixture(t, owner, h.readTask("tst-wait.md"), path)
			if stopped {
				journal.Phase = "stopped"
				journal.Result = &workflowProbeResult{Stopped: true, CompletedAt: clock.Now(), Output: "ready"}
				require.NoError(t, saveWorkflowProbe(h.cfg, journal))
			}
			before := h.readTask("tst-wait.md")
			saved := readWorkflowWaitTestProbeJournal(t, h)
			cfg := *h.cfg
			cfg.InstanceName = "peer"
			peer := h.newDaemon(&cfg, WithWorkflowWaitClock(clock))
			require.NoError(t, peer.initialScan(h.tasksDir))
			cached := peer.tickets[before.ID].ticket
			require.NoError(t, cached.SetField("claimed_by", peer.instanceName))
			peer.recoverWorkflowProbes()
			require.Equal(t, before, h.readTask("tst-wait.md"))
			require.Equal(t, saved, readWorkflowWaitTestProbeJournal(t, h))
			require.Zero(t, peer.sem.used)
			peer.pauseWorkflowProbeRecovery(cached, path, "failed to save probe result")
			require.Equal(t, before, h.readTask("tst-wait.md"))

			owner.recoverWorkflowProbes()
			got := h.readTask("tst-wait.md")
			require.Equal(t, owner.instanceName, got.ClaimedBy)
			if stopped {
				require.True(t, got.GraphState.Continuation)
				require.Equal(t, journal.Result.Output, got.GraphState.Wait.Output)
				require.NoFileExists(t, workflowProbePath(h.cfg, before.ID))
			} else {
				require.Equal(t, "recovery_required", got.GraphState.Wait.Phase)
				require.Equal(t, 1, owner.sem.used)
			}
		})
	}
}

func TestWorkflowWaitProbeClaimChangesDuringRecovery(t *testing.T) {
	h, d, clock, path := newWorkflowWaitTestFixture(t, "check")
	_, journal := saveLaunchedWorkflowProbeFixture(t, d, h.readTask("tst-wait.md"), path)
	journal.Phase = "stopped"
	journal.Result = &workflowProbeResult{Stopped: true, CompletedAt: clock.Now()}
	require.NoError(t, saveWorkflowProbe(h.cfg, journal))
	saved := readWorkflowWaitTestProbeJournal(t, h)
	claimed := h.readTask("tst-wait.md")
	require.NoError(t, claimed.SetField("claimed_by", "new-owner"))
	saveWorkflowWaitTestTicket(t, path+".claimed", claimed)

	claimOnNextGit(t, path)
	d.recoverWorkflowProbes()
	got := h.readTask("tst-wait.md")
	require.Equal(t, claimed.ClaimedBy, got.ClaimedBy)
	require.Equal(t, claimed.GraphState, got.GraphState)
	require.Equal(t, saved, readWorkflowWaitTestProbeJournal(t, h))
	require.Zero(t, d.sem.used)

	require.NoError(t, claimed.SetField("claimed_by", d.instanceName))
	saveWorkflowWaitTestTicket(t, path, claimed)
	d.handleFileChanged(path)
	d.reconcileWorkflowWaits(t.Context())
	require.True(t, h.readTask("tst-wait.md").GraphState.Continuation)
	require.NoFileExists(t, workflowProbePath(h.cfg, claimed.ID))
}

func claimOnNextGit(t *testing.T, path string) {
	t.Helper()
	git, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\nif [ -f %q ]; then mv %q %q; fi\nexec %q \"$@\"\n", path+".claimed", path+".claimed", path, git)
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestWorkflowWaitClaimChangesDuringGit(t *testing.T) {
	t.Run("probe", func(t *testing.T) {
		h, d, _, path := newWorkflowWaitTestFixture(t, "check")
		before := h.readTask("tst-wait.md")
		claimed := before.Clone()
		require.NoError(t, claimed.SetField("claimed_by", "new-owner"))
		saveWorkflowWaitTestTicket(t, path+".claimed", claimed)
		claimOnNextGit(t, path)
		d.runner = func(context.Context, RunnerParams) (process.Result, error) {
			t.Fatal("ran a check for the new owner")
			return process.Result{}, nil
		}
		require.True(t, d.runWorkflowProbe(t.Context(), &workflowProbeJob{snapshot: before, path: path}))
		got := h.readTask("tst-wait.md")
		require.Equal(t, claimed.ClaimedBy, got.ClaimedBy)
		require.Equal(t, before.GraphState, got.GraphState)
		require.NoFileExists(t, workflowProbePath(h.cfg, before.ID))
	})
	t.Run("deployment", func(t *testing.T) {
		f := workflowEventFixture(t, "deployment", false)
		w := f.tkt.GraphState.Wait
		req := web.DeploymentReleaseRequest{Repository: f.h.repoDir, Environment: w.Environment, Commit: w.RequiredCommit, EventID: "changed-owner"}
		receipt, err := f.d.acceptDeploymentRelease(req)
		require.NoError(t, err)
		path := f.d.workflowEventPath("deployment", req.EventID)
		claimed := f.tkt.Clone()
		require.NoError(t, claimed.SetField("claimed_by", "new-owner"))
		saveWorkflowWaitTestTicket(t, f.path+".claimed", claimed)
		claimOnNextGit(t, f.path)
		f.d.acceptDeploymentApplication(path, receipt, &app.StoredTicket{Ticket: f.tkt, FilePath: f.path})
		stored, err := readWorkflowEvent(path)
		require.NoError(t, err)
		require.Empty(t, stored.Applications)
		require.Equal(t, claimed.ClaimedBy, f.h.readTask("tst-release.md").ClaimedBy)
	})
}

func TestWorkflowWaitProbeResultAfterClaimChange(t *testing.T) {
	h, d, clock, path := newWorkflowWaitTestFixture(t, "check")
	cfg := *h.cfg
	cfg.InstanceName = "new-owner"
	var claimed *ticket.Ticket
	d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
		current := h.readTask("tst-wait.md")
		require.NoError(t, current.SetField("claimed_by", cfg.InstanceName))
		saveWorkflowWaitTestTicket(t, path, current)
		claimed = h.readTask("tst-wait.md")
		return workflowWaitTestResult(clock, 0), writeWorkflowWaitTestLog(p, "ready")
	}
	job := &workflowProbeJob{snapshot: h.readTask("tst-wait.md"), path: path}
	require.True(t, d.runWorkflowProbe(t.Context(), job))
	require.Equal(t, claimed, h.readTask("tst-wait.md"))
	require.FileExists(t, workflowProbePath(h.cfg, claimed.ID))

	owner := h.newDaemon(&cfg, WithWorkflowWaitClock(clock))
	require.NoError(t, owner.initialScan(h.tasksDir))
	owner.recoverWorkflowProbes()
	got := h.readTask("tst-wait.md")
	require.True(t, got.GraphState.Continuation)
	require.Equal(t, "ready", got.GraphState.Wait.Output)
	require.Equal(t, cfg.InstanceName, got.ClaimedBy)
	require.NoFileExists(t, workflowProbePath(h.cfg, got.ID))
}

func TestWorkflowDeploymentForeignClaim(t *testing.T) {
	f := workflowEventFixture(t, "deployment", false)
	w := f.tkt.GraphState.Wait
	req := web.DeploymentReleaseRequest{Repository: f.h.repoDir, Environment: w.Environment, Commit: w.RequiredCommit, EventID: "shared-deployment"}
	receipt, err := f.d.acceptDeploymentRelease(req)
	require.NoError(t, err)
	path := f.d.workflowEventPath("deployment", req.EventID)
	snapshot := &app.StoredTicket{Ticket: f.tkt.Clone(), FilePath: f.path}
	cfg := *f.h.cfg
	cfg.InstanceName = "owner"
	owner := f.h.newDaemon(&cfg)
	require.NoError(t, f.tkt.SetField("claimed_by", owner.instanceName))
	f.write(t)
	before := f.h.readTask("tst-release.md")
	f.d.acceptDeploymentApplication(path, receipt, snapshot)
	f.d.reconcileWorkflowEvents()
	stored, err := readWorkflowEvent(path)
	require.NoError(t, err)
	require.Empty(t, stored.Applications)
	require.Equal(t, before, f.h.readTask("tst-release.md"))

	owner.reconcileWorkflowEvents()
	got := f.h.readTask("tst-release.md")
	require.Equal(t, "work", got.Stage)
	require.Equal(t, owner.instanceName, got.ClaimedBy)
	require.Equal(t, receipt, got.GraphState.WaitHistory[0].Receipt)
}

func TestWorkflowWaitChangedDefinitionOrWorkspace(t *testing.T) {
	for _, change := range []string{"configuration", "missing worktree", "changed branch"} {
		t.Run(change, func(t *testing.T) {
			h, d, _, _ := newWorkflowWaitTestFixture(t, "check")
			before := h.readTask("tst-wait.md")
			w := before.GraphState.Wait.Clone()
			switch change {
			case "configuration":
				next := *d.config()
				next.SystemPrompt += "changed"
				d.cfg.Store(&next)
			case "missing worktree":
				require.NoError(t, os.Rename(w.Worktree, w.Worktree+".removed"))
			case "changed branch":
				eventTestGit(t, w.Worktree, "checkout", "-b", "unexpected")
			}
			d.reconcileWorkflowWaits(context.Background())
			got := h.readTask("tst-wait.md")
			require.Equal(t, ticket.StatusPaused, got.Status)
			require.True(t, got.GraphState.Wait.Disarmed)
			require.NotEmpty(t, got.LastError)
			require.Equal(t, w.ID, got.GraphState.Wait.ID)
			require.Equal(t, w.Deadline, got.GraphState.Wait.Deadline)
			require.Equal(t, w.NextPoll, got.GraphState.Wait.NextPoll)
			require.Empty(t, d.workflowProbeJobs)
		})
	}
}

func TestWorkflowWaitBranchAndCleanupReservation(t *testing.T) {
	for _, alias := range []bool{false, true} {
		t.Run(fmt.Sprint(alias), func(t *testing.T) {
			h, d, _, _ := newWorkflowWaitTestFixture(t, "timer")
			waiting := h.readTask("tst-wait.md")
			w := waiting.GraphState.Wait
			path := h.writeTicket("tst-conflict.md", h.taskMD("tst-conflict", "todo", "one-stage"))
			other := h.readTask("tst-conflict.md")
			require.NoError(t, other.SetField("branch", waiting.Branch))
			if alias {
				repoAlias := filepath.Join(t.TempDir(), "repository")
				require.NoError(t, os.Symlink(h.repoDir, repoAlias))
				require.NoError(t, other.SetField("path", repoAlias))
			}
			saveWorkflowWaitTestTicket(t, path, other)
			d.installTicketLocked(other.ID, newTicketState(other, path))
			d.runner = func(context.Context, RunnerParams) (process.Result, error) {
				t.Error("reserved branch launched another runner")
				return process.Result{}, nil
			}
			d.runTicket(context.Background(), other.ID)
			refused := h.readTask("tst-conflict.md")
			require.Equal(t, ticket.StatusPaused, refused.Status)
			require.Contains(t, refused.LastError, "in use")
			d.removeWorktreeAt(d.ticketLog(other.ID), other, h.repoDir, w.Worktree)
			d.cleanupWorktree(d.ticketLog(other.ID), refused)
			require.DirExists(t, w.Worktree)
			require.Equal(t, waiting.GraphState, h.readTask("tst-wait.md").GraphState)
		})
	}
}

func TestWorkflowWaitStoppedProbeRecovery(t *testing.T) {
	for _, exit := range []int{0, 1} {
		t.Run(fmt.Sprint(exit), func(t *testing.T) {
			h, _, clock, path := newWorkflowWaitTestFixture(t, "check")
			before := h.readTask("tst-wait.md")
			state := before.GraphState.Clone()
			state.Revision++
			state.Wait.Phase, state.Wait.PollID = "probing", "stopped-poll"
			require.NoError(t, before.SetField("graph_state", state))
			saveWorkflowWaitTestTicket(t, path, before)
			completed := clock.Now()
			w := state.Wait
			j := &workflowProbeJournal{TicketID: before.ID, ExecutionID: state.ExecutionID, WaitID: w.ID, PollID: w.PollID, Revision: state.Revision,
				Path: path, Repository: w.Repository, Branch: w.Branch, RepoPath: before.Path, Fingerprint: state.DefinitionFingerprint, Phase: "stopped", Active: state.Clone(),
				Result: &workflowProbeResult{ExitCode: exit, Stopped: true, CompletedAt: completed, Output: "durable output"}}
			require.NoError(t, saveWorkflowProbe(h.cfg, j))
			clock.Advance(time.Minute)
			second := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock), WithRunner(func(context.Context, RunnerParams) (process.Result, error) {
				t.Error("completed probe repeated")
				return workflowWaitTestResult(clock, 0), nil
			}))
			require.NoError(t, second.initialScan(h.tasksDir))
			second.recoverWorkflowProbes()
			got := h.readTask("tst-wait.md")
			require.Equal(t, 1, got.GraphState.Wait.PollCount)
			require.Equal(t, "durable output", got.GraphState.Wait.Output)
			if exit == 0 {
				require.Equal(t, "ready", got.GraphState.Wait.Phase)
				require.True(t, got.GraphState.Continuation)
			} else {
				require.Equal(t, completed.Add(w.Poll), got.GraphState.Wait.NextPoll)
			}
			require.NoFileExists(t, workflowProbePath(h.cfg, before.ID))
			require.Zero(t, second.sem.used)
		})
	}
}

func TestWorkflowWaitCancelledProbeReservation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		launch    bool
		restart   bool
		otherWait bool
	}{
		{name: "startup with saved stop"},
		{name: "startup with stopped launch", launch: true},
		{name: "restart with saved stop", restart: true},
		{name: "restart with stopped launch", launch: true, restart: true},
		{name: "saved stop for another wait", otherWait: true},
		{name: "stopped launch for another wait", launch: true, otherWait: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, first, clock, path := newWorkflowWaitTestFixture(t, "check")
			before := h.readTask("tst-wait.md")
			w := before.GraphState.Wait
			branchKey := w.Repository + "\x00" + before.Branch
			first.runner = func(context.Context, RunnerParams) (process.Result, error) {
				require.NoError(t, first.MoveTicket(before.ID, string(ticket.StatusCancelled)))
				result := workflowWaitTestResult(clock, 0)
				result.Termination = process.TerminationUnknown
				return result, process.ErrTerminationUncertain
			}
			first.sem.used++
			require.False(t, first.runWorkflowProbe(context.Background(), &workflowProbeJob{snapshot: before, path: path}))
			cancelled := h.readTask("tst-wait.md")
			require.Equal(t, ticket.StatusCancelled, cancelled.Status)
			require.Nil(t, cancelled.GraphState.Wait)
			require.Len(t, cancelled.GraphState.WaitHistory, 1)
			require.Equal(t, w.ID, cancelled.GraphState.WaitHistory[0].ID)
			assertReserved := func(d *Daemon) {
				t.Helper()
				require.Equal(t, 1, d.sem.used)
				holder, ok := d.branchHolderLocked(branchKey)
				require.True(t, ok)
				require.Equal(t, before.ID, holder)
				require.ErrorContains(t, d.workflowWorktreeHolder(before.Path, w.Worktree), "worktree is reserved by the workflow")
			}
			assertReserved(first)
			second := h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
			require.NoError(t, second.initialScan(h.tasksDir))
			second.recoverWorkflowProbes()
			assertReserved(second)

			j := readWorkflowWaitTestProbeJournal(t, h)
			require.NotNil(t, j.Result)
			require.False(t, j.Result.Stopped)
			require.ErrorIs(t, second.RetryTicket(cancelled.ID), web.ErrInvalidState)
			require.ErrorIs(t, second.WorkflowRestart(cancelled.ID), web.ErrInvalidState)
			require.Equal(t, cancelled, h.readTask("tst-wait.md"))
			require.Equal(t, j, readWorkflowWaitTestProbeJournal(t, h))
			assertReserved(second)

			if tc.launch {
				saveWorkflowTestStoppedLaunch(t, second, launchjournal.Record{TicketID: cancelled.ID, Generation: "probe-gen", Poll: j.PollID,
					Instance: second.instanceName, Repository: w.Repository, Branch: w.Branch, Worktree: w.Worktree})
			} else {
				j.Phase, j.Result.Stopped = "stopped", true
			}
			if tc.otherWait {
				// A self-consistent journal and poll, but not for the cancelled wait.
				j.WaitID, j.Active.Wait.ID = "other-wait", "other-wait"
			}
			require.NoError(t, saveWorkflowProbe(h.cfg, j))
			saved := readWorkflowWaitTestProbeJournal(t, h)

			if tc.restart {
				require.NoError(t, second.WorkflowRestart(cancelled.ID))
				got := h.readTask("tst-wait.md")
				require.Equal(t, ticket.StatusTodo, got.Status)
				require.NotEqual(t, cancelled.GraphState.ExecutionID, got.GraphState.ExecutionID)
				require.Nil(t, got.GraphState.Wait)
				require.Len(t, got.GraphState.PreviousExecutions, 1)
				require.Equal(t, cancelled.GraphState.WaitHistory, got.GraphState.PreviousExecutions[0].WaitHistory)
				require.Equal(t, cancelled.History, got.History)
				require.Equal(t, []string{got.ID}, second.queuedIDs())
			} else {
				// Follow the startup order: launch reconciliation, scan, then
				// probe replay. No ticket action should be needed to release it.
				second = h.newDaemon(h.cfg, WithWorkflowWaitClock(clock))
				require.NoError(t, second.reconcileTicketLaunches(true))
				require.NoError(t, second.initialScan(h.tasksDir))
				second.recoverWorkflowProbes()
				got := h.readTask("tst-wait.md")
				require.Equal(t, ticket.StatusCancelled, got.Status)
				require.Equal(t, cancelled.GraphState, got.GraphState)
				require.Equal(t, cancelled.History, got.History)
				require.Empty(t, second.queuedIDs())
				if tc.otherWait {
					require.FileExists(t, workflowProbePath(h.cfg, cancelled.ID), "stop proof for a different wait must not retire the journal")
					assertReserved(second)
					require.ErrorIs(t, second.RetryTicket(cancelled.ID), web.ErrInvalidState)
					require.ErrorIs(t, second.WorkflowRestart(cancelled.ID), web.ErrInvalidState)
					require.Equal(t, cancelled, h.readTask("tst-wait.md"))
					require.Equal(t, saved, readWorkflowWaitTestProbeJournal(t, h))
					assertReserved(second)
					return
				}
				_, reserved := second.branchHolderLocked(branchKey)
				require.False(t, reserved)
				require.NoError(t, second.workflowWorktreeHolder(before.Path, w.Worktree))
			}
			require.Zero(t, second.sem.used)
			require.NotContains(t, second.workflowProbes, cancelled.ID)
			require.NoFileExists(t, workflowProbePath(h.cfg, cancelled.ID))
		})
	}
}
