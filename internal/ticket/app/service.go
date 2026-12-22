package app

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
)

var (
	ErrNotFound     = errors.New("ticket not found")
	ErrInvalidState = errors.New("invalid state transition")
	ErrUnknownAgent = errors.New("unknown agent")
)

// builtinSetStatuses lists the statuses that SetStatus accepts. StatusArchived
// is deliberately excluded: archived is terminal and may only be reached via the
// archive command or a direct file edit, not WebUI/API moves.
var builtinSetStatuses = map[ticket.Status]bool{
	ticket.StatusOpen:        true,
	ticket.StatusTodo:        true,
	ticket.StatusPaused:      true,
	ticket.StatusHumanReview: true,
	ticket.StatusDone:        true,
	ticket.StatusCancelled:   true,
}

// closedStatuses are the statuses a ticket reaches when its work is over.
var closedStatuses = map[ticket.Status]bool{
	ticket.StatusDone:      true,
	ticket.StatusCancelled: true,
	ticket.StatusArchived:  true,
}

// ConfigFunc returns the config to use for the current call. The daemon passes
// its own accessor so the service follows a config reload; callers with a fixed
// config pass Static.
type ConfigFunc func() *config.Config

// Static wraps a fixed config as a ConfigFunc.
func Static(cfg *config.Config) ConfigFunc {
	return func() *config.Config { return cfg }
}

// Service owns ticket use-cases: mutations, projection, and listing.
type Service struct {
	cfg     ConfigFunc
	repo    Repository
	runtime RuntimeHooks
	// validateExecution is set only on a call-local service, never the shared one.
	validateExecution func(*ticket.Ticket) error
}

// New creates a Service.
func New(cfg ConfigFunc, repo Repository, runtime RuntimeHooks) *Service {
	return &Service{cfg: cfg, repo: detachedRepository{repo}, runtime: runtime}
}

// Get retrieves a single ticket by ID (supports prefix matching).
func (s *Service) Get(id string, opts GetOptions) (View, error) {
	resolved, err := s.repo.Resolve(id)
	if err != nil {
		return View{}, err
	}
	st, err := s.repo.Get(resolved)
	if err != nil {
		return View{}, err
	}
	return BuildView(s.cfg(), st.Ticket, opts.IncludeBody), nil
}

// List returns views of all valid tickets. Markdown files that parse but do not
// declare an id are treated as non-ticket notes and remain hidden.
func (s *Service) List(_ ListOptions) ([]View, error) {
	stored, err := s.repo.List()
	if err != nil {
		return nil, err
	}
	cfg := s.cfg()
	var views []View
	for _, st := range stored {
		if st.Ticket.ID == "" {
			continue
		}
		views = append(views, BuildView(cfg, st.Ticket, false))
	}
	return views, nil
}

func (s *Service) isValidSetStatus(status ticket.Status) bool {
	if builtinSetStatuses[status] {
		return true
	}
	return s.cfg().IsCustomStatus(string(status))
}

// refuseEpic protects passive epics from manual lifecycle changes. Agent epics
// use ordinary lifecycle operations; their status is not derived.
func refuseEpic(t *ticket.Ticket, id, verb string) error {
	if !t.IsPassiveEpic() {
		return nil
	}
	return fmt.Errorf("%w: cannot %s epic %s, its status is derived from its children", ErrInvalidState, verb, id)
}

// SetStatus changes a ticket's status with validation.
func (s *Service) SetStatus(id string, status ticket.Status) (Result, error) {
	return mutate(s, func(scoped *Service) (Result, error) { return scoped.setStatus(id, status) })
}

// ReviewRevision binds the outcome to the entire ticket, including frontmatter
// that the detail response does not display.
func ReviewRevision(t *ticket.Ticket) (string, error) {
	switch {
	case t.HasOwnershipMetadata():
		return "", fmt.Errorf("%w: ticket %s is managed", ErrInvalidState, t.ID)
	case t.Status != ticket.StatusHumanReview || strings.TrimSpace(t.FinalSummary) == "":
		return "", fmt.Errorf("%w: ticket %s must be in Human review and have a Final Outcome", ErrInvalidState, t.ID)
	case t.InvocationID != "" || t.GraphState != nil && t.GraphState.Continuation:
		return "", fmt.Errorf("%w: execution or a workflow wait owns ticket %s", ErrInvalidState, t.ID)
	}
	if err := refuseAction(t, "complete the review of"); err != nil {
		return "", err
	}
	if err := validateStatusMove(t, t.ID, ticket.StatusDone); err != nil {
		return "", err
	}
	data, err := t.Marshal()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// CheckReviewPrecondition validates an optional expected revision against the
// repository's save-time reread, before it applies the proposed change.
func (st *StoredTicket) CheckReviewPrecondition(current *ticket.Ticket) error {
	if st.ExpectedReviewRevision == "" {
		return nil
	}
	return checkReviewRevision(current, st.ExpectedReviewRevision)
}

func checkReviewRevision(t *ticket.Ticket, expected string) error {
	revision, err := ReviewRevision(t)
	if err != nil {
		return err
	}
	if revision != expected {
		return fmt.Errorf("%w: ticket %s changed; inspect the Final Outcome again", ErrInvalidState, t.ID)
	}
	return nil
}

// CompleteReview checks the exact stored ticket and daemon execution state in
// the same mutation scope as the Done transition.
func (s *Service) CompleteReview(id, expected string, checkExecution func(*ticket.Ticket) error) (Result, error) {
	return mutate(s, func(scoped *Service) (Result, error) {
		st, err := scoped.mutationTicket(id)
		if err != nil {
			return Result{}, err
		}
		if err := checkReviewRevision(st.Ticket, expected); err != nil {
			return Result{}, err
		}
		if checkExecution != nil {
			if err := checkExecution(st.Ticket); err != nil {
				return Result{}, err
			}
		}
		st.ExpectedReviewRevision = expected
		// Cancellation after unlock could stop a run started by a later Retry.
		return scoped.applyStatus(st, id, ticket.StatusDone, false)
	})
}

// refuseAction blocks lifecycle changes while an in-place action holds the ticket.
func refuseAction(t *ticket.Ticket, verb string) error {
	if err := ticket.RefuseActionRun(t, verb); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidState, err)
	}
	return nil
}

func validateStatusMove(t *ticket.Ticket, resolved string, status ticket.Status) error {
	if err := refuseEpic(t, resolved, "move"); err != nil {
		return err
	}
	if err := refuseAction(t, "move"); err != nil {
		return err
	}

	hasWait := t.HasWorkflowWaitAuthority()
	if hasWait && status != ticket.StatusPaused && status != ticket.StatusCancelled {
		return fmt.Errorf("%w: workflow wait owns the next transition; use pause, retry, cancel, or workflow-restart", ErrInvalidState)
	}
	if t.Status == status && (!hasWait || status != ticket.StatusPaused || t.GraphState.Wait == nil || t.GraphState.Wait.Disarmed) {
		return fmt.Errorf("%w: ticket %s is already %s", ErrInvalidState, resolved, status)
	}

	// Archived is terminal: the archive sweep and a direct file edit are the only
	// ways in, and there is no way back out through a move.
	if t.Status == ticket.StatusArchived {
		return fmt.Errorf("%w: ticket %s is archived", ErrInvalidState, resolved)
	}

	// Paused means "a run was stopped and parked". A ticket that already closed
	// has no run to stop, so the move would write a status the daemon never
	// produces; retry is the way back from done or cancelled.
	if status == ticket.StatusPaused && closedStatuses[t.Status] {
		return fmt.Errorf("%w: cannot pause ticket %s in status %s (use retry to reopen it)", ErrInvalidState, resolved, t.Status)
	}
	return nil
}

func (s *Service) setStatus(id string, status ticket.Status) (Result, error) {
	if !s.isValidSetStatus(status) {
		return Result{}, fmt.Errorf("invalid status %q", status)
	}

	resolved, err := s.repo.Resolve(id)
	if err != nil {
		return Result{}, err
	}
	st, err := s.mutationTicket(resolved)
	if err != nil {
		return Result{}, err
	}
	return s.applyStatus(st, resolved, status, true)
}

func (s *Service) applyStatus(st *StoredTicket, resolved string, status ticket.Status, cancelRunning bool) (Result, error) {
	if err := validateStatusMove(st.Ticket, resolved, status); err != nil {
		return Result{}, err
	}

	switch string(status) {
	case string(ticket.StatusPaused):
		if _, err := PauseWorkflowWait(st.Ticket); err != nil {
			return Result{}, err
		}
	case string(ticket.StatusCancelled):
		if err := cancelWorkflowWait(st.Ticket); err != nil {
			return Result{}, err
		}
	}
	if status == ticket.StatusTodo {
		if err := ValidateWorkflowReentry(s.cfg(), st.Ticket); err != nil {
			return Result{}, err
		}
		if _, err := ApplyNotifyDefaults(s.cfg(), st.Ticket); err != nil {
			return Result{}, err
		}
	}

	if err := st.Ticket.SetField("kontora", true); err != nil {
		return Result{}, fmt.Errorf("setting kontora: %w", err)
	}
	if err := st.Ticket.SetField("status", string(status)); err != nil {
		return Result{}, fmt.Errorf("setting status: %w", err)
	}
	if err := st.Ticket.SetField("last_error", ""); err != nil {
		return Result{}, fmt.Errorf("clearing last_error: %w", err)
	}
	// A user who moves the ticket somewhere else decides where it belongs. Leaving
	// the marker set would let a later pickup run the pending annotations and then
	// restore the status the ticket had before the park, overriding this move.
	if err := st.Ticket.SetField("annotation_return_status", ""); err != nil {
		return Result{}, fmt.Errorf("clearing annotation_return_status: %w", err)
	}
	// A schedule only means "move this open ticket to todo later". A move
	// anywhere else answers that already, so leaving the timestamp behind would
	// have the daemon promote the ticket a second time.
	if status != ticket.StatusOpen {
		if err := st.Ticket.ClearSchedule(); err != nil {
			return Result{}, fmt.Errorf("clearing %s: %w", ticket.FieldScheduledAt, err)
		}
	}

	if status == ticket.StatusDone {
		now := time.Now().UTC()
		if err := st.Ticket.SetField("completed_at", now); err != nil {
			return Result{}, fmt.Errorf("setting completed_at: %w", err)
		}
	}

	if err := s.repo.Save(st); err != nil {
		return Result{}, err
	}

	// Stop any running agent (and its tmux window). SetStatus only moves a
	// ticket to non-running statuses, so an in_progress ticket being moved
	// must have its agent torn down. The status was saved as a daemon
	// self-write, so the file watcher won't fire to do this for us. No-op
	// when nothing is running.
	if cancelRunning {
		s.runtime.Cancel(resolved)
	}

	// A ticket that just reached a terminal status releases whatever waited on
	// it; one that left a terminal status blocks its dependents again.
	s.runtime.ReconcileDependencies(resolved)
	s.runtime.BroadcastUpdated(resolved)
	return Result{ID: resolved, Status: string(status)}, nil
}

// Retry resets a ticket to todo with attempt=0 for re-processing.
func (s *Service) Retry(id string) (Result, error) {
	return s.RetryWithSetup(id, nil)
}

// RetryWithSetup lets the daemon settle interrupted work under the same lock as Retry.
// Setup runs after validation and may update the stored ticket before Retry applies.
func (s *Service) RetryWithSetup(id string, setup func(MutationRepository, *StoredTicket) error) (Result, error) {
	resolved, err := s.repo.Resolve(id)
	if err != nil {
		return Result{}, err
	}
	st, err := s.mutationTicket(resolved)
	if err != nil {
		return Result{}, err
	}
	prepared, preparationErr := s.PrepareExecutionSettings(st.Ticket)
	return mutate(s, func(scoped *Service) (Result, error) {
		scoped.validateExecution = func(t *ticket.Ticket) error {
			if preparationErr != nil {
				return preparationErr
			}
			return prepared.Validate(scoped.repo, t)
		}
		return scoped.retry(id, setup)
	})
}

func validateRetry(t *ticket.Ticket, resolved string) error {
	if !t.Kontora {
		return fmt.Errorf("%w: ticket is not initialized", ErrInvalidState)
	}
	if err := refuseEpic(t, resolved, "retry"); err != nil {
		return err
	}
	if err := refuseAction(t, "retry"); err != nil {
		return err
	}
	if t.IsRunning() || t.Status == ticket.StatusTodo || t.Status == ticket.StatusArchived {
		return fmt.Errorf("%w: cannot retry ticket in status %s", ErrInvalidState, t.Status)
	}
	return nil
}

func (s *Service) retry(id string, setup func(MutationRepository, *StoredTicket) error) (Result, error) {
	resolved, err := s.repo.Resolve(id)
	if err != nil {
		return Result{}, err
	}
	st, err := s.mutationTicket(resolved)
	if err != nil {
		return Result{}, err
	}

	if err := validateRetry(st.Ticket, resolved); err != nil {
		return Result{}, err
	}
	if err := s.validateExecution(st.Ticket); err != nil {
		return Result{}, err
	}

	if setup != nil {
		if err := setup(s.repo, st); err != nil {
			return Result{}, err
		}
	}
	if err := retryWorkflow(s.cfg(), st.Ticket); err != nil {
		return Result{}, err
	}
	if _, err := ApplyNotifyDefaults(s.cfg(), st.Ticket); err != nil {
		return Result{}, err
	}
	if err := st.Ticket.SetField("attempt", 0); err != nil {
		return Result{}, fmt.Errorf("setting attempt: %w", err)
	}
	status := ticket.StatusTodo
	if state := st.Ticket.GraphState; state != nil && state.Wait != nil && (!state.Continuation || state.Wait.Phase != "ready") {
		// A re-armed wait is still parked; only its scheduler may release it.
		status = ticket.StatusPaused
	}
	if err := st.Ticket.SetField("status", string(status)); err != nil {
		return Result{}, fmt.Errorf("setting status: %w", err)
	}
	if err := st.Ticket.SetField("last_error", ""); err != nil {
		return Result{}, fmt.Errorf("clearing last_error: %w", err)
	}
	if err := st.Ticket.ClearSchedule(); err != nil {
		return Result{}, fmt.Errorf("clearing %s: %w", ticket.FieldScheduledAt, err)
	}

	if st.Ticket.IsAgentEpic() {
		if err := s.saveRetargetedEpic(s.cfg(), st); err != nil {
			return Result{}, err
		}
	} else if err := s.repo.Save(st); err != nil {
		return Result{}, err
	}

	s.runtime.Enqueue(st.Ticket)
	s.runtime.ReconcileDependencies(resolved)
	s.runtime.BroadcastUpdated(resolved)
	return Result{ID: resolved, Status: string(status)}, nil
}

// Skip advances a ticket to the next pipeline stage, or marks it done
// if it is already on the final stage.
func (s *Service) Skip(id string) (Result, error) {
	return mutate(s, func(scoped *Service) (Result, error) { return scoped.skip(id) })
}

func (s *Service) skip(id string) (Result, error) {
	resolved, err := s.repo.Resolve(id)
	if err != nil {
		return Result{}, err
	}
	st, err := s.mutationTicket(resolved)
	if err != nil {
		return Result{}, err
	}

	t := st.Ticket
	if !t.Kontora {
		return Result{}, fmt.Errorf("%w: ticket is not initialized", ErrInvalidState)
	}
	pipelineCfg, err := s.stageChangePipeline(t)
	if err != nil {
		return Result{}, err
	}

	currentIdx := stageIndex(pipelineCfg, t.Stage)
	if currentIdx < 0 {
		return Result{}, fmt.Errorf("%w: stage %q not found in pipeline %q", ErrInvalidState, t.Stage, t.Pipeline)
	}

	var newStatus string
	if currentIdx+1 >= len(pipelineCfg) {
		// Last stage — mark done.
		newStatus = string(ticket.StatusDone)
		if err := t.SetField("status", newStatus); err != nil {
			return Result{}, fmt.Errorf("setting status: %w", err)
		}
		now := time.Now().UTC()
		if err := t.SetField("completed_at", now); err != nil {
			return Result{}, fmt.Errorf("setting completed_at: %w", err)
		}
	} else {
		// Advance to next stage.
		if _, err := ApplyNotifyDefaults(s.cfg(), t); err != nil {
			return Result{}, err
		}
		newStatus = string(ticket.StatusTodo)
		if err := t.SetField("stage", pipelineCfg[currentIdx+1].Stage); err != nil {
			return Result{}, fmt.Errorf("setting stage: %w", err)
		}
		if err := t.SetField("status", newStatus); err != nil {
			return Result{}, fmt.Errorf("setting status: %w", err)
		}
		if err := t.SetField("attempt", 0); err != nil {
			return Result{}, fmt.Errorf("setting attempt: %w", err)
		}
	}

	if err := t.SetField("last_error", ""); err != nil {
		return Result{}, fmt.Errorf("clearing last_error: %w", err)
	}
	if err := t.ClearSchedule(); err != nil {
		return Result{}, fmt.Errorf("clearing %s: %w", ticket.FieldScheduledAt, err)
	}

	if err := s.repo.Save(st); err != nil {
		return Result{}, err
	}

	if newStatus == string(ticket.StatusTodo) {
		s.runtime.Enqueue(t)
	}
	s.runtime.ReconcileDependencies(resolved)
	s.runtime.BroadcastUpdated(resolved)
	return Result{ID: resolved, Status: newStatus}, nil
}

func (s *Service) stageChangePipeline(t *ticket.Ticket) (config.Pipeline, error) {
	if err := refuseAction(t, "change the stage of"); err != nil {
		return nil, err
	}
	if t.GraphState != nil || s.cfg().Pipelines[t.Pipeline].IsGraph() {
		return nil, fmt.Errorf("%w: skip and set-stage for graph workflows require the owning daemon", ErrInvalidState)
	}
	if t.IsRunning() {
		return nil, fmt.Errorf("%w: cannot change the stage of ticket %s while it is running; pause first and wait for the agent to stop", ErrInvalidState, t.ID)
	}
	if t.Status == ticket.StatusArchived {
		return nil, fmt.Errorf("%w: cannot change the stage of archived ticket %s", ErrInvalidState, t.ID)
	}
	if t.Kind == ticket.KindEpic {
		return nil, fmt.Errorf("%w: epics have no pipeline stage to change", ErrInvalidState)
	}
	if t.Pipeline == "" {
		return nil, fmt.Errorf("%w: ticket %s has no pipeline, so it has no stages", ErrInvalidState, t.ID)
	}
	steps, ok := s.cfg().Pipelines[t.Pipeline]
	if !ok {
		return nil, fmt.Errorf("%w: unknown pipeline %q for ticket %s", ErrInvalidState, t.Pipeline, t.ID)
	}
	return steps.Legacy, nil
}

// SetStage changes only the stage. It does not retry or enqueue the ticket.
func (s *Service) SetStage(id, stage string) (Result, error) {
	return mutate(s, func(scoped *Service) (Result, error) {
		resolved, err := scoped.repo.Resolve(id)
		if err != nil {
			return Result{}, err
		}
		st, err := scoped.mutationTicket(resolved)
		if err != nil {
			return Result{}, err
		}
		steps, err := scoped.stageChangePipeline(st.Ticket)
		if err != nil {
			return Result{}, err
		}
		if stageIndex(steps, stage) < 0 {
			return Result{}, fmt.Errorf("%w: stage %q not found in pipeline %q", ErrInvalidState, stage, st.Ticket.Pipeline)
		}
		if err := st.Ticket.SetField("stage", stage); err != nil {
			return Result{}, fmt.Errorf("setting stage: %w", err)
		}
		if err := scoped.repo.Save(st); err != nil {
			return Result{}, err
		}
		scoped.runtime.BroadcastUpdated(resolved)
		return Result{ID: resolved, Status: string(st.Ticket.Status)}, nil
	})
}

// resolveInitFields decides the pipeline and agent Init writes, and rejects a
// value the config does not know.
//
// A blank request field keeps what the ticket file already declares, so a
// project default fills a field instead of replacing a value the ticket chose.
// "none" is how a caller asks for the field to be cleared.
func (s *Service) resolveInitFields(cfg *config.Config, t *ticket.Ticket, req InitRequest) (pipeline, agent string, err error) {
	nonEmpty := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	if err := ValidateCheckoutFields(t, nonEmpty(req.Path), nonEmpty(req.Branch), req.BaseBranch); err != nil {
		return "", "", err
	}
	// The project is keyed by the path the ticket ends up with, which req.Path
	// overrides when set.
	repoPath := req.Path
	if repoPath == "" {
		repoPath = t.Path
	}
	pipeline, agent = req.Pipeline, req.Agent
	if pipeline == "" {
		pipeline = t.Pipeline
	}
	if agent == "" {
		agent = t.Agent
	}
	var epicChild bool
	if _, project, _ := cfg.ProjectFor(repoPath); pipeline == "" && project.EpicChildPipeline != "" {
		epicChild, err = s.IsEpicChild(t.Parent)
		if err != nil {
			return "", "", err
		}
	}
	pipeline, agent = cfg.ResolveTicketDefaults(repoPath, pipeline, agent, epicChild)

	if pipeline != "" {
		if steps, ok := cfg.Pipelines[pipeline]; !ok || (!steps.IsGraph() && len(steps.Legacy) == 0) {
			return "", "", fmt.Errorf("%w: unknown pipeline %q", ErrInvalidState, pipeline)
		}
		if reason := CheckoutDeclarationConflict(cfg.Pipelines[pipeline].Inputs, t.Inputs); reason != "" {
			return "", "", fmt.Errorf("%w: %s", ErrInvalidState, reason)
		}
	}
	// Init validates what it writes. An agent the ticket already carries is
	// left alone, and the daemon reports it at spawn if the config has since
	// dropped it.
	if agent != "" && agent != t.Agent {
		if _, ok := cfg.Agents[agent]; !ok {
			return "", "", fmt.Errorf("%w %q", ErrUnknownAgent, agent)
		}
	}
	return pipeline, agent, nil
}

// applyInitFields writes the run's fields onto the ticket. It is a function of
// its own because Init is at gocyclo's ceiling. Nothing is saved here: the
// caller writes the file once, after the status is settled too.
func applyInitFields(cfg *config.Config, t *ticket.Ticket, req InitRequest, pipeline, agent string) error {
	if err := t.SetField("pipeline", pipeline); err != nil {
		return fmt.Errorf("setting pipeline: %w", err)
	}
	if req.Path != "" {
		if err := t.SetField("path", req.Path); err != nil {
			return fmt.Errorf("setting path: %w", err)
		}
	}
	// Writing only on a change keeps init from stamping an empty agent field
	// onto a ticket that never had one, while still clearing one that "none"
	// opted out of.
	if agent != t.Agent {
		if err := t.SetField("agent", agent); err != nil {
			return fmt.Errorf("setting agent: %w", err)
		}
	}
	if req.Branch != "" {
		if err := t.SetField("branch", req.Branch); err != nil {
			return fmt.Errorf("setting branch: %w", err)
		}
	}
	if req.BaseBranch != nil {
		if err := t.SetField("base_branch", *req.BaseBranch); err != nil {
			return fmt.Errorf("setting base branch: %w", err)
		}
	}
	if err := t.SetField("kontora", true); err != nil {
		return fmt.Errorf("setting kontora: %w", err)
	}
	if err := SetNotifyFields(t, req.Notify, req.NotifyChannels); err != nil {
		return err
	}
	_, err := ApplyNotifyDefaults(cfg, t)
	return err
}

// ApplyNotifyDefaults copies status defaults only when the ticket has no saved
// choice. Callers save the ticket before publishing an explicit execution request.
func ApplyNotifyDefaults(cfg *config.Config, t *ticket.Ticket) (bool, error) {
	if t.Notify.Statuses != nil {
		return false, nil
	}
	statuses := cfg.NotifyDefaultFor(t.Path)
	if statuses == nil {
		return false, nil
	}
	if err := t.SetField(ticket.FieldNotify, statuses); err != nil {
		return false, fmt.Errorf("setting %s: %w", ticket.FieldNotify, err)
	}
	return true, nil
}

// SetNotifyFields leaves nil inputs unchanged. Empty statuses persist Off;
// empty channels remove the route override.
func SetNotifyFields(t *ticket.Ticket, notify, channels []string) error {
	for _, f := range []struct {
		key  string
		list []string
	}{{ticket.FieldNotify, notify}, {ticket.FieldNotifyChannels, channels}} {
		if f.list == nil {
			continue
		}
		var err error
		if f.key == ticket.FieldNotifyChannels && len(f.list) == 0 {
			err = t.DeleteField(f.key)
		} else {
			err = t.SetField(f.key, f.list)
		}
		if err != nil {
			return fmt.Errorf("setting %s: %w", f.key, err)
		}
	}
	return nil
}

// Init initializes a ticket for daemon processing: sets pipeline, path,
// kontora=true, status, and stage. A ticket that is already initialized may
// pass through it again while it sits in open, which rewrites those fields but
// keeps its stage and attempt count.
func (s *Service) Init(id string, req InitRequest) (Result, error) {
	// Build and validate the proposed execution identity without holding a
	// mutation lock. The dry-run repository never publishes the proposal.
	cfg := s.cfg()
	var prepared *PreparedExecutionSettings
	preflight := &Service{cfg: Static(cfg), repo: preparationRepository{s.repo}, runtime: NoopRuntime{}}
	preflight.validateExecution = func(t *ticket.Ticket) error {
		if t.IsAgentEpic() {
			if _, err := epicChildPipeline(cfg, t); err != nil {
				return err
			}
		}
		var err error
		prepared, err = preflight.PrepareExecutionSettings(t)
		if err == nil && t.IsAgentEpic() {
			err = validateEpicGitSettings(t)
		}
		return err
	}
	_, preparationErr := preflight.init(id, req)
	return mutate(s, func(scoped *Service) (Result, error) {
		scoped.cfg = Static(cfg)
		scoped.validateExecution = func(t *ticket.Ticket) error {
			if preparationErr != nil {
				return preparationErr
			}
			return prepared.Validate(scoped.repo, t)
		}
		return scoped.init(id, req)
	})
}

func (s *Service) init(id string, req InitRequest) (Result, error) {
	resolved, err := s.repo.Resolve(id)
	if err != nil {
		return Result{}, err
	}
	st, err := s.mutationTicket(resolved)
	if err != nil {
		return Result{}, err
	}

	t := st.Ticket
	if t.HasWorkflowWaitAuthority() {
		return Result{}, fmt.Errorf("%w: cannot initialize a ticket with an active workflow wait", ErrInvalidState)
	}
	if t.Kind == ticket.KindEpic {
		return s.initEpic(st, req)
	}
	// An initialized ticket may go through init again while it waits in open:
	// the dashboard queues it through the same form, so the fields the form
	// shows are the fields the run gets. A later status means a run already
	// owns them.
	reinit := t.Kontora
	if reinit && t.Status != ticket.StatusOpen {
		return Result{}, fmt.Errorf("%w: ticket already initialized", ErrInvalidState)
	}
	prevPipeline, prevStage := t.Pipeline, t.Stage

	cfg := s.cfg()

	pipeline, agent, err := s.resolveInitFields(cfg, t, req)
	if err != nil {
		return Result{}, err
	}

	if err := applyInitFields(cfg, t, req, pipeline, agent); err != nil {
		return Result{}, err
	}
	if err := initStage(cfg, t, req, reinit, prevPipeline, prevStage); err != nil {
		return Result{}, err
	}
	if err := ValidateWorkflowReentry(cfg, t); err != nil {
		return Result{}, err
	}
	if err := s.validateExecution(t); err != nil {
		return Result{}, err
	}

	status := req.Status
	if status == "" {
		status = string(ticket.StatusTodo)
	}
	switch ticket.Status(status) { //nolint:exhaustive // only open/todo are valid init statuses
	case ticket.StatusOpen, ticket.StatusTodo:
	default:
		return Result{}, fmt.Errorf("%w: init status must be \"open\" or \"todo\", got %q", ErrInvalidState, status)
	}
	if err := t.SetField("status", status); err != nil {
		return Result{}, fmt.Errorf("setting status: %w", err)
	}
	// Queueing a scheduled ticket through the init form is the person saying
	// "start it now", so the timestamp goes with the move. An init that leaves
	// the ticket open keeps it.
	if status != string(ticket.StatusOpen) {
		if err := t.ClearSchedule(); err != nil {
			return Result{}, fmt.Errorf("clearing %s: %w", ticket.FieldScheduledAt, err)
		}
	}

	// A re-init leaves the retry count of the stage the ticket is still on.
	if !reinit {
		if err := t.SetField("attempt", 0); err != nil {
			return Result{}, fmt.Errorf("setting attempt: %w", err)
		}
	}
	if err := t.SetField("last_error", ""); err != nil {
		return Result{}, fmt.Errorf("clearing last_error: %w", err)
	}

	if err := s.repo.Save(st); err != nil {
		return Result{}, err
	}

	if status == string(ticket.StatusTodo) {
		s.runtime.Enqueue(t)
	}
	s.runtime.ReconcileDependencies(resolved)
	s.runtime.BroadcastUpdated(resolved)
	return Result{ID: resolved, Status: status}, nil
}

// AgentForStage returns the agent configured for a pipeline stage.
func AgentForStage(cfg *config.Config, pipelineName, stageName string) string {
	pipeline, ok := cfg.Pipelines[pipelineName]
	if !ok || stageName == "" {
		return ""
	}
	node, err := pipeline.Resolve(stageName, "")
	if err != nil {
		return ""
	}
	return node.Agent
}

func stageIndex(pipeline config.Pipeline, stageName string) int {
	for i, step := range pipeline {
		if step.Stage == stageName {
			return i
		}
	}
	return -1
}

// CheckoutDeclarationConflict explains why a workflow that declares a different
// pull request or branch input from the one the ticket holds cannot run it.
// The ticket keeps following its own input, so the declared one could never
// be filled. It returns "" when there is no conflict.
func CheckoutDeclarationConflict(defs []config.InputDefinition, values ticket.InputValues) string {
	id := values.CheckoutInputID()
	if id == "" {
		return ""
	}
	var kind string
	switch values[id].(type) {
	case ticket.GitHubPRInput, *ticket.GitHubPRInput:
		kind = config.InputGitHubPR
	case ticket.GitBranchInput, *ticket.GitBranchInput:
		kind = config.InputGitBranch
	}
	for _, def := range defs {
		if config.IsCheckoutInput(def.Type) && (def.ID != id || def.Type != kind) {
			return fmt.Sprintf("the workflow declares %s input %q, but this ticket follows input %q; create a new ticket", def.Type, def.ID, id)
		}
	}
	return ""
}

// ValidateCheckoutFields refuses direct path, branch and base branch changes on
// a ticket whose pull request or branch input selects its checkout. A nil
// field is not changed.
func ValidateCheckoutFields(t *ticket.Ticket, path, branch, baseBranch *string) error {
	changed := func(field *string, current string) bool { return field != nil && *field != current }
	if t.HasCheckoutInput() && (changed(path, t.Path) || changed(branch, t.Branch) || changed(baseBranch, t.BaseBranch)) {
		return fmt.Errorf("%w: path, branch and base branch follow the pull request or branch input; edit that input", ErrInvalidState)
	}
	return nil
}
