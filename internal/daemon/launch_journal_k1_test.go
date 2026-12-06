package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func TestK1StartupClosesLegacyWindowButDoesNotReplayUnknownExit(t *testing.T) {
	setupExecutionTmux(t)
	h := newHarness(t)
	const id, stage, branch, oldName = "tst-kone", "step1", "kontora/tst-kone", "old-host"
	h.cfg.InstanceName = "new-host"
	argsPath := filepath.Join(t.TempDir(), "args")
	binary := filepath.Join(t.TempDir(), "pi")
	require.NoError(t, os.WriteFile(binary, []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\n", argsPath)), 0700))
	h.cfg.Agents["agent1"] = config.Agent{Binary: binary}
	h.cfg.BranchNaming.Mode = config.BranchNamingModeOff
	d := New(h.cfg, WithLockPath(h.lockPath), WithLogger(testLogger(t)))
	started := time.Now().Add(-time.Minute).UTC()
	md := strings.Replace(h.taskMD(id, "in_progress", "one-stage"), "status: in_progress\n", fmt.Sprintf(
		"status: in_progress\nstage: %s\nbranch: %s\nstarted_at: %s\nclaimed_by: %s\n",
		stage, branch, started.Format(time.RFC3339Nano), oldName), 1)
	h.writeTicket(id+".md", md)
	wt, _, err := d.worktrees.Create(worktree.CreateOpts{RepoPath: h.repoDir, RepoName: h.repoName, TaskID: id, Branch: branch})
	require.NoError(t, err)
	common, err := worktree.CommonDir(h.repoDir)
	require.NoError(t, err)
	// The pane can still be live after the payload ended and before the
	// previous daemon recorded a DebugShell or Stopped state.
	out, err := exec.Command("tmux", "new-window", "-d", "-t", "unrelated:", "-n", id, "sleep 60").CombinedOutput()
	require.NoError(t, err, "%s", out)
	identity, err := tmux.ResolveExactWindowIdentity(context.Background(), "unrelated", id)
	require.NoError(t, err)
	oldLaunch := launchjournal.Record{TicketID: id, Generation: "legacy-generation", State: launchjournal.Ready,
		Window: identity, Repository: common, Branch: branch, Worktree: launchWorktreePath(wt), Started: started.Format(time.RFC3339Nano)}
	writeK1LegacyLaunch(t, h, oldName, oldLaunch)
	writeRecordFile(t, h.cfg, id, stage, resumeRecord{Agent: agentKindPi, Stage: stage, Instance: oldName,
		Worktree: wt, StartedAt: started.Add(time.Second), AttemptID: oldLaunch.Generation})
	plantPiSession(t, h.cfg, id, stage, "interrupted.jsonl", time.Now())

	stop := startDaemon(t, d)
	defer stop()
	got := h.waitForStatus(id+".md", ticket.StatusPaused, 10*time.Second)
	require.Equal(t, oldName, got.ClaimedBy)
	require.Contains(t, got.LastError, "payload exit is unknown")
	present, err := tmux.InspectWindowIdentity(identity)
	require.NoError(t, err)
	require.False(t, present)
	require.NoFileExists(t, argsPath)
	// Even an explicit Retry should not treat this stopped launch as proof
	// that its session can be resumed under the new instance name.
	require.Nil(t, d.resumableRecord(spawnAgentParams{cfg: h.cfg, log: testLogger(t), ticketID: id,
		stageName: stage, wtPath: wt, agentCfg: h.cfg.Agents["agent1"]}))
	j, err := d.ticketLaunchJournal()
	require.NoError(t, err)
	last, err := j.Load(id)
	require.NoError(t, err)
	require.Equal(t, launchjournal.Stopped, last.State)
	require.Equal(t, oldName, last.Instance)
	require.Equal(t, oldLaunch.Generation, last.Generation)
}

func TestK1RenameRequiresMatchingClaim(t *testing.T) {
	for _, tc := range []struct {
		name, claimOwner, invocation string
		shift                        time.Duration
	}{
		{name: "different instance", claimOwner: "foreign-host"},
		{name: "later claim", claimOwner: "old-host", shift: time.Second},
		{name: "different invocation", claimOwner: "old-host", invocation: "new-invocation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			h.cfg.InstanceName = "new-host"
			d := h.newDaemon(h.cfg)
			d.journalRunner = true
			d.skipOrphanCleanup = false
			const id = "tst-kone"
			started := time.Now().Add(-time.Minute).UTC()
			md := strings.Replace(h.taskMD(id, "in_progress", "one-stage"), "status: in_progress\n", fmt.Sprintf(
				"status: in_progress\nstarted_at: %s\nclaimed_by: %s\ninvocation_id: %q\n",
				started.Add(tc.shift).Format(time.RFC3339Nano), tc.claimOwner, tc.invocation), 1)
			h.writeTicket(id+".md", md)
			oldLaunch := launchjournal.Record{TicketID: id, Generation: "legacy-generation", State: launchjournal.Ready,
				Started: started.Format(time.RFC3339Nano), Worktree: h.wtDir,
				Window: tmux.WindowIdentity{SocketPath: "/tmp/socket", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}}
			writeK1LegacyLaunch(t, h, "old-host", oldLaunch)
			d.windows.inspectIdentity = func(tmux.WindowIdentity) (bool, error) {
				t.Fatal("mismatched claim must not reach tmux")
				return false, nil
			}
			require.NoError(t, d.reconcileTicketLaunches(true))
			require.NoError(t, d.initialScan(h.tasksDir))
			got := h.readTask(id + ".md")
			require.Equal(t, ticket.StatusInProgress, got.Status)
			require.Equal(t, tc.claimOwner, got.ClaimedBy)
			require.True(t, d.launchBlocksPickup(id))
			require.ErrorIs(t, d.GuardTicketLaunch("other-ticket", "", "", h.wtDir), launchjournal.ErrReserved)
			require.Equal(t, 1, d.sem.used)
		})
	}
}

func TestK1RenameRequiresBoundUnlaunchedClaimForReplay(t *testing.T) {
	for _, tc := range []struct {
		name, mutation string
		state          launchjournal.State
		want           ticket.Status
	}{
		{name: "bound claim without a launch", want: ticket.StatusTodo},
		{name: "bound claim after an earlier stopped launch", mutation: "earlier", want: ticket.StatusTodo},
		{name: "legacy marker without a binding", mutation: "legacy", want: ticket.StatusPaused},
		{name: "stage changed within pipeline", mutation: "stage", want: ticket.StatusPaused},
		{name: "branch changed on ticket", mutation: "branch", want: ticket.StatusPaused},
		{name: "worktree now on a different branch", mutation: "checkout", want: ticket.StatusPaused},
		{name: "branch moved to another worktree", mutation: "move", want: ticket.StatusPaused},
		{name: "launch already stopped", state: launchjournal.Stopped, want: ticket.StatusPaused},
		{name: "launch disappeared before inspection", state: launchjournal.Ready, want: ticket.StatusPaused},
		{name: "stop status unknown retains reservation", state: launchjournal.Created, want: ticket.StatusPaused},
		{name: "intent without a window retains reservation", state: launchjournal.Intent, want: ticket.StatusPaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			h.cfg.InstanceName = "new-host"
			d := h.newDaemon(h.cfg)
			d.journalRunner = true
			const id, branch = "tst-kone", "kontora/tst-kone"
			const started = "2026-03-16T12:00:00Z"
			md := strings.Replace(h.taskMD(id, "in_progress", "two-stage"), "status: in_progress\n",
				"status: in_progress\nstage: step1\nbranch: "+branch+"\nstarted_at: "+started+"\nclaimed_by: old-host\n", 1)
			h.writeTicket(id+".md", md)
			wt, _, err := d.worktrees.Create(worktree.CreateOpts{RepoPath: h.repoDir, RepoName: h.repoName, TaskID: id, Branch: branch})
			require.NoError(t, err)
			common, err := worktree.CommonDir(h.repoDir)
			require.NoError(t, err)
			j, err := d.ticketLaunchJournal()
			require.NoError(t, err)
			if tc.state != "" {
				r := launchjournal.Record{TicketID: id, Generation: "legacy-generation", State: tc.state,
					Started: started, Repository: common, Branch: branch, Worktree: launchWorktreePath(wt)}
				if tc.state != launchjournal.Intent {
					r.Window = tmux.WindowIdentity{SocketPath: "/tmp/socket", ServerPID: 1, ServerStartedAt: 1, SessionID: "$1", WindowID: "@1"}
				}
				writeK1LegacyLaunch(t, h, "old-host", r)
			} else if tc.mutation == "legacy" {
				writeK1LegacyLaunch(t, h, "old-host", launchjournal.Record{TicketID: id, Generation: "legacy-generation", State: launchjournal.Stopped, ClaimStarted: started})
			} else {
				if tc.mutation == "earlier" {
					writeK1LegacyLaunch(t, h, "old-host", launchjournal.Record{TicketID: id, Generation: "earlier-generation",
						State: launchjournal.Stopped, Started: "2026-03-16T11:00:00Z", Branch: "another-branch"})
				}
				require.NoError(t, d.recordUnlaunchedClaimLocked(h.readTask(id+".md")))
				r, err := j.Load(id)
				require.NoError(t, err)
				require.Equal(t, launchjournal.ClaimBinding{Repository: common, Branch: branch, Worktree: launchWorktreePath(wt), Pipeline: "two-stage", Stage: "step1"}, r.ClaimBinding)
			}
			switch tc.mutation {
			case "stage":
				h.writeTicket(id+".md", strings.Replace(md, "stage: step1", "stage: step2", 1))
			case "branch":
				h.writeTicket(id+".md", strings.Replace(md, "branch: "+branch, "branch: other-branch", 1))
			case "checkout":
				out, err := exec.Command("git", "-C", wt, "switch", "-c", "other-branch").CombinedOutput()
				require.NoError(t, err, "%s", out)
			case "move":
				out, err := exec.Command("git", "-C", h.repoDir, "worktree", "move", wt, filepath.Join(t.TempDir(), "other-checkout")).CombinedOutput()
				require.NoError(t, err, "%s", out)
			}
			d.windows.inspectIdentity = func(tmux.WindowIdentity) (bool, error) {
				switch tc.state {
				case launchjournal.Ready:
					return false, nil
				case launchjournal.Created:
					return false, errors.New("inspection unavailable")
				case launchjournal.Intent, launchjournal.DebugShell, launchjournal.Stopped:
				}
				t.Fatal("no live window to inspect")
				return false, nil
			}
			require.NoError(t, d.reconcileTicketLaunches(true))
			require.NoError(t, d.initialScan(h.tasksDir))
			got := h.readTask(id + ".md")
			require.Equal(t, tc.want, got.Status)
			require.Equal(t, "old-host", got.ClaimedBy)
			if tc.want == ticket.StatusPaused {
				require.Contains(t, got.LastError, "inspect launch")
			}
			if tc.state == launchjournal.Created || tc.state == launchjournal.Intent {
				require.ErrorIs(t, d.GuardTicketLaunch(id, "", "", ""), launchjournal.ErrReserved)
				require.Equal(t, 1, d.sem.used)
			}
			if tc.state == launchjournal.Created {
				d.windows.inspectIdentity = func(tmux.WindowIdentity) (bool, error) { return false, nil }
				require.NoError(t, d.reconcileTicketLaunches(false))
				require.NoError(t, d.GuardTicketLaunch(id, "", "", ""))
				require.Zero(t, d.sem.used)
				require.Equal(t, ticket.StatusPaused, h.readTask(id+".md").Status)
			}
		})
	}
}

func writeK1LegacyLaunch(t *testing.T, h *testHarness, owner string, r launchjournal.Record) {
	t.Helper()
	board, err := filepath.EvalSymlinks(h.tasksDir)
	require.NoError(t, err)
	lockDir, err := filepath.EvalSymlinks(filepath.Dir(h.lockPath))
	require.NoError(t, err)
	scope := struct {
		Board    string `json:"board"`
		Lock     string `json:"lock"`
		Instance string `json:"instance"`
	}{board, filepath.Join(lockDir, filepath.Base(h.lockPath)), owner}
	key, err := json.Marshal(scope)
	require.NoError(t, err)
	data, err := json.Marshal(struct {
		Version int             `json:"version"`
		Scope   json.RawMessage `json:"scope"`
		launchjournal.Record
	}{1, key, r})
	require.NoError(t, err)
	dir := filepath.Join(h.logsDir, "ticket-launches-v1", fmt.Sprintf("%x", sha256.Sum256(key)))
	require.NoError(t, os.MkdirAll(dir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, r.TicketID+".json"), data, 0600))
}
