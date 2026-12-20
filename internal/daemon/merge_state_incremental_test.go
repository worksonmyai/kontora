package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func traceMergeRefs(t *testing.T) string {
	t.Helper()
	git, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	log := filepath.Join(bin, "refs")
	const script = `#!/bin/sh
for arg do
  case "$arg" in
    for-each-ref) pwd -P >> "$KONTORA_TEST_MERGE_REFS" ;;
    merge-base) if [ "$KONTORA_TEST_FAIL_MERGE_BASE" = 1 ]; then exit 128; fi ;;
  esac
done
exec "$KONTORA_TEST_REAL_GIT" "$@"
`
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KONTORA_TEST_REAL_GIT", git)
	t.Setenv("KONTORA_TEST_MERGE_REFS", log)
	t.Setenv("KONTORA_TEST_FAIL_MERGE_BASE", "")
	return log
}

func processMergeWake(t *testing.T, d *Daemon) {
	t.Helper()
	select {
	case <-d.mergeStateWake:
		d.refreshDirtyMergeStates(t.Context())
	default:
		t.Fatal("missing merge state wake")
	}
	require.Empty(t, d.mergeStateWake, "publishing a merge result must not queue another check")
}

func TestMergeStateTicketWakes(t *testing.T) {
	h := mergeStateFixture(t, "done", "kontora/work")
	h.writeTicket("tst-open.md", h.taskMD("tst-open", "open", "one-stage"))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	tk := d.tickets["tst-merge"].ticket
	other := tk.Clone()
	other.ID, other.Path = "tst-other", initRepo(t)
	mustGit(t, other.Path, "branch", other.Branch)
	d.installTicketLocked(other.ID, newTicketState(other, ""))
	d.refreshMergeStates(t.Context())
	require.Equal(t, "unmerged", d.ticketMergeState(tk).state)
	require.Equal(t, "merged", d.ticketMergeState(other).state)
	require.Empty(t, d.mergeStateWake)

	mustGit(t, other.Path, "branch", "-D", other.Branch)
	log := traceMergeRefs(t)
	tk.Summary = "New summary"
	d.installTicketLocked(tk.ID, d.tickets[tk.ID])
	d.broadcastTicketUpdateLocking(tk.ID)
	d.broadcastTicketUpdateLocking("tst-open")
	require.Empty(t, d.mergeStateWake)

	tk.BaseBranch = "missing"
	d.installTicketLocked(tk.ID, d.tickets[tk.ID])
	d.broadcastTicketUpdateLocking(tk.ID)
	d.broadcastTicketUpdateLocking(tk.ID)
	require.Empty(t, d.ticketMergeState(tk).state)
	processMergeWake(t, d)
	require.Empty(t, d.ticketMergeState(tk).state)
	require.Equal(t, "merged", d.ticketMergeState(other).state)
	refs, err := os.ReadFile(log)
	require.NoError(t, err)
	path, err := filepath.EvalSymlinks(h.repoDir)
	require.NoError(t, err)
	require.Equal(t, path, strings.TrimSpace(string(refs)))

	d.refreshMergeStates(t.Context())
	require.Empty(t, d.ticketMergeState(other).state, "the periodic check sees external branch deletion")
	tk.BaseBranch = "main"
	d.installTicketLocked(tk.ID, d.tickets[tk.ID])
	d.broadcastTicketUpdateLocking(tk.ID)
	other.Branch, other.BaseBranch = "main", "main"
	d.installTicketLocked(other.ID, d.tickets[other.ID])
	d.broadcastTicketUpdateLocking(other.ID)
	processMergeWake(t, d)
	require.Equal(t, "unmerged", d.ticketMergeState(tk).state)
	require.Equal(t, "merged", d.ticketMergeState(other).state, "one wake covers both changed repositories")
	tk.Status = ticket.StatusHumanReview
	d.installTicketLocked(tk.ID, d.tickets[tk.ID])
	d.broadcastTicketUpdateLocking(tk.ID)
	require.Empty(t, d.mergeStateWake)
	tk.Status = ticket.StatusDone
	d.installTicketLocked(tk.ID, d.tickets[tk.ID])
	d.broadcastTicketUpdateLocking(tk.ID)
	require.Empty(t, d.ticketMergeState(tk).state, "returning to Done must not restore stale results")
	processMergeWake(t, d)
	require.Equal(t, "unmerged", d.ticketMergeState(tk).state)
}

func TestMergeStateEpicWakes(t *testing.T) {
	h := mergeStateFixture(t, "done", "kontora/work")
	mustGit(t, h.repoDir, "branch", "kontora/epic", "kontora/work")
	mustGit(t, h.repoDir, "branch", "release", "kontora/epic")
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	child := d.tickets["tst-merge"].ticket
	child.Parent = "tst-epic"
	d.installTicketLocked(child.ID, d.tickets[child.ID])
	epic := &ticket.Ticket{ID: child.Parent, Path: child.Path, Kind: ticket.KindEpic, EpicExecution: ticket.EpicExecutionAgent,
		Status: ticket.StatusHumanReview, Branch: "kontora/epic", BaseBranch: "release"}
	d.installTicketLocked(epic.ID, newTicketState(epic, ""))
	d.refreshMergeStates(t.Context())
	require.True(t, d.ticketMergeState(child).viaEpic)
	epic.Summary = "New summary"
	d.installTicketLocked(epic.ID, d.tickets[epic.ID])
	d.broadcastTicketUpdateLocking(epic.ID)
	require.Empty(t, d.mergeStateWake)

	epic.BaseBranch = "missing"
	d.installTicketLocked(epic.ID, d.tickets[epic.ID])
	d.broadcastTicketUpdateLocking(epic.ID)
	require.Empty(t, d.ticketMergeState(child).state)
	processMergeWake(t, d)
	require.Equal(t, "unmerged", d.ticketMergeState(child).state)
	epic.BaseBranch = "release"
	d.installTicketLocked(epic.ID, d.tickets[epic.ID])
	d.broadcastTicketUpdateLocking(epic.ID)
	processMergeWake(t, d)
	require.True(t, d.ticketMergeState(child).viaEpic)
	epic.Kind, epic.EpicExecution = "", ""
	d.installTicketLocked(epic.ID, d.tickets[epic.ID])
	d.broadcastTicketUpdateLocking(epic.ID)
	processMergeWake(t, d)
	require.Equal(t, "unmerged", d.ticketMergeState(child).state)
}

func TestMergeStateRetryAfterLocalFailure(t *testing.T) {
	h := mergeStateFixture(t, "done", "kontora/work")
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	tk := d.tickets["tst-merge"].ticket
	d.refreshMergeStates(t.Context())
	require.Equal(t, "unmerged", d.ticketMergeState(tk).state)
	traceMergeRefs(t)
	t.Setenv("KONTORA_TEST_FAIL_MERGE_BASE", "1")
	tk.BaseBranch = "main"
	d.installTicketLocked(tk.ID, d.tickets[tk.ID])
	d.broadcastTicketUpdateLocking(tk.ID)
	processMergeWake(t, d)
	require.Empty(t, d.ticketMergeState(tk).state)
	t.Setenv("KONTORA_TEST_FAIL_MERGE_BASE", "")
	d.refreshMergeStates(t.Context())
	require.Equal(t, "unmerged", d.ticketMergeState(tk).state)
}

func TestMergeStateDeliveryWake(t *testing.T) {
	capture := stubPRLookupGH(t)
	_, d, sha := mergeStatePRFixture(t)
	tk := d.tickets["tst-merge"].ticket
	setPRLookupReply(t, 42, "closed", "example/repo", tk.Branch, "release", sha, "Delivery", true)
	proceed := filepath.Join(t.TempDir(), "proceed")
	t.Setenv("KONTORA_TEST_PR_PROCEED", proceed)
	stop := d.startMergeStates(t.Context())
	defer stop()
	require.Eventually(t, func() bool {
		_, err := os.Stat(capture)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)

	d.mu.Lock()
	tk.History[0].InvocationID = "new-delivery"
	d.installTicketLocked(tk.ID, d.tickets[tk.ID])
	d.broadcastTicketUpdate(tk.ID)
	d.mu.Unlock()
	require.NoError(t, os.WriteFile(proceed, nil, 0o600))
	require.Eventually(t, func() bool {
		info, err := d.GetTicket(tk.ID)
		return err == nil && info.MergeState == "merged" && info.MergeTarget == "release"
	}, 5*time.Second, 10*time.Millisecond)
	calls, err := os.ReadFile(capture + ".calls")
	require.NoError(t, err)
	require.Equal(t, 2, strings.Count(string(calls), "repos/example/repo/pulls/42\n"))
}
