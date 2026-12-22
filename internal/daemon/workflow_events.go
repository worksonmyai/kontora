package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// Event storage is independent of disposable execution logs and of .kontora
// (whose presence changes board ownership). Serializing acceptance and replay
// also makes duplicate requests within one daemon unambiguous. Never enter this
// lock with d.mu held. Board/ticket mutations still use their ordinary locks.
var workflowEventsMu sync.Mutex

type workflowEvent struct {
	Version  int    `json:"version"`
	Kind     string `json:"kind"`
	TicketID string `json:"ticket_id,omitempty"`
	// Human stores the operator's request for both manual release kinds.
	Human        *web.WorkflowReleaseRequest   `json:"human,omitempty"`
	Deployment   *web.DeploymentReleaseRequest `json:"deployment,omitempty"`
	Receipt      *ticket.WorkflowReceipt       `json:"receipt"`
	Applications []*workflowEventApplication   `json:"applications,omitempty"`
	TriggerChain []string                      `json:"trigger_chain,omitempty"`
}

// Every application is journaled before changing its ticket. A deployment event
// remains available after all current applications finish: historical receipts
// intentionally satisfy waits registered later, including several tickets.
type workflowEventApplication struct {
	workflowReleaseSource
	After   pipeline.GraphAdvance `json:"after"`
	Applied bool                  `json:"applied,omitempty"`
}

type workflowReleaseSource struct {
	TicketID    string `json:"ticket_id"`
	FilePath    string `json:"file_path"`
	RepoPath    string `json:"repo_path"`
	Branch      string `json:"branch"`
	Pipeline    string `json:"pipeline"`
	Stage       string `json:"stage"`
	ExecutionID string `json:"execution_id"`
	WaitID      string `json:"wait_id"`
	Revision    uint64 `json:"revision"`
	Fingerprint string `json:"fingerprint"`
}

func workflowEventKey(kind, id string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + id))
	return hex.EncodeToString(sum[:])
}

func (d *Daemon) workflowEventsDir() string {
	return filepath.Join(expandTilde(d.config().TicketsDir), ".workflow-events")
}

func (d *Daemon) workflowEventPath(kind, id string) string {
	return filepath.Join(d.workflowEventsDir(), workflowEventKey(kind, id)+".json")
}

const pluginReleaseDirPrefix = "plugin-"

func (d *Daemon) pluginReleaseDir(t *ticket.Ticket) string {
	s := t.GraphState
	key := workflowEventKey(t.ID, fmt.Sprintf("%s\x00%s\x00%d", s.ExecutionID, s.Wait.ID, s.Revision))
	return filepath.Join(d.workflowEventsDir(), pluginReleaseDirPrefix+key)
}

func workflowEventEntries(dir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

func pluginReleaseDirEntry(entry os.DirEntry) bool {
	return entry.IsDir() && strings.HasPrefix(entry.Name(), pluginReleaseDirPrefix)
}

func (d *Daemon) readManualRelease(requestID string) (string, *workflowEvent, error) {
	path := d.workflowEventPath("human", requestID)
	if event, err := readWorkflowEvent(path); !errors.Is(err, os.ErrNotExist) {
		return path, event, err
	}
	// Human and plugin releases share request IDs across the board.
	dir := d.workflowEventsDir()
	entries, err := workflowEventEntries(dir)
	if err != nil {
		return "", nil, err
	}
	for _, entry := range entries {
		if !pluginReleaseDirEntry(entry) {
			continue
		}
		candidate := filepath.Join(dir, entry.Name(), filepath.Base(path))
		if event, err := readWorkflowEvent(candidate); !errors.Is(err, os.ErrNotExist) {
			return candidate, event, err
		}
	}
	return path, nil, nil
}

func readWorkflowEvent(path string) (*workflowEvent, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var event workflowEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return nil, err
	}
	if event.Version != 1 || event.Receipt == nil || event.Receipt.ID == "" {
		return nil, fmt.Errorf("invalid workflow event %s", path)
	}
	switch event.Kind {
	case "human", "plugin":
		if event.Human == nil || event.Human.Validate() != nil || (event.Kind == "plugin") != (event.Human.Port != "") ||
			event.TicketID == "" || len(event.Applications) != 1 || event.Receipt.ID != workflowEventKey("human", event.Human.RequestID) {
			return nil, fmt.Errorf("invalid manual workflow event %s", path)
		}
	case "deployment":
		if event.Deployment == nil || event.Deployment.Validate() != nil || event.Receipt.ID != workflowEventKey("deployment", event.Deployment.EventID) || event.Receipt.Repository == "" {
			return nil, fmt.Errorf("invalid deployment workflow event %s", path)
		}
	default:
		return nil, fmt.Errorf("invalid workflow event %s", path)
	}
	for _, application := range event.Applications {
		if application == nil || application.After.State == nil || application.TicketID == "" || application.WaitID == "" ||
			application.After.State.ExecutionID != application.ExecutionID || application.After.State.DefinitionFingerprint != application.Fingerprint ||
			application.After.State.Revision == 0 || application.After.State.Revision-1 != application.Revision {
			return nil, fmt.Errorf("invalid workflow event application %s", path)
		}
	}
	return &event, nil
}

func saveWorkflowEvent(path string, event *workflowEvent) error {
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteFile(path, data, 0600)
}

func workflowReleaseConflict(reason string) error {
	return fmt.Errorf("%w: %s", web.ErrInvalidState, reason)
}

func sameManualRelease(a, b web.WorkflowReleaseRequest) bool {
	// Operator is audit evidence, not caller-controlled request payload. A retry
	// through another authenticated connection returns the original attribution.
	a.Operator, b.Operator = "", ""
	return a == b
}

func sameDeploymentRelease(a, b web.DeploymentReleaseRequest) bool {
	a.Operator, b.Operator = "", ""
	return a == b
}

// A plugin receipt owns one revision, even if replay cannot read the file.
func (d *Daemon) pluginReleasePending(t *ticket.Ticket) bool {
	if t.GraphState.Wait == nil {
		return false
	}
	entries, err := workflowEventEntries(d.pluginReleaseDir(t))
	if err != nil {
		return true
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".json" {
			return true
		}
	}
	return false
}

func (d *Daemon) scanBoardWorkflowEvents(visit func(*workflowEvent) error) error {
	dir := d.workflowEventsDir()
	entries, err := workflowEventEntries(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		event, err := readWorkflowEvent(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		if err := visit(event); err != nil {
			return err
		}
	}
	return nil
}

func (d *Daemon) checkAcceptedWaitRelease(t *ticket.Ticket, path, receiptID string) error {
	return d.scanBoardWorkflowEvents(func(event *workflowEvent) error {
		if event.Receipt.ID != receiptID && workflowEventHasApplication(event, t, path) {
			return workflowReleaseConflict("wait already has an accepted release receipt")
		}
		return nil
	})
}

type workflowReleaseIndex struct {
	owners map[workflowWaitKey][]workflowReleaseSource
	err    error
}

// Scan board receipts once per pass for human and deployment waits.
func (d *Daemon) indexAcceptedWaitReleases() workflowReleaseIndex {
	owners := make(map[workflowWaitKey][]workflowReleaseSource)
	err := d.scanBoardWorkflowEvents(func(event *workflowEvent) error {
		for _, application := range event.Applications {
			// A synced board may receive the applied marker before the ticket update.
			key := application.waitKey()
			owners[key] = append(owners[key], application.workflowReleaseSource)
		}
		return nil
	})
	return workflowReleaseIndex{owners: owners, err: err}
}

func (r workflowReleaseIndex) owns(t *ticket.Ticket, path string) bool {
	for _, source := range r.owners[currentWorkflowWaitKey(t)] {
		if source.matchesSource(t, path) {
			return true
		}
	}
	return false
}

func (d *Daemon) workflowControlJournalConflict(id string) error {
	return workflowReleaseConflict(fmt.Sprintf("workflow control journal is present or inaccessible. Check %s on the daemon host", workflowControlPath(d.config(), id)))
}

func (d *Daemon) releaseApplication(t *ticket.Ticket, path string, receipt *ticket.WorkflowReceipt, port string) (*workflowEventApplication, error) {
	s := t.GraphState
	if s == nil || s.Wait == nil || t.Status != ticket.StatusPaused || t.InvocationID != "" {
		return nil, workflowReleaseConflict("release requires a parked declared wait")
	}
	w := s.Wait
	plugin := ticket.IsPluginWaitKind(w.Kind)
	cfg := d.config()
	graph := cfg.Pipelines[t.Pipeline].Graph
	if err := config.ValidateWorkflowFields(graph, s); err != nil {
		return nil, workflowReleaseConflict(err.Error())
	}
	if err := app.ValidateWorkflowWaitEvidence(graph, t, s); err != nil {
		return nil, workflowReleaseConflict(err.Error())
	}
	if !plugin {
		if err := d.checkNonPluginReleaseAuthority(cfg, t, path, receipt.ID); err != nil {
			return nil, err
		}
	}
	if !waitReadyForRelease(t, plugin) {
		return nil, workflowReleaseConflict("wait is disarmed, stale or requires recovery")
	}
	if !plugin {
		port = "released"
	}
	if !w.Deadline.IsZero() && !d.waitNow().Before(w.Deadline) {
		return nil, workflowReleaseConflict("wait deadline has elapsed")
	}
	if plugin {
		if err := d.checkPluginReleaseAuthority(t); err != nil {
			return nil, err
		}
	}
	fingerprint, err := workflowFingerprint(cfg, t, graph)
	if err != nil || fingerprint != s.DefinitionFingerprint {
		return nil, workflowReleaseConflict("workflow definition changed")
	}
	if err := validateReleaseWorkspace(t, w); err != nil {
		return nil, workflowReleaseConflict(err.Error())
	}
	if _, ok := graph.Target(t.Stage, port); plugin && !ok {
		return nil, workflowReleaseConflict(fmt.Sprintf("wait node %q has no outgoing edge for port %q", t.Stage, port))
	}
	if _, err := loadExecution(cfg, t.ID); !errors.Is(err, os.ErrNotExist) {
		return nil, workflowReleaseConflict("workflow invocation journal must retire before release")
	}
	// The interpreter increments once; patchWorkflowWait also increments before
	// the callback, and installing this frozen state preserves that same revision.
	before := s.Clone()
	before.Wait.Receipt = receipt.Clone()
	after := pipeline.ReleaseGraphWait(graph, t.Stage, before, port)
	if after.Rejected {
		return nil, workflowReleaseConflict(after.Reason)
	}
	setReleaseWake(&after, w, port, receipt)
	if err := d.prepareReleaseDestination(t, &after, plugin); err != nil {
		return nil, workflowReleaseConflict(err.Error())
	}
	source := workflowReleaseSource{TicketID: t.ID, FilePath: path, RepoPath: t.Path, Branch: t.Branch,
		Pipeline: t.Pipeline, Stage: t.Stage, ExecutionID: s.ExecutionID, WaitID: w.ID, Revision: s.Revision,
		Fingerprint: s.DefinitionFingerprint}
	return &workflowEventApplication{workflowReleaseSource: source, After: after}, nil
}

func waitReadyForRelease(t *ticket.Ticket, plugin bool) bool {
	s := t.GraphState
	w := s.Wait
	return w.Phase == "pending" && !w.Disarmed && (plugin || w.Kind == "human" || w.Kind == "deployment") &&
		w.ExecutionID == s.ExecutionID && w.NodeID == t.Stage && w.VisitID == s.VisitID && w.InvocationID == ""
}

func (d *Daemon) prepareReleaseDestination(t *ticket.Ticket, after *pipeline.GraphAdvance, freezeWait bool) error {
	if after.Wait == nil {
		// Replay can run after HEAD moves. Save the action inputs with the accepted release.
		prepareActionAdvance(d.config(), t, after, false)
		return nil
	}
	if freezeWait {
		return d.prepareControlWait(t, after)
	}
	// Human and deployment destinations freeze their wait evidence at application.
	proposed := *after
	proposed.State = after.State.Clone()
	return d.prepareControlWait(t, &proposed)
}

func (d *Daemon) checkNonPluginReleaseAuthority(cfg *config.Config, t *ticket.Ticket, path, receiptID string) error {
	if workflowControlPending(cfg, t.ID) {
		return d.workflowControlJournalConflict(t.ID)
	}
	return d.checkAcceptedWaitRelease(t, path, receiptID)
}

func (d *Daemon) checkPluginReleaseAuthority(t *ticket.Ticket) error {
	switch {
	case t.HasOwnershipMetadata():
		return workflowReleaseConflict("plugin wait has managed ownership metadata")
	case t.ClaimedBy == "":
		return workflowReleaseConflict("plugin wait has no daemon claim")
	case t.ClaimedBy != d.instanceName:
		return workflowReleaseConflict(fmt.Sprintf("plugin wait is claimed by daemon %q", t.ClaimedBy))
	case workflowControlPending(d.config(), t.ID):
		return d.workflowControlJournalConflict(t.ID)
	case d.pluginReleasePending(t):
		return workflowReleaseConflict("plugin wait has a release journal to replay")
	default:
		return nil
	}
}

func validateReleaseWorkspace(t *ticket.Ticket, w *ticket.WorkflowWait) error {
	if ticket.IsPluginWaitKind(w.Kind) {
		return validateWaitWorkspaceProgress(t, w)
	}
	if w.Kind == "deployment" || w.Worktree != "" {
		return validateWaitWorkspace(t, w)
	}
	return nil
}

func setReleaseWake(after *pipeline.GraphAdvance, w *ticket.WorkflowWait, port string, receipt *ticket.WorkflowReceipt) {
	if after.Next == nil && after.Condition == nil {
		return
	}
	after.State.Continuation = true
	if after.Condition != nil || after.Next.Type == "agent" || !ticket.IsPluginWaitKind(w.Kind) {
		after.State.Wake = &ticket.WakeContext{Reason: port, WaitID: w.ID, Receipt: receipt.Clone()}
	}
}

// WorkflowRelease acknowledges durable acceptance, even if applying the
// selected transition must wait for recovery.
func (d *Daemon) WorkflowRelease(id string, req web.WorkflowReleaseRequest) (*ticket.WorkflowReceipt, error) {
	return d.workflowRelease(context.Background(), id, req)
}

func (d *Daemon) workflowRelease(ctx context.Context, id string, req web.WorkflowReleaseRequest) (*ticket.WorkflowReceipt, error) {
	if err := req.Validate(); err != nil {
		return nil, workflowReleaseConflict(err.Error())
	}
	if err := lockWithContext(ctx, &workflowEventsMu); err != nil {
		return nil, err
	}
	defer workflowEventsMu.Unlock()
	d.reconcileControlTransitionsLocked()
	path, previous, err := d.readManualRelease(req.RequestID)
	if err != nil {
		return nil, err
	}
	if previous != nil {
		return d.retryManualRelease(path, previous, id, req)
	}
	release, err := d.ordinaryMutationAdmissionContext(ctx, id)
	if err != nil {
		return nil, err
	}
	defer release()
	receipt := &ticket.WorkflowReceipt{ID: workflowEventKey("human", req.RequestID), RequestID: req.RequestID,
		Reason: req.Reason, Operator: req.Operator}
	event := &workflowEvent{Version: 1, Kind: "human", TicketID: id, Human: &req, Receipt: receipt,
		TriggerChain: slices.Clone(botTriggerChain(ctx))}
	// Linearize identity validation and durable acceptance against lifecycle
	// mutations. Application happens afterwards, outside both board and d.mu.
	err = d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		// Another daemon on this board can accept the ID between lock acquisitions.
		var lookupErr error
		path, previous, lookupErr = d.readManualRelease(req.RequestID)
		if lookupErr != nil || previous != nil {
			return lookupErr
		}
		st, err := d.workflowActionTicket(repo, id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if t.GraphState == nil || t.GraphState.Wait == nil || t.GraphState.ExecutionID != req.ExecutionID ||
			t.GraphState.Wait.ID != req.WaitID || t.GraphState.Revision != req.Revision {
			return workflowReleaseConflict("stale release identity or revision")
		}
		port := req.Port
		kind := t.GraphState.Wait.Kind
		switch {
		case kind == "human":
			if port != "" {
				return fmt.Errorf("%w: omit port for human waits", web.ErrInvalidWorkflowRelease)
			}
		case ticket.IsPluginWaitKind(kind):
			if port == "" {
				return fmt.Errorf("%w: plugin waits require a port", web.ErrInvalidWorkflowRelease)
			}
			event.Kind = "plugin"
			path = filepath.Join(d.pluginReleaseDir(t), filepath.Base(path))
		default:
			return workflowReleaseConflict("manual release requires a human or plugin wait")
		}
		receipt.AcceptedAt = d.waitNow().UTC()
		application, err := d.releaseApplication(t, st.FilePath, receipt, port)
		if err != nil {
			return err
		}
		event.Applications = []*workflowEventApplication{application}
		if err := ctx.Err(); err != nil {
			return err
		}
		return saveWorkflowEvent(path, event)
	})
	if err != nil {
		return nil, mapAppError(err)
	}
	if previous != nil {
		return d.retryManualRelease(path, previous, id, req)
	}
	d.reconcileWorkflowEvent(path, event)
	d.signalWorkflowWait()
	return receipt.Clone(), nil
}

func (d *Daemon) retryManualRelease(path string, event *workflowEvent, id string, req web.WorkflowReleaseRequest) (*ticket.WorkflowReceipt, error) {
	if event.Kind == "deployment" || event.TicketID != id || !sameManualRelease(*event.Human, req) {
		return nil, workflowReleaseConflict("request_id was already accepted with a different payload")
	}
	d.reconcileWorkflowEvent(path, event)
	return event.Receipt.Clone(), nil
}

// DeploymentRelease records immutable local evidence. There is no ticket
// argument, no ref/HEAD substitution for Commit, and no network Git operation.
func (d *Daemon) DeploymentRelease(req web.DeploymentReleaseRequest) (*ticket.WorkflowReceipt, error) {
	receipt, err := d.acceptDeploymentRelease(req)
	if err == nil {
		d.reconcileWorkflowDeployment(context.Background(), d.workflowEventPath("deployment", req.EventID), make(deploymentMatchCache))
		d.signalWorkflowWait()
	}
	return receipt, err
}

func (d *Daemon) acceptDeploymentRelease(req web.DeploymentReleaseRequest) (*ticket.WorkflowReceipt, error) {
	if err := req.Validate(); err != nil {
		return nil, workflowReleaseConflict(err.Error())
	}
	workflowEventsMu.Lock()
	defer workflowEventsMu.Unlock()
	d.reconcileControlTransitionsLocked()
	path := d.workflowEventPath("deployment", req.EventID)
	// An identical retry returns its stored receipt even if the repository has
	// since become unavailable; acceptance must not depend on mutable Git state.
	if event, err := readWorkflowEvent(path); err == nil {
		if event.Kind != "deployment" || !sameDeploymentRelease(*event.Deployment, req) {
			return nil, workflowReleaseConflict("event_id was already accepted with a different payload")
		}
		d.reconcileWorkflowEvent(path, event)
		return event.Receipt.Clone(), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := ticket.CheckBoardControl(expandTilde(d.config().TicketsDir)); err != nil {
		return nil, err
	}
	repository, _, err := worktree.DeploymentEvidence(expandTilde(req.Repository), expandTilde(req.Repository))
	if err != nil {
		return nil, workflowReleaseConflict("deployment repository: " + err.Error())
	}
	ok, err := worktree.DeploymentMatches(expandTilde(req.Repository), repository, req.Commit, req.Commit)
	if err != nil || !ok {
		return nil, workflowReleaseConflict(fmt.Sprintf("invalid local deployment commit: %v", err))
	}
	receipt := &ticket.WorkflowReceipt{ID: workflowEventKey("deployment", req.EventID), RequestID: req.EventID,
		Operator: req.Operator, Repository: repository, Commit: req.Commit, Environment: req.Environment, AcceptedAt: d.waitNow().UTC()}
	event := &workflowEvent{Version: 1, Kind: "deployment", Deployment: &req, Receipt: receipt}
	stored, err := d.recordDeploymentReceipt(path, event)
	if err != nil {
		return nil, err
	}
	d.reconcileWorkflowEvent(path, stored)
	d.signalWorkflowWait()
	return stored.Receipt.Clone(), nil
}

func (d *Daemon) recordDeploymentReceipt(path string, event *workflowEvent) (*workflowEvent, error) {
	dir := expandTilde(d.config().TicketsDir)
	err := ticket.WithBoardMutation(dir, func() error {
		if err := ticket.CheckBoardControl(dir); err != nil {
			return err
		}
		// A second daemon may have accepted the same event while Git was running.
		previous, err := readWorkflowEvent(path)
		if errors.Is(err, os.ErrNotExist) {
			return saveWorkflowEvent(path, event)
		}
		if err != nil {
			return err
		}
		if previous.Kind != "deployment" || !sameDeploymentRelease(*previous.Deployment, *event.Deployment) {
			return workflowReleaseConflict("event_id was already accepted with a different payload")
		}
		event = previous
		return nil
	})
	return event, err
}

// reconcileWorkflowEvents is called without d.mu on arrival, registration, and
// startup. Corrupt or unreadable events are skipped here, but can block
// competing releases.
func (d *Daemon) reconcileWorkflowEvents() {
	d.reconcileWorkflowEventsContext(context.Background())
}

func (d *Daemon) reconcileWorkflowEventsContext(ctx context.Context) {
	d.reconcileControlTransitions()
	d.reconcileWorkflowEventsDir(ctx, d.workflowEventsDir(), make(deploymentMatchCache), true)
}

func (d *Daemon) reconcileWorkflowEventsDir(ctx context.Context, dir string, cache deploymentMatchCache, boardRoot bool) {
	// ReadDir sorts names for deterministic historical deployment matching.
	entries, err := workflowEventEntries(dir)
	if err != nil {
		d.log.Error("list workflow events", "path", dir, "err", err)
		return
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		path := filepath.Join(dir, entry.Name())
		if boardRoot && pluginReleaseDirEntry(entry) {
			d.reconcileWorkflowEventsDir(ctx, path, cache, false)
			continue
		}
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		workflowEventsMu.Lock()
		event, err := readWorkflowEvent(path)
		if err == nil {
			d.reconcileWorkflowEvent(path, event)
		}
		workflowEventsMu.Unlock()
		if err != nil {
			d.log.Error("read workflow event", "path", path, "err", err)
			continue
		}
		if event.Kind == "deployment" {
			d.reconcileWorkflowDeployment(ctx, path, cache)
		}
	}
}

func (d *Daemon) reconcileWorkflowEvent(path string, event *workflowEvent) {
	for _, application := range event.Applications {
		if application.Applied {
			d.mu.Lock()
			ts := d.tickets[application.TicketID]
			current := ts != nil && application.matchesSource(ts.ticket, ts.filePath)
			d.mu.Unlock()
			if !current {
				continue
			}
		}
		d.reconcileWorkflowApplication(path, event, application)
	}
}

func (d *Daemon) reconcileWorkflowApplication(path string, event *workflowEvent, application *workflowEventApplication) {
	key := application.waitKey()
	if d.workflowWaitRetries[key].After(d.waitNow()) {
		return
	}
	if err := d.applyWorkflowEvent(event, application); err != nil {
		if !errors.Is(err, errExecutionChanged) && !errors.Is(err, app.ErrNotFound) {
			d.deferWorkflowWaitRetry(key)
			d.log.Error("apply workflow event", "path", path, "ticket", application.TicketID, "err", err)
			d.reportWorkflowApplicationError(application, err)
		}
		return
	}
	if !application.Applied {
		if err := d.markWorkflowApplicationApplied(path, event.Receipt.ID, application.workflowReleaseSource); err != nil {
			d.deferWorkflowWaitRetry(key)
			d.log.Error("mark workflow event applied", "path", path, "err", err)
			return
		}
	}
	delete(d.workflowWaitRetries, key)
}

func (d *Daemon) markWorkflowApplicationApplied(path, receiptID string, source workflowReleaseSource) error {
	// A second daemon may append deployment applications while this ticket saves.
	return ticket.WithOfflineWrite(expandTilde(d.config().TicketsDir), func() error {
		event, err := readWorkflowEvent(path)
		if err != nil {
			return err
		}
		if event.Receipt.ID == receiptID {
			for _, application := range event.Applications {
				if application.workflowReleaseSource != source {
					continue
				}
				if application.Applied {
					return nil
				}
				application.Applied = true
				return saveWorkflowEvent(path, event)
			}
		}
		return errExecutionChanged
	})
}

func (a workflowReleaseSource) waitKey() workflowWaitKey {
	return workflowWaitKey{a.TicketID, a.ExecutionID, a.WaitID, a.Revision}
}

func (a workflowReleaseSource) matchesSource(t *ticket.Ticket, path string) bool {
	s := t.GraphState
	return a.matchesWaitRevision(t, path) && !s.Wait.Disarmed && s.Wait.Phase == "pending" && t.Status == ticket.StatusPaused
}

func (a workflowReleaseSource) matchesWaitRevision(t *ticket.Ticket, path string) bool {
	s := t.GraphState
	return s != nil && s.Wait != nil && sameJournalTicketPath(a.FilePath, path) && t.Path == a.RepoPath &&
		t.Branch == a.Branch && t.Pipeline == a.Pipeline && t.Stage == a.Stage && a.waitKey() == currentWorkflowWaitKey(t) &&
		s.DefinitionFingerprint == a.Fingerprint
}

func (d *Daemon) reportWorkflowApplicationError(a *workflowEventApplication, cause error) {
	reason := fmt.Sprintf("apply accepted workflow release: %v", cause)
	var saved bool
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(a.TicketID)
		if err != nil {
			return err
		}
		t := st.Ticket
		if !a.matchesSource(t, st.FilePath) || t.LastError == reason || t.HasOwnershipMetadata() || d.claimedElsewhere(t) || t.InvocationID != "" ||
			(ticket.IsPluginWaitKind(t.GraphState.Wait.Kind) && t.ClaimedBy != d.instanceName) {
			return nil
		}
		// Update only last_error so the accepted application can retry at the same revision.
		if err := t.SetField("last_error", reason); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		saved = true
		return nil
	})
	if err != nil {
		d.ticketLog(a.TicketID).Error("record workflow release failure in ticket last_error", "err", err)
	} else if saved {
		d.broadcastTicketUpdateLocking(a.TicketID)
	}
}

func workflowEventHasApplication(event *workflowEvent, t *ticket.Ticket, path string) bool {
	for _, application := range event.Applications {
		if application.matchesSource(t, path) {
			return true
		}
	}
	return false
}

func workflowEventRetained(t *ticket.Ticket, application *workflowEventApplication, receiptID string) bool {
	if t.GraphState == nil || t.GraphState.ExecutionID != application.ExecutionID {
		return false
	}
	for _, wait := range t.GraphState.WaitHistory {
		if wait.ID == application.WaitID && wait.Receipt != nil && wait.Receipt.ID == receiptID {
			return true
		}
	}
	return false
}

func (d *Daemon) applyWorkflowEvent(event *workflowEvent, application *workflowEventApplication) error {
	var t *ticket.Ticket
	var path string
	err := d.withTicketMutation(func(repo app.MutationRepository) error {
		st, err := repo.Get(application.TicketID)
		if err != nil {
			return err
		}
		t, path = st.Ticket.Clone(), st.FilePath
		return nil
	})
	if err != nil {
		return err
	}
	if workflowEventRetained(t, application, event.Receipt.ID) {
		d.enqueueWorkflowContinuation(t)
		return nil
	}
	if !application.matchesSource(t, path) {
		return errExecutionChanged
	}
	// This receipt is already accepted: replay may outlive the caller, but it
	// must still attribute status events to the original bot trigger chain.
	ctx := context.Background()
	if len(event.TriggerChain) != 0 {
		ctx = context.WithValue(ctx, botTriggerChainKey{}, event.TriggerChain)
	}
	saved, err := d.patchWorkflowWaitGraphContext(ctx, t, path, func(current *ticket.Ticket, graph *config.WorkflowGraph) error {
		w := current.GraphState.Wait
		if current.Status != ticket.StatusPaused || w.Disarmed || w.Phase != "pending" {
			return errExecutionChanged
		}
		if err := app.ValidateWorkflowWaitEvidence(graph, current, current.GraphState); err != nil {
			return err
		}
		if err := validateReleaseWorkspace(current, w); err != nil {
			return err
		}
		after := application.After
		after.State = after.State.Clone()
		if err := validateWaitReplayInputs(graph, current, after.State, after.Stage, after.Status); err != nil {
			return err
		}
		if after.Wait != nil && after.State.Wait == nil {
			// The receipt stores the selected values. Only the matching graph has their contracts.
			node, ok := graph.Node(after.Stage)
			if !ok || node.Type != "wait" || node.ID != after.Wait.ID || node.Mode != after.Wait.Mode {
				return errors.New("saved workflow release does not match the destination wait")
			}
			after.Wait = &node
		}
		if w := after.State.Wait; after.Wait != nil && w != nil && !w.Disarmed {
			if err := validateWaitWorkspaceProgress(current, w); err != nil {
				return fmt.Errorf("arm workflow wait %q: %w", w.NodeID, err)
			}
		}
		// Register the next control wait / completion cleanup marker inside the
		// same fresh ticket mutation, never after enqueueing or acknowledging it.
		return d.installControlAdvance(current, after)
	})
	if err != nil {
		return err
	}
	d.enqueueWorkflowContinuation(saved)
	d.signalWorkflowWait()
	return nil
}
