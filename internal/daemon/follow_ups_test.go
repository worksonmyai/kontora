package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/web"
)

type followUpFixture struct {
	h      *testHarness
	d      *Daemon
	cancel context.CancelFunc
	errCh  chan error
	// action is the runner used for in-place actions; stage runs use DirectRunner.
	action func(context.Context, RunnerParams) (process.Result, error)
}

func followUpConfig(h *testHarness) *config.Config {
	cfg := h.defaultConfig("true", "true")
	cfg.Pipelines["park-stage"] = config.PipelineDefinition{Legacy: config.Pipeline{
		{Stage: "step1", Agent: "agent1", OnSuccess: "human_review", OnFailure: "pause"},
	}}
	cfg.Templates = map[string]config.TicketTemplate{
		"fixup": {Name: "Fix up", Pipeline: "one-stage", Title: "Fix up {{ inputs.what }}", Body: "Fix {{ inputs.what }} in the reviewed change.",
			Inputs:  []config.InputDefinition{{ID: "what", Label: "What", Type: config.InputText, Required: true}},
			Sources: []string{config.FollowUpSourceTicket, config.FollowUpSourceCommit}, Modes: []string{config.FollowUpLinked, config.FollowUpInPlace}},
		"pr-fix": {Name: "Fix PR", Pipeline: "one-stage", Title: "Fix the pull request", Body: "Fix it.",
			Sources: []string{config.FollowUpSourcePullRequest}, Modes: []string{config.FollowUpInPlace}},
		"draft-only": {Name: "Draft", Pipeline: "one-stage", Title: "Follow up", Body: "Continue.", Sources: []string{config.FollowUpSourceTicket}},
		"plain":      {Name: "Plain", Pipeline: "one-stage", Title: "Plain", Body: "Plain."},
	}
	return cfg
}

// startFollowUpFixture runs a source ticket through a stage that parks it in
// Human review with a recorded checkout.
func startFollowUpFixture(t *testing.T) *followUpFixture {
	t.Helper()
	h := newHarness(t)
	f := &followUpFixture{h: h, errCh: make(chan error, 1)}
	runner := func(ctx context.Context, p RunnerParams) (process.Result, error) {
		if p.Env["KONTORA_RESULT_STAGE"] == actionStage && f.action != nil {
			return f.action(ctx, p)
		}
		return DirectRunner(ctx, p)
	}
	f.d = h.newDaemon(followUpConfig(h), WithRunner(runner))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	f.cancel = cancel
	go func() { f.errCh <- f.d.Run(ctx) }()
	t.Cleanup(f.stop)
	time.Sleep(200 * time.Millisecond)
	h.writeTicket("tst-src.md", h.taskMD("tst-src", "todo", "park-stage"))
	h.waitForStatus("tst-src.md", ticket.StatusHumanReview, 15*time.Second)
	waitForAgentsDone(t, f.d, 15*time.Second)
	return f
}

func (f *followUpFixture) stop() {
	if f.cancel == nil {
		return
	}
	f.cancel()
	f.cancel = nil
	require.NoError(f.h.t, <-f.errCh)
}

func (f *followUpFixture) checkout(t *testing.T) string {
	t.Helper()
	recorded, err := readTicketCheckout(f.d.config(), "tst-src")
	require.NoError(t, err)
	require.NotNil(t, recorded)
	return recorded.Path
}

func followUpInputs(what string) map[string]json.RawMessage {
	data, _ := json.Marshal(what)
	return map[string]json.RawMessage{"what": data}
}

func ticketFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	require.NoError(t, err)
	return files
}

func TestLinkedFollowUpCreatesOneDraftAndRepairsItsLink(t *testing.T) {
	f := startFollowUpFixture(t)
	d, h := f.d, f.h
	req := web.FollowUpRequest{Source: "tst-src", Mode: web.FollowUpLinked, Template: "fixup", Inputs: followUpInputs("lint")}
	before := ticketFiles(t, h.tasksDir)
	preview, err := d.PreviewFollowUp(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "Fix up lint", preview.Title)
	assert.Equal(t, string(ticket.StatusOpen), preview.Status)
	assert.Equal(t, h.repoDir, preview.Path)
	assert.NotEmpty(t, preview.PreviewToken)
	assert.Equal(t, before, ticketFiles(t, h.tasksDir), "preview writes no ticket")

	// The link fails once; the retry finds the same draft and repairs it.
	failures := 1
	d.linkFollowUp = func(id string, related []string) error {
		if failures > 0 {
			failures--
			return errors.New("disk full")
		}
		return d.LinkTickets(id, related)
	}
	req.PreviewToken = preview.PreviewToken
	first, err := d.StartFollowUp(context.Background(), req)
	require.NoError(t, err)
	require.Contains(t, first.LinkError, "disk full")
	assert.False(t, first.Existing)
	created := h.readTask(first.ID + ".md")
	assert.Equal(t, ticket.StatusOpen, created.Status)
	assert.Equal(t, "fixup", created.Template)
	require.NotNil(t, created.FollowUp)
	assert.Equal(t, "tst-src", created.FollowUp.Ticket)
	assert.Empty(t, created.Deps)
	assert.Empty(t, created.Parent)
	assert.Empty(t, created.Branch, "a linked draft never adopts the source checkout")
	detail, err := d.GetTicketDetail(first.ID)
	require.NoError(t, err)
	assert.True(t, detail.FollowUpLinkMissing)

	retry, err := d.StartFollowUp(context.Background(), req)
	require.NoError(t, err)
	assert.True(t, retry.Existing)
	assert.Equal(t, first.ID, retry.ID)
	assert.Empty(t, retry.LinkError)
	assert.Len(t, ticketFiles(t, h.tasksDir), len(before)+1, "exactly one draft")
	assert.Contains(t, h.readTask(first.ID+".md").Links, "tst-src")
	assert.Contains(t, h.readTask("tst-src.md").Links, first.ID)
	detail, err = d.GetTicketDetail(first.ID)
	require.NoError(t, err)
	assert.False(t, detail.FollowUpLinkMissing)

	// Linking changed only the source's links, so a resubmit after a lost
	// response still finds the same draft.
	again, err := d.StartFollowUp(context.Background(), req)
	require.NoError(t, err)
	assert.True(t, again.Existing)
	assert.Equal(t, first.ID, again.ID)
	assert.Len(t, ticketFiles(t, h.tasksDir), len(before)+1)

	// Any other change to the source makes the old confirmation stale.
	require.NoError(t, d.mutateTicket("tst-src", func(t *ticket.Ticket) error { return t.SetField("agent", "agent2") }))
	_, err = d.StartFollowUp(context.Background(), req)
	require.ErrorIs(t, err, web.ErrInvalidState)
	assert.Len(t, ticketFiles(t, h.tasksDir), len(before)+1)
}

func TestFollowUpRefusals(t *testing.T) {
	f := startFollowUpFixture(t)
	d := f.d
	for _, tc := range []struct {
		name string
		req  web.FollowUpRequest
		want error
	}{
		{"template without sources", web.FollowUpRequest{Source: "tst-src", Mode: web.FollowUpLinked, Template: "plain"}, web.ErrInvalidConfig},
		{"mode not declared", web.FollowUpRequest{Source: "tst-src", Mode: web.FollowUpInPlace, Template: "draft-only"}, web.ErrInvalidConfig},
		{"delivery kind not declared", web.FollowUpRequest{Source: "tst-src", Mode: web.FollowUpLinked, Template: "draft-only",
			Delivery: &ticket.DeliveryRef{Kind: ticket.DeliveryCommit, Invocation: "x", SHA: strings.Repeat("a", 40)}}, web.ErrInvalidState},
		{"missing source", web.FollowUpRequest{Source: "tst-gone", Mode: web.FollowUpLinked, Template: "fixup"}, web.ErrTicketNotFound},
		{"stale delivery", web.FollowUpRequest{Source: "tst-src", Mode: web.FollowUpLinked, Template: "fixup", Inputs: followUpInputs("x"),
			Delivery: &ticket.DeliveryRef{Kind: ticket.DeliveryCommit, Invocation: "gone", SHA: strings.Repeat("a", 40)}}, web.ErrInvalidState},
		{"missing required input", web.FollowUpRequest{Source: "tst-src", Mode: web.FollowUpLinked, Template: "fixup"}, web.ErrInvalidConfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := d.PreviewFollowUp(context.Background(), tc.req)
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestVerifyDeliveryUsesTheExactReport(t *testing.T) {
	sha := strings.Repeat("a", 40)
	url := "https://github.com/acme/app/pull/7"
	complete := func(inv string, out runoutput.Outputs) ticket.HistoryEntry {
		return ticket.HistoryEntry{Stage: "code", InvocationID: inv, RunOutcome: ticket.RunOutcomeComplete, Outputs: &out}
	}
	src := &ticket.Ticket{ID: "tst-src", History: []ticket.HistoryEntry{
		complete("inv-1", runoutput.Outputs{Commit: runoutput.Commit{SHA: sha, Subject: "Fix"}}),
		complete("inv-2", runoutput.Outputs{PullRequest: runoutput.PullRequest{URL: url}}),
		{Stage: "code", InvocationID: "inv-3", RunOutcome: ticket.RunOutcomeFailed, Outputs: &runoutput.Outputs{Commit: runoutput.Commit{SHA: sha}}},
	}}
	for _, tc := range []struct {
		name string
		ref  ticket.DeliveryRef
		ok   bool
	}{
		{"commit", ticket.DeliveryRef{Kind: ticket.DeliveryCommit, Invocation: "inv-1", SHA: strings.ToUpper(sha)}, true},
		{"pull request", ticket.DeliveryRef{Kind: ticket.DeliveryPullRequest, Invocation: "inv-2", URL: url}, true},
		{"other invocation", ticket.DeliveryRef{Kind: ticket.DeliveryCommit, Invocation: "inv-2", SHA: sha}, false},
		{"failed run", ticket.DeliveryRef{Kind: ticket.DeliveryCommit, Invocation: "inv-3", SHA: sha}, false},
		{"changed sha", ticket.DeliveryRef{Kind: ticket.DeliveryCommit, Invocation: "inv-1", SHA: strings.Repeat("b", 40)}, false},
		{"kind mismatch", ticket.DeliveryRef{Kind: ticket.DeliveryPullRequest, Invocation: "inv-1", URL: url}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := verifyDelivery(src, &tc.ref)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, web.ErrInvalidState)
			}
		})
	}
}

func inPlaceRequest(what string) web.FollowUpRequest {
	return web.FollowUpRequest{Source: "tst-src", Mode: web.FollowUpInPlace, Template: "fixup", Inputs: followUpInputs(what)}
}

func TestInPlaceActionRefusesUnsafeCheckouts(t *testing.T) {
	f := startFollowUpFixture(t)
	d, h := f.d, f.h
	wt := f.checkout(t)
	preview, err := d.PreviewFollowUp(context.Background(), inPlaceRequest("lint"))
	require.NoError(t, err)
	require.Empty(t, preview.Blockers)
	assert.Equal(t, wt, preview.Worktree)
	assert.Len(t, preview.Head, 40)
	assert.Equal(t, "agent1", preview.Agent)
	assert.Empty(t, preview.Status, "an action creates no ticket")

	for _, tc := range []struct {
		name, blocker string
		linked        bool
		setup         func(t *testing.T) func()
	}{
		{"dirty checkout", "uncommitted changes", false, func(t *testing.T) func() {
			path := filepath.Join(wt, "scratch.txt")
			require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
			return func() { require.NoError(t, os.Remove(path)) }
		}},
		{"occupied branch", "holds branch", false, func(*testing.T) func() {
			d.mu.Lock()
			common, _ := readTicketCheckout(d.config(), "tst-src")
			key := common.Repository + "\x00" + common.Branch
			d.runningBranches[key] = "tst-other"
			d.mu.Unlock()
			return func() { d.mu.Lock(); delete(d.runningBranches, key); d.mu.Unlock() }
		}},
		{"missing checkout", "no checkout", true, func(t *testing.T) func() {
			moved := wt + ".moved"
			require.NoError(t, os.Rename(wt, moved))
			return func() { require.NoError(t, os.Rename(moved, wt)) }
		}},
		{"ineligible status", "only in Human review or Done", false, func(t *testing.T) func() {
			_, err := d.buildService().SetStatus("tst-src", ticket.StatusPaused)
			require.NoError(t, err)
			return func() {
				_, err := d.buildService().SetStatus("tst-src", ticket.StatusHumanReview)
				require.NoError(t, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			undo := tc.setup(t)
			defer undo()
			got, err := d.PreviewFollowUp(context.Background(), inPlaceRequest("lint"))
			require.NoError(t, err)
			require.NotEmpty(t, got.Blockers)
			assert.Contains(t, got.Blockers[0], tc.blocker)
			assert.Empty(t, got.PreviewToken)
			if tc.linked {
				assert.Equal(t, []string{web.FollowUpLinked}, got.Alternatives)
			} else {
				assert.Empty(t, got.Alternatives)
			}
			req := inPlaceRequest("lint")
			req.PreviewToken = preview.PreviewToken
			_, err = d.StartFollowUp(context.Background(), req)
			require.ErrorIs(t, err, web.ErrInvalidState)
			assert.Nil(t, h.readTask("tst-src.md").ActionRun)
		})
	}

	// A new commit after the preview makes the confirmation stale.
	gitIn(t, wt, "commit", "--allow-empty", "-m", "moved")
	req := inPlaceRequest("lint")
	req.PreviewToken = preview.PreviewToken
	_, err = d.StartFollowUp(context.Background(), req)
	require.ErrorIs(t, err, web.ErrInvalidState)
	assert.Nil(t, h.readTask("tst-src.md").ActionRun)
}

func TestInPlaceActionWarnsOnlyWhenACommitDeliveryDiffers(t *testing.T) {
	f := startFollowUpFixture(t)
	d := f.d
	url := "https://github.com/acme/app/pull/7"
	other := strings.Repeat("b", 40)
	require.NoError(t, d.mutateTicket("tst-src", func(t *ticket.Ticket) error {
		history := append(slices.Clone(t.History),
			ticket.HistoryEntry{Stage: "step1", InvocationID: "inv-pr", RunOutcome: ticket.RunOutcomeComplete, Outputs: &runoutput.Outputs{PullRequest: runoutput.PullRequest{URL: url}}},
			ticket.HistoryEntry{Stage: "step1", InvocationID: "inv-commit", RunOutcome: ticket.RunOutcomeComplete, Outputs: &runoutput.Outputs{Commit: runoutput.Commit{SHA: other, Subject: "Old"}}})
		return t.SetField("history", history)
	}))
	for _, tc := range []struct {
		name     string
		req      web.FollowUpRequest
		warnings bool
	}{
		{"pull request", web.FollowUpRequest{Source: "tst-src", Mode: web.FollowUpInPlace, Template: "pr-fix",
			Delivery: &ticket.DeliveryRef{Kind: ticket.DeliveryPullRequest, Invocation: "inv-pr", URL: url}}, false},
		{"commit elsewhere", web.FollowUpRequest{Source: "tst-src", Mode: web.FollowUpInPlace, Template: "fixup", Inputs: followUpInputs("lint"),
			Delivery: &ticket.DeliveryRef{Kind: ticket.DeliveryCommit, Invocation: "inv-commit", SHA: other}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview, err := d.PreviewFollowUp(context.Background(), tc.req)
			require.NoError(t, err)
			require.Empty(t, preview.Blockers)
			if tc.warnings {
				assert.Contains(t, strings.Join(preview.Warnings, "\n"), "not at the selected delivery bbbbbbb")
			} else {
				assert.NotContains(t, strings.Join(preview.Warnings, "\n"), "not at the selected delivery")
			}
		})
	}
}

func TestInPlaceActionHoldsTheTicketAndKeepsItsHistory(t *testing.T) {
	f := startFollowUpFixture(t)
	d, h := f.d, f.h
	wt := f.checkout(t)
	release := make(chan struct{})
	started := make(chan RunnerParams, 1)
	f.action = func(ctx context.Context, p RunnerParams) (process.Result, error) {
		started <- p
		select {
		case <-release:
		case <-ctx.Done():
			return process.Result{ExitCode: -1, Termination: process.TerminationProcessGroupGone}, nil
		}
		require.NoError(t, os.WriteFile(p.LogFile, []byte("agent output\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(p.Dir, "fix.txt"), []byte("fixed"), 0o644))
		gitIn(t, p.Dir, "add", "fix.txt")
		gitIn(t, p.Dir, "commit", "-m", "Fix lint")
		head := gitIn(t, p.Dir, "rev-parse", "HEAD")
		require.NoError(t, os.WriteFile(filepath.Join(p.Dir, "notes.txt"), []byte("left behind"), 0o644))
		report := `{"outcome":"complete","summary":"Fixed lint","outputs":{"commit":{"sha":"` + head + `","subject":"Fix lint"}}}`
		return process.Result{Termination: process.TerminationProcessGroupGone}, os.WriteFile(p.Env["KONTORA_RESULT_FILE"], []byte(report), 0o600)
	}
	before := h.readTask("tst-src.md")
	preview, err := d.PreviewFollowUp(context.Background(), inPlaceRequest("lint"))
	require.NoError(t, err)
	req := inPlaceRequest("lint")
	req.PreviewToken = preview.PreviewToken
	result, err := d.StartFollowUp(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "tst-src", result.ID)
	require.NotEmpty(t, result.Action)

	var p RunnerParams
	select {
	case p = <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("action did not start: " + h.readTask("tst-src.md").Body)
	}
	assert.Equal(t, wt, p.Dir)
	assert.Contains(t, p.Args[len(p.Args)-1], "Fix lint in the reviewed change.")
	assert.Equal(t, result.Action, p.Env["KONTORA_WORKFLOW_EXECUTION_ID"])
	held := h.readTask("tst-src.md")
	require.NotNil(t, held.ActionRun)
	assert.Equal(t, ticket.ActionRunning, held.ActionRun.State)
	assert.Equal(t, preview.Head, held.ActionRun.Head)

	// Every competing lifecycle operation is refused while the action runs.
	svc := d.buildService()
	_, reviewErr := app.ReviewRevision(held)
	assert.ErrorIs(t, reviewErr, app.ErrInvalidState)
	assert.ErrorIs(t, d.RetryTicket("tst-src"), web.ErrInvalidState)
	assert.ErrorIs(t, d.MoveTicket("tst-src", string(ticket.StatusDone)), web.ErrInvalidState)
	assert.ErrorIs(t, d.DeleteTicket("tst-src"), web.ErrInvalidState)
	_, err = svc.SetStatus("tst-src", ticket.StatusTodo)
	assert.ErrorIs(t, err, app.ErrInvalidState)
	assert.ErrorIs(t, d.UpdateTicket("tst-src", web.UpdateTicketRequest{Branch: new("other")}), web.ErrInvalidState)
	second, err := d.PreviewFollowUp(context.Background(), inPlaceRequest("again"))
	require.NoError(t, err)
	assert.Contains(t, second.Blockers[0], "already holds")
	d.mu.Lock()
	d.cleanupWorktreeLocked(testLogger(t), held, "")
	d.mu.Unlock()
	assert.DirExists(t, wt, "cleanup cannot remove a reserved checkout")

	close(release)
	var done *ticket.Ticket
	require.Eventually(t, func() bool {
		done = h.readTask("tst-src.md")
		return done.ActionRun == nil
	}, 10*time.Second, 50*time.Millisecond)
	assert.Equal(t, ticket.StatusHumanReview, done.Status)
	require.Len(t, done.History, len(before.History)+1)
	assert.Equal(t, before.History, done.History[:len(before.History)], "the original history stays")
	entry := done.History[len(done.History)-1]
	assert.Equal(t, ticket.KindAction, entry.Kind)
	assert.Equal(t, ticket.RunOutcomeComplete, entry.RunOutcome)
	assert.Equal(t, "Fixed lint", entry.Summary)
	require.NotNil(t, entry.Outputs)
	require.NotNil(t, entry.Action)
	assert.Equal(t, result.Action, entry.Action.ID)
	assert.Equal(t, preview.Head, entry.Action.Head)
	assert.Equal(t, entry.Outputs.Commit.SHA, entry.Action.ResultHead)
	assert.True(t, entry.Action.Dirty)
	assert.DirExists(t, wt, "the checkout is kept")
	assert.Contains(t, done.Body, "HEAD was "+shortSHA(preview.Head))
	assert.Empty(t, selectDelivery(done, &ticket.GraphState{ExecutionID: result.Action}, nil), "an action is not workflow delivery evidence")
	log, err := d.TicketActionLog("tst-src", result.Action)
	require.NoError(t, err)
	assert.Equal(t, "agent output\n", log)
	_, err = d.TicketActionLog("tst-src", "act-0000000000000000")
	assert.ErrorIs(t, err, web.ErrLogNotFound)
}

func TestInPlaceActionUncertainExitKeepsTheReservation(t *testing.T) {
	f := startFollowUpFixture(t)
	d, h := f.d, f.h
	f.action = func(context.Context, RunnerParams) (process.Result, error) {
		return process.Result{ExitCode: -1}, process.ErrTerminationUncertain
	}
	preview, err := d.PreviewFollowUp(context.Background(), inPlaceRequest("lint"))
	require.NoError(t, err)
	require.Empty(t, preview.Blockers)
	req := inPlaceRequest("lint")
	req.PreviewToken = preview.PreviewToken
	result, err := d.StartFollowUp(context.Background(), req)
	require.NoError(t, err)
	var held *ticket.Ticket
	require.Eventually(t, func() bool {
		held = h.readTask("tst-src.md")
		return held.ActionRun != nil && held.ActionRun.State == ticket.ActionRecoveryRequired
	}, 10*time.Second, 50*time.Millisecond)
	usedSlots := func() int {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.sem.used
	}
	assert.Equal(t, 1, usedSlots(), "an agent that may still run keeps its slot")
	assert.Equal(t, 1, d.RunningAgents())
	assert.ErrorIs(t, d.RetryTicket("tst-src"), web.ErrInvalidState)
	assert.ErrorIs(t, d.StopTicketAction(context.Background(), "tst-src", result.Action), web.ErrInvalidState)
	require.NoError(t, d.ReleaseTicketAction(context.Background(), "tst-src", result.Action))
	assert.Zero(t, usedSlots())
	assert.Zero(t, d.RunningAgents())
	released := h.readTask("tst-src.md")
	require.Nil(t, released.ActionRun)
	entry := released.History[len(released.History)-1]
	assert.Equal(t, ticket.RunOutcomeFailed, entry.RunOutcome)
	assert.Contains(t, entry.OutcomeReason, "operator confirmed")
}

func TestInPlaceActionStop(t *testing.T) {
	f := startFollowUpFixture(t)
	d, h := f.d, f.h
	started := make(chan struct{})
	f.action = func(ctx context.Context, _ RunnerParams) (process.Result, error) {
		close(started)
		<-ctx.Done()
		return process.Result{ExitCode: -1, Termination: process.TerminationProcessGroupGone}, nil
	}
	preview, err := d.PreviewFollowUp(context.Background(), inPlaceRequest("lint"))
	require.NoError(t, err)
	req := inPlaceRequest("lint")
	req.PreviewToken = preview.PreviewToken
	result, err := d.StartFollowUp(context.Background(), req)
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("action did not start")
	}
	require.NoError(t, d.StopTicketAction(context.Background(), "tst-src", result.Action))
	var done *ticket.Ticket
	require.Eventually(t, func() bool {
		done = h.readTask("tst-src.md")
		return done.ActionRun == nil
	}, 10*time.Second, 50*time.Millisecond)
	entry := done.History[len(done.History)-1]
	assert.Equal(t, ticket.RunOutcomeFailed, entry.RunOutcome)
	assert.Equal(t, "stopped by the operator", entry.OutcomeReason)
	d.mu.Lock()
	assert.Zero(t, d.sem.used, "the agent slot is released")
	d.mu.Unlock()
}

// actionRecoveryTicket is a reviewed ticket an earlier daemon reserved.
func actionRecoveryTicket(h *testHarness, state string) string {
	return strings.Replace(h.taskMD("tst-act", "human_review", "one-stage"), "created:", `action_run:
  id: act-00000000000000aa
  template: fixup
  agent: agent1
  state: `+state+`
  instance: test-instance
  invocation: inv-act
  repository: /nonexistent/.git
  worktree: /nonexistent/wt
  branch: kontora/tst-act
  head: `+strings.Repeat("a", 40)+`
  started_at: 2026-01-01T00:00:00Z
created:`, 1)
}

func TestTicketActionRecoveryBeforePickup(t *testing.T) {
	for _, tc := range []struct {
		name, state  string
		terminal     bool
		windowAlive  bool
		result       string
		wantOutcome  ticket.RunOutcome
		wantReason   string
		wantReserved bool
		wantStatus   ticket.Status
	}{
		{name: "reserved never started", state: ticket.ActionReserved, wantOutcome: ticket.RunOutcomeFailed, wantReason: "before the action started", wantStatus: ticket.StatusHumanReview},
		{name: "offline result replayed", state: ticket.ActionRunning, terminal: true, result: `{"outcome":"complete","summary":"done offline"}`, wantOutcome: ticket.RunOutcomeComplete, wantStatus: ticket.StatusHumanReview},
		{name: "window gone without result", state: ticket.ActionRunning, terminal: true, wantOutcome: ticket.RunOutcomeFailed, wantReason: "daemon restart", wantStatus: ticket.StatusHumanReview},
		{name: "live window is stopped first", state: ticket.ActionRunning, terminal: true, windowAlive: true, wantOutcome: ticket.RunOutcomeFailed, wantReason: "daemon restart", wantStatus: ticket.StatusHumanReview},
		{name: "unknown terminal keeps the reservation", state: ticket.ActionRunning, wantReserved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := followUpConfig(h)
			h.writeTicket("tst-act.md", actionRecoveryTicket(h, tc.state))
			paths := actionPathsFor(cfg, "tst-act", "act-00000000000000aa")
			require.NoError(t, os.MkdirAll(paths.dir, 0o700))
			if tc.terminal {
				require.NoError(t, os.WriteFile(paths.terminal, []byte(`{"session_id":"$1","window_id":"@9","pane_id":"%9"}`), 0o600))
			}
			if tc.result != "" {
				require.NoError(t, os.WriteFile(paths.result, []byte(tc.result), 0o600))
			}
			d := h.newDaemon(cfg)
			alive, killed := tc.windowAlive, false
			d.windows.inspectIdentity = func(tmux.WindowIdentity) (bool, error) { return alive, nil }
			d.windows.killIdentity = func(tmux.WindowIdentity) error { killed, alive = true, false; return nil }
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			var got *ticket.Ticket
			require.Eventually(t, func() bool {
				got = h.readTask("tst-act.md")
				return got.ActionRun == nil || got.ActionRun.State == ticket.ActionRecoveryRequired
			}, 10*time.Second, 50*time.Millisecond)
			cancel()
			require.NoError(t, <-errCh)
			assert.Equal(t, tc.windowAlive, killed)
			if tc.wantReserved {
				require.NotNil(t, got.ActionRun)
				assert.Contains(t, got.ActionRun.Error, "no terminal was recorded")
				assert.Empty(t, got.History)
				return
			}
			require.Nil(t, got.ActionRun)
			assert.Equal(t, tc.wantStatus, got.Status)
			require.Len(t, got.History, 1, "one result, no relaunch")
			assert.Equal(t, tc.wantOutcome, got.History[0].RunOutcome)
			assert.Contains(t, got.History[0].OutcomeReason, tc.wantReason)

			// A second restart finds no reservation and records nothing more.
			d2 := h.newDaemon(cfg)
			ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel2()
			go func() { errCh <- d2.Run(ctx2) }()
			time.Sleep(300 * time.Millisecond)
			cancel2()
			require.NoError(t, <-errCh)
			assert.Len(t, h.readTask("tst-act.md").History, 1)
		})
	}
}

func TestInPlaceActionRacesLifecycleChanges(t *testing.T) {
	for i := range 3 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			f := startFollowUpFixture(t)
			d, h := f.d, f.h
			f.action = func(_ context.Context, p RunnerParams) (process.Result, error) {
				return process.Result{Termination: process.TerminationProcessGroupGone},
					os.WriteFile(p.Env["KONTORA_RESULT_FILE"], []byte(`{"outcome":"complete","summary":"ok"}`), 0o600)
			}
			preview, err := d.PreviewFollowUp(context.Background(), inPlaceRequest("lint"))
			require.NoError(t, err)
			req := inPlaceRequest("lint")
			req.PreviewToken = preview.PreviewToken
			actionErr, moveErr, retryErr := make(chan error, 1), make(chan error, 1), make(chan error, 1)
			go func() { _, err := d.StartFollowUp(context.Background(), req); actionErr <- err }()
			go func() { moveErr <- d.MoveTicket("tst-src", string(ticket.StatusDone)) }()
			go func() { retryErr <- d.RetryTicket("tst-src") }()
			action, move, retry := <-actionErr, <-moveErr, <-retryErr
			if action == nil {
				assert.Error(t, move, "the reservation refuses a move")
				assert.Error(t, retry, "the reservation refuses a retry")
			} else {
				assert.ErrorIs(t, action, web.ErrInvalidState)
				assert.True(t, move == nil || retry == nil, "the action lost to a lifecycle change")
			}
			require.Eventually(t, func() bool { return h.readTask("tst-src.md").ActionRun == nil }, 10*time.Second, 50*time.Millisecond)
		})
	}
}
