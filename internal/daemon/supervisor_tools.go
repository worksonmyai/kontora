package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const (
	supervisorURLEnv   = "KONTORA_SUPERVISOR_URL"
	supervisorTokenEnv = "KONTORA_SUPERVISOR_TOKEN"
	maxReceipts        = 200
)

// SupervisorPullRequests finds and opens the epic's one pull request.
type SupervisorPullRequests interface {
	Find(ctx context.Context, dir, repository, head, base string) (string, error)
	Create(ctx context.Context, dir, repository, head, base, title, body string) (string, error)
}

// WithSupervisorPullRequests replaces the gh-based pull request client.
func WithSupervisorPullRequests(prs SupervisorPullRequests) Option {
	return func(d *Daemon) { d.supervisorPullRequests = prs }
}

type ghPullRequests struct{}

func (ghPullRequests) Find(ctx context.Context, dir, repository, head, base string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "pr", "list", "-R", repository, "--head", head, "--base", base, "--state", "open", "--json", "url", "--jq", ".[0].url // empty")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("gh pr list: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func (ghPullRequests) Create(ctx context.Context, dir, repository, head, base, title, body string) (string, error) {
	f, err := os.CreateTemp("", "kontora-pr-*.md")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "gh", "pr", "create", "-R", repository, "--base", base, "--head", head, "--title", title, "--body-file", f.Name())
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("gh pr create: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

type supervisorCapability struct {
	epicID, invocationID string
}

func supervisorTokenKey(token string) [32]byte { return sha256.Sum256([]byte(token)) }

// supervisorToolEnv issues a credential bound to one epic invocation. Without a
// web listener the tools are unavailable and the CLI says so.
func (d *Daemon) supervisorToolEnv(epicID, invocationID string) map[string]string {
	env := map[string]string{supervisorURLEnv: "", supervisorTokenEnv: ""}
	addr := d.webAddr.Load()
	if addr == nil || *addr == "" {
		return env
	}
	token := web.SupervisorTokenPrefix + rand.Text()
	d.supervisorCapabilities.Store(supervisorTokenKey(token), supervisorCapability{epicID: epicID, invocationID: invocationID})
	env[supervisorURLEnv], env[supervisorTokenEnv] = "http://"+assistantLoopbackAddr(*addr), token
	return env
}

func (d *Daemon) revokeSupervisorTools(epicID string) {
	d.supervisorCapabilities.Range(func(key, value any) bool {
		if value.(supervisorCapability).epicID == epicID {
			d.supervisorCapabilities.Delete(key)
		}
		return true
	})
}

func (d *Daemon) CheckSupervisorToken(token string) bool {
	_, ok := d.supervisorCapabilities.Load(supervisorTokenKey(token))
	return ok
}

// supervisorCurrent checks the current invocation before every operation.
func (d *Daemon) supervisorCurrent(token string, epic *ticket.Ticket) error {
	value, ok := d.supervisorCapabilities.Load(supervisorTokenKey(token))
	if !ok {
		return web.ErrSupervisorCredential
	}
	c := value.(supervisorCapability)
	if epic == nil || epic.ID != c.epicID || !epic.IsAgentEpic() || !epic.IsRunning() || epic.InvocationID != c.invocationID {
		return fmt.Errorf("%w: the supervisor invocation is no longer current", web.ErrSupervisorCredential)
	}
	return nil
}

func (d *Daemon) UseSupervisorTool(ctx context.Context, token string, req web.SupervisorToolRequest) (any, error) {
	value, ok := d.supervisorCapabilities.Load(supervisorTokenKey(token))
	if !ok {
		return nil, web.ErrSupervisorCredential
	}
	epicID := value.(supervisorCapability).epicID
	if req.Name != "inspect" && (req.RequestID == "" || len(req.RequestID) > 128) {
		return nil, fmt.Errorf("%w: request_id is required for %s", web.ErrInvalidState, req.Name)
	}
	args := toolArgs(req.Arguments)
	switch req.Name {
	case "inspect":
		return d.supervisorInspect(token, epicID)
	case "create":
		return d.supervisorCreate(ctx, token, epicID, req.RequestID, args)
	case "set-base":
		return d.supervisorChildWrite(token, epicID, req, args, setChildBase)
	case "start":
		return d.supervisorChildWrite(token, epicID, req, args, d.startChildLocked)
	case "takeover":
		return d.supervisorChildWrite(token, epicID, req, args, d.takeOverChildLocked)
	case "retry":
		return d.supervisorRetry(ctx, token, epicID, req, args)
	case "publish":
		return d.supervisorPublish(ctx, token, epicID, req, args)
	}
	return nil, fmt.Errorf("%w: unknown supervisor tool %q", web.ErrSupervisorDenied, req.Name)
}

type toolArgs map[string]any

func (a toolArgs) str(key string) string {
	s, _ := a[key].(string)
	return strings.TrimSpace(s)
}

func (a toolArgs) strs(key string) []string {
	raw, _ := a[key].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func toolDigest(name string, args toolArgs) string {
	data, _ := json.Marshal(args)
	sum := sha256.Sum256(append([]byte(name+"\x00"), data...))
	return hex.EncodeToString(sum[:8])
}

type supervisorToolResult struct {
	RequestID string `json:"request_id"`
	Operation string `json:"operation"`
	Target    string `json:"target,omitempty"`
	Result    string `json:"result"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

func receiptResult(r ticket.SupervisorReceipt, duplicate bool) supervisorToolResult {
	return supervisorToolResult{RequestID: r.RequestID, Operation: r.Operation, Target: r.Target, Result: r.Result, Duplicate: duplicate}
}

func (d *Daemon) supervisorInspect(token, epicID string) (any, error) {
	index, err := d.readTicketIndex()
	if err != nil {
		return nil, err
	}
	epic := index[epicID]
	if err := d.supervisorCurrent(token, epic); err != nil {
		return nil, err
	}
	type childInfo struct {
		ID, Title, Status, State, Stage, Pipeline, Branch, BaseBranch, LastError string
		Deps                                                                     []string
		NeverRan                                                                 bool
	}
	children := []childInfo{}
	for _, c := range epicChildren(index, epicID) {
		children = append(children, childInfo{ID: c.ID, Title: c.Title(), Status: string(c.Status),
			State: supervisorChildState(c, epicID, d.dependenciesReady(c, index)), Stage: c.Stage, Pipeline: c.Pipeline,
			Branch: c.Branch, BaseBranch: c.BaseBranch, LastError: c.LastError, Deps: c.Deps, NeverRan: c.NeverRan()})
	}
	return map[string]any{
		"epic":       map[string]any{"id": epic.ID, "title": epic.Title(), "path": epic.Path, "branch": epic.Branch, "base_branch": epic.BaseBranch},
		"children":   children,
		"supervisor": supervisorInfo(epic),
	}, nil
}

// beginReceiptLocked returns a finished receipt for a repeat, or records a
// pending one. A pending receipt means an earlier attempt may have applied.
func beginReceiptLocked(state *ticket.SupervisorState, requestID, name, target string, args toolArgs) (*ticket.SupervisorReceipt, bool, error) {
	digest := toolDigest(name, args)
	if r := state.Receipt(requestID); r != nil {
		if r.Digest != digest || r.Operation != name {
			return nil, false, fmt.Errorf("%w: request_id %s was used for a different operation", web.ErrInvalidState, requestID)
		}
		return r, r.Status == "done", nil
	}
	state.Receipts = append(state.Receipts, ticket.SupervisorReceipt{RequestID: requestID, Operation: name, Target: target,
		Digest: digest, Status: "pending", At: time.Now().UTC()})
	if over := len(state.Receipts) - maxReceipts; over > 0 {
		state.Receipts = slices.Delete(state.Receipts, 0, over)
	}
	return &state.Receipts[len(state.Receipts)-1], false, nil
}

func (d *Daemon) saveEpicState(repo app.MutationRepository, st *app.StoredTicket, state *ticket.SupervisorState) error {
	if err := setSupervisorState(st.Ticket, state); err != nil {
		return err
	}
	return repo.Save(st)
}

// ownChild re-reads the target and its current parent link before a write.
func ownChild(repo app.MutationRepository, epicID, childID string) (*app.StoredTicket, error) {
	if childID == "" {
		return nil, fmt.Errorf("%w: child is required", web.ErrInvalidState)
	}
	st, err := repo.Get(childID)
	if err != nil {
		return nil, err
	}
	if st.Ticket.Parent != epicID || st.Ticket.Kind == ticket.KindEpic {
		return nil, fmt.Errorf("%w: %s is not a child of epic %s", web.ErrSupervisorDenied, childID, epicID)
	}
	return st, nil
}

type childWrite func(repo app.MutationRepository, epic *app.StoredTicket, state *ticket.SupervisorState, child *app.StoredTicket, args toolArgs) (string, error)

func (d *Daemon) supervisorChildWrite(token, epicID string, req web.SupervisorToolRequest, args toolArgs, write childWrite) (any, error) {
	var out supervisorToolResult
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		epic, err := repo.Get(epicID)
		if err != nil {
			return err
		}
		if err := d.supervisorCurrent(token, epic.Ticket); err != nil {
			return err
		}
		childID := args.str("child")
		child, err := ownChild(repo, epicID, childID)
		if err != nil {
			return err
		}
		state := supervisorStateOf(epic.Ticket)
		receipt, done, err := beginReceiptLocked(state, req.RequestID, req.Name, childID, args)
		if err != nil {
			return err
		}
		if done {
			out = receiptResult(*receipt, true)
			return nil
		}
		if err := d.saveEpicState(repo, epic, state); err != nil {
			return err
		}
		result, err := write(repo, epic, state, child, args)
		if err != nil {
			state.Receipts = slices.DeleteFunc(state.Receipts, func(r ticket.SupervisorReceipt) bool { return r.RequestID == req.RequestID })
			if saveErr := d.saveEpicState(repo, epic, state); saveErr != nil {
				return errors.Join(err, saveErr)
			}
			return err
		}
		receipt = state.Receipt(req.RequestID)
		receipt.Status, receipt.Result = "done", result
		out = receiptResult(*receipt, false)
		return d.saveEpicState(repo, epic, state)
	})
	if err != nil {
		return nil, mapAppError(err)
	}
	d.broadcastTicketUpdateLocking(epicID)
	d.broadcastTicketUpdateLocking(args.str("child"))
	return out, nil
}

func setChildBase(repo app.MutationRepository, _ *app.StoredTicket, _ *ticket.SupervisorState, child *app.StoredTicket, args toolArgs) (string, error) {
	base := args.str("base")
	if base == "" || strings.HasPrefix(base, "-") || strings.ContainsAny(base, " \t\n\\") {
		return "", fmt.Errorf("%w: base must be a branch name", web.ErrInvalidState)
	}
	t := child.Ticket
	if t.BaseBranch == base {
		return "base already " + base, nil
	}
	if !t.NeverRan() {
		return "", fmt.Errorf("%w: %s already ran; set its base before first execution", web.ErrInvalidState, t.ID)
	}
	if err := t.SetField("base_branch", base); err != nil {
		return "", err
	}
	return "base set to " + base, repo.Save(child)
}

func (d *Daemon) startChildLocked(repo app.MutationRepository, _ *app.StoredTicket, _ *ticket.SupervisorState, child *app.StoredTicket, _ toolArgs) (string, error) {
	t := child.Ticket
	if t.IsRunning() || d.running[t.ID] != nil {
		return "already running", nil
	}
	if t.Status == ticket.StatusTodo && d.queued[t.ID] {
		return "already queued", nil
	}
	if err := validateTicketRunRequest(d.config(), t); err != nil {
		return "", err
	}
	if _, err := app.ApplyNotifyDefaults(d.config(), t); err != nil {
		return "", err
	}
	if err := t.SetField("status", string(ticket.StatusTodo)); err != nil {
		return "", err
	}
	if err := t.ClearSchedule(); err != nil {
		return "", err
	}
	if err := repo.Save(child); err != nil {
		return "", err
	}
	d.enqueue(t)
	return "started", nil
}

// childStoppedLocked refuses work that a run, a wait or recovery still owns.
func (d *Daemon) childStoppedLocked(t *ticket.Ticket) error {
	cfg := d.config()
	switch {
	case t.Status != ticket.StatusPaused:
		return fmt.Errorf("%w: %s is %s; only a stopped, failed child qualifies", web.ErrInvalidState, t.ID, t.Status)
	case d.supervisorBusyLocked(t.ID) || t.InvocationID != "":
		return fmt.Errorf("%w: %s may still be running", web.ErrInvalidState, t.ID)
	case t.HasWorkflowWaitAuthority() || workflowConditionJournalExists(cfg, t.ID):
		return fmt.Errorf("%w: %s has a workflow wait; leave it to the workflow", web.ErrInvalidState, t.ID)
	case t.LastError == "":
		return fmt.Errorf("%w: %s was paused by an operator, not by a failed run", web.ErrInvalidState, t.ID)
	}
	if _, err := os.Stat(executionPath(cfg, t.ID)); err == nil {
		return fmt.Errorf("%w: %s requires recovery; inspect it before acting", web.ErrInvalidState, t.ID)
	}
	return nil
}

func (d *Daemon) takeOverChildLocked(repo app.MutationRepository, epic *app.StoredTicket, state *ticket.SupervisorState, child *app.StoredTicket, args toolArgs) (string, error) {
	t := child.Ticket
	if slices.Contains(state.Takeovers, t.ID) && t.Status == ticket.StatusDone {
		return "already taken over", nil
	}
	if !slices.Contains(state.Retries, t.ID) {
		return "", fmt.Errorf("%w: take over %s only after its automatic retry also failed", web.ErrInvalidState, t.ID)
	}
	if err := d.childStoppedLocked(t); err != nil {
		return "", err
	}
	commit := args.str("commit")
	wt, err := worktree.FindWorktreeForBranch(expandTilde(epic.Ticket.Path), ticketBranch(d.config(), epic.Ticket))
	if err != nil || wt == "" {
		return "", fmt.Errorf("%w: epic worktree is unavailable", web.ErrInvalidState)
	}
	if commit == "" {
		return "", fmt.Errorf("%w: takeover requires the integrated commit", web.ErrInvalidState)
	}
	if _, err := gitOutput(wt, "merge-base", "--is-ancestor", commit, "HEAD"); err != nil {
		return "", fmt.Errorf("%w: commit %s is not in the epic head", web.ErrInvalidState, commit)
	}
	note := fmt.Sprintf("The epic supervisor took over this ticket after two failed runs and integrated its work in %s.", commit)
	if extra := args.str("note"); extra != "" {
		note += " " + extra
	}
	appendSystemNote(t, note)
	if err := t.SetField("status", string(ticket.StatusDone)); err != nil {
		return "", err
	}
	if err := t.SetField("last_error", ""); err != nil {
		return "", err
	}
	if err := t.SetField("completed_at", time.Now().UTC().Format(time.RFC3339)); err != nil {
		return "", err
	}
	if err := repo.Save(child); err != nil {
		return "", err
	}
	state.Takeovers = append(state.Takeovers, t.ID)
	return "taken over at " + commit, nil
}

// supervisorRetry consumes the one automatic retry before the retry runs, so a
// crash cannot grant a second one. A repeat of a pending request reconciles.
func (d *Daemon) supervisorRetry(ctx context.Context, token, epicID string, req web.SupervisorToolRequest, args toolArgs) (any, error) {
	childID := args.str("child")
	var out *supervisorToolResult
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		epic, err := repo.Get(epicID)
		if err != nil {
			return err
		}
		if err := d.supervisorCurrent(token, epic.Ticket); err != nil {
			return err
		}
		child, err := ownChild(repo, epicID, childID)
		if err != nil {
			return err
		}
		state := supervisorStateOf(epic.Ticket)
		interrupted := state.Receipt(req.RequestID) != nil
		receipt, done, err := beginReceiptLocked(state, req.RequestID, req.Name, childID, args)
		if err != nil {
			return err
		}
		if done {
			r := receiptResult(*receipt, true)
			out = &r
			return nil
		}
		pending := interrupted && slices.Contains(state.Retries, childID)
		// A retried child leaves paused or records another run, even when the
		// retried run already failed and paused again.
		if pending && (child.Ticket.Status != ticket.StatusPaused || len(child.Ticket.History) > receipt.Runs) {
			receipt.Status, receipt.Result = "done", "retried"
			r := receiptResult(*receipt, false)
			out = &r
			return d.saveEpicState(repo, epic, state)
		}
		if !pending && slices.Contains(state.Retries, childID) {
			return fmt.Errorf("%w: %s already used its automatic retry; take it over or ask the operator", web.ErrInvalidState, childID)
		}
		if err := d.childStoppedLocked(child.Ticket); err != nil {
			return err
		}
		if !pending {
			state.Retries = append(state.Retries, childID)
			receipt.Runs = len(child.Ticket.History)
		}
		return d.saveEpicState(repo, epic, state)
	})
	if err != nil {
		return nil, mapAppError(err)
	}
	if out != nil {
		return *out, nil
	}
	retryErr := d.retryTicketRequest(ctx, childID, true)
	var result supervisorToolResult
	err = d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		epic, err := repo.Get(epicID)
		if err != nil {
			return err
		}
		state := supervisorStateOf(epic.Ticket)
		receipt := state.Receipt(req.RequestID)
		if receipt == nil {
			return fmt.Errorf("retry receipt disappeared")
		}
		if retryErr != nil {
			// The child stayed unchanged, so the allowance is not used.
			state.Retries = slices.DeleteFunc(state.Retries, func(id string) bool { return id == childID })
			state.Receipts = slices.DeleteFunc(state.Receipts, func(r ticket.SupervisorReceipt) bool { return r.RequestID == req.RequestID })
			return d.saveEpicState(repo, epic, state)
		}
		receipt.Status, receipt.Result = "done", "retried"
		result = receiptResult(*receipt, false)
		return d.saveEpicState(repo, epic, state)
	})
	if retryErr != nil {
		return nil, retryErr
	}
	if err != nil {
		return nil, mapAppError(err)
	}
	d.broadcastTicketUpdateLocking(epicID)
	return result, nil
}

func (d *Daemon) supervisorCreate(ctx context.Context, token, epicID, requestID string, args toolArgs) (any, error) {
	cfg := d.config()
	title := args.str("title")
	if title == "" {
		return nil, fmt.Errorf("%w: title is required", web.ErrInvalidState)
	}
	epic, err := ticket.ParseFile(filepath.Join(expandTilde(cfg.TicketsDir), epicID+".md"))
	if err != nil {
		return nil, err
	}
	if err := d.supervisorCurrent(token, epic); err != nil {
		return nil, err
	}
	// A pending receipt names the ID an interrupted attempt reserved.
	id := ""
	if r := epic.SupervisorState.Receipt(requestID); r != nil {
		id = r.Target
	}
	prepared, err := cli.PrepareNewTicket(cfg, cli.NewOpts{ID: id, Path: epic.Path, Status: string(ticket.StatusOpen),
		Title: title, Body: args.str("body"), BaseBranch: args.str("base"), Parent: epicID, NoEdit: true})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", web.ErrInvalidState, mapAppError(err))
	}
	child, err := ticket.ParseBytes(prepared.Data)
	if err != nil {
		return nil, err
	}
	if deps := args.strs("deps"); len(deps) > 0 {
		if err := child.SetField("deps", deps); err != nil {
			return nil, err
		}
	}
	data, err := child.Marshal()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(expandTilde(cfg.TicketsDir), prepared.ID+".md")
	var out supervisorToolResult
	err = d.withTicketMutationScope(ctx, notify.OriginDaemon, func(repo app.MutationRepository) error {
		epicSt, err := repo.Get(epicID)
		if err != nil {
			return err
		}
		if err := d.supervisorCurrent(token, epicSt.Ticket); err != nil {
			return err
		}
		state := supervisorStateOf(epicSt.Ticket)
		receipt, done, err := beginReceiptLocked(state, requestID, "create", prepared.ID, args)
		if err != nil {
			return err
		}
		if done {
			out = receiptResult(*receipt, true)
			return nil
		}
		if receipt.Target != prepared.ID {
			return fmt.Errorf("%w: retry the create request", web.ErrInvalidState)
		}
		if existing, err := repo.Get(prepared.ID); err == nil {
			if existing.Ticket.Parent != epicID {
				return fmt.Errorf("%w: ticket %s exists outside this epic", web.ErrSupervisorDenied, prepared.ID)
			}
		} else {
			for _, dep := range child.Deps {
				if _, err := ownChild(repo, epicID, dep); err != nil {
					return fmt.Errorf("dependency %s: %w", dep, err)
				}
			}
			if err := prepared.ValidateParent(epicSt.Ticket); err != nil {
				return err
			}
			if err := d.saveEpicState(repo, epicSt, state); err != nil {
				return err
			}
			if _, err := d.publishNewTicketLocked(ctx, child, path, data, notify.OriginDaemon, event.PluginWrite{}); err != nil {
				return err
			}
			d.rederiveParentEpicLocked(child, epicPluginChange{})
		}
		receipt = state.Receipt(requestID)
		receipt.Status, receipt.Result = "done", "created "+prepared.ID
		out = receiptResult(*receipt, false)
		return d.saveEpicState(repo, epicSt, state)
	})
	if err != nil {
		return nil, mapAppError(err)
	}
	d.broadcastTicketUpdateLocking(prepared.ID)
	d.broadcastTicketUpdateLocking(epicID)
	return out, nil
}

// supervisorPublish pushes the epic branch and reuses or opens the one pull
// request, only for the operator's recorded decision and destination.
func (d *Daemon) supervisorPublish(ctx context.Context, token, epicID string, req web.SupervisorToolRequest, args toolArgs) (any, error) {
	title, body := args.str("title"), args.str("body")
	if title == "" || body == "" {
		return nil, fmt.Errorf("%w: publish requires title and body", web.ErrInvalidState)
	}
	cfg := d.config()
	var pub ticket.SupervisorPublication
	var wt, branch string
	var out *supervisorToolResult
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		epic, err := repo.Get(epicID)
		if err != nil {
			return err
		}
		if err := d.supervisorCurrent(token, epic.Ticket); err != nil {
			return err
		}
		state := supervisorStateOf(epic.Ticket)
		if p := state.Publication; p == nil || p.Decision != publicationPullRequest {
			return fmt.Errorf("%w: no pull_request publication decision is recorded; keep the result local", web.ErrSupervisorDenied)
		}
		branch = ticketBranch(cfg, epic.Ticket)
		pub = *state.Publication
		if pub.Head != branch {
			return fmt.Errorf("%w: the approved head %s is not the epic branch %s", web.ErrSupervisorDenied, pub.Head, branch)
		}
		receipt, done, err := beginReceiptLocked(state, req.RequestID, req.Name, pub.Repository, args)
		if err != nil {
			return err
		}
		if done {
			r := receiptResult(*receipt, true)
			out = &r
			return nil
		}
		return d.saveEpicState(repo, epic, state)
	})
	if err != nil {
		return nil, mapAppError(err)
	}
	if out != nil {
		return *out, nil
	}
	if err := d.epicCompletionError(epicID); err != nil {
		return nil, fmt.Errorf("%w: %w", web.ErrSupervisorDenied, err)
	}
	epic, err := ticket.ParseFile(filepath.Join(expandTilde(cfg.TicketsDir), epicID+".md"))
	if err != nil {
		return nil, err
	}
	if wt, err = worktree.FindWorktreeForBranch(expandTilde(epic.Path), branch); err != nil || wt == "" {
		return nil, fmt.Errorf("%w: epic worktree is unavailable", web.ErrInvalidState)
	}
	if err := checkPublicationRemote(wt, pub); err != nil {
		return nil, fmt.Errorf("%w: %w", web.ErrSupervisorDenied, err)
	}
	head, err := gitOutput(wt, "rev-parse", "--verify", branch+"^{commit}")
	if err != nil {
		return nil, err
	}
	if _, err := gitOutput(wt, "push", "-u", pub.Remote, branch+":refs/heads/"+branch); err != nil {
		return nil, err
	}
	prs := d.supervisorPullRequests
	if prs == nil {
		prs = ghPullRequests{}
	}
	url := pub.PullRequest
	if url == "" {
		if url, err = prs.Find(ctx, wt, pub.Repository, pub.Head, pub.Base); err != nil {
			return nil, err
		}
	}
	if url == "" {
		if url, err = prs.Create(ctx, wt, pub.Repository, pub.Head, pub.Base, title, body); err != nil {
			return nil, err
		}
	}
	var result supervisorToolResult
	err = d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		epic, err := repo.Get(epicID)
		if err != nil {
			return err
		}
		state := supervisorStateOf(epic.Ticket)
		if state.Publication != nil && samePublicationDestination(state.Publication, &pub) {
			state.Publication.PullRequest, state.Publication.Pushed = url, head
		}
		receipt := state.Receipt(req.RequestID)
		if receipt == nil {
			return fmt.Errorf("publish receipt disappeared")
		}
		receipt.Status, receipt.Result = "done", url
		result = receiptResult(*receipt, false)
		return d.saveEpicState(repo, epic, state)
	})
	if err != nil {
		return nil, mapAppError(err)
	}
	d.broadcastTicketUpdateLocking(epicID)
	return result, nil
}

// checkPublicationRemote requires the remote to still point at the approved
// repository, at the URL the operator saw when recording the decision.
func checkPublicationRemote(wt string, pub ticket.SupervisorPublication) error {
	url, err := gitOutput(wt, "remote", "get-url", pub.Remote)
	if err != nil {
		return fmt.Errorf("remote %s: %w", pub.Remote, err)
	}
	if url != pub.RemoteURL {
		return fmt.Errorf("remote %s points at %s, not %q recorded with the publication decision; ask the operator to record it again", pub.Remote, url, pub.RemoteURL)
	}
	if !remoteMatchesRepository(url, pub.Repository) {
		return fmt.Errorf("remote %s points at %s, not the approved repository %s", pub.Remote, url, pub.Repository)
	}
	return nil
}

func remoteMatchesRepository(url, repository string) bool {
	path := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(url), "/"), ".git")
	want := strings.ToLower(repository)
	path = strings.ToLower(path)
	return path == want || strings.HasSuffix(path, "/"+want) || strings.HasSuffix(path, ":"+want)
}
