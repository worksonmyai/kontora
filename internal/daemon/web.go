package daemon

import (
	"bytes"
	"container/heap"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/frontmatter"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func (d *Daemon) webListenerToken() string {
	if d.pocketIDFallbackToken != "" {
		return d.pocketIDFallbackToken
	}
	return d.webToken
}

func (d *Daemon) startWebServer(cfg config.Web, pocketID *web.PocketID) (func(), error) {
	if cfg.Enabled == nil || !*cfg.Enabled {
		return func() {}, nil
	}
	hosts := cfg.BindHosts()
	if pocketID == nil && d.webToken == "" && slices.ContainsFunc(hosts, func(host string) bool { return !web.LoopbackHost(host) }) {
		// The origin checks stop a browser on another site and a rebound
		// hostname. They do not stop a direct client on the network, and
		// agents run with --dangerously-skip-permissions.
		d.log.Warn("web server is reachable off this machine with no token; anyone who can reach it can start agents",
			"hosts", hosts, "port", cfg.Port)
	}
	if web.UnspecifiedHost(cfg.Host) && len(cfg.AllowedHosts) == 0 {
		// A wildcard bind is not a name a client can send in Host, so it
		// is not an allowed host. Every address this daemon is then
		// reached at, other than loopback and its own hostname, gets a 403.
		d.log.Warn("web server binds every interface but answers only to loopback and this machine's hostname; list any other name or address you reach it by in web.allowed_hosts",
			"host", cfg.Host)
	}
	options := []web.ServerOption{web.WithBBOrigin(cfg.BBOrigin), web.WithTrustLoopback(cfg.TrustLoopback), web.WithVersion(d.version), web.WithListenHosts(hosts)}
	if pocketID != nil {
		options = append(options, web.WithPocketID(pocketID))
	}
	startup := d.config()
	options = append(options, web.WithPeers(startup.RemoteAccess, startup.RemoteServers))
	srv, err := web.New(d, d.broker, cfg.Host, cfg.Port, d.webListenerToken(), cfg.AllowedHosts, d.tmuxSession, d.log, options...)
	if err != nil {
		// Not transient: the UI baked into this binary does not compile,
		// and nothing about running on will change that. Carrying on would
		// leave the web port refusing connections for the whole run while
		// `kontora doctor` reports the free port as healthy.
		return nil, fmt.Errorf("building the web UI: %w", err)
	}
	stopRemote := d.startRemoteServers(srv, startup.RemoteServers)
	stopBinding := d.bindWebServer(srv)
	return func() {
		// Before the rest, so no late bind restores webAddr or outlives Shutdown.
		stopBinding()
		d.webAddr.Store(nil)
		stopRemote()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}, nil
}

// bindWebServer binds the addresses that are available and retries the others
// in the background. The returned function stops the retries and waits for them.
func (d *Daemon) bindWebServer(srv *web.Server) func() {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(map[string]bool)
	bind := func() error {
		err := srv.StartContext(ctx)
		if addr := srv.Addr(); addr != "" {
			d.webAddr.Store(&addr)
			d.webBoundOnce.Do(func() { close(d.webBound) })
		}
		for _, addr := range srv.Addrs() {
			if !started[addr] {
				started[addr] = true
				d.log.Info("web server started", "addr", addr)
			}
		}
		return err
	}
	err := bind()
	if err == nil {
		return cancel
	}
	d.log.Warn("web server failed to listen, retrying in the background", "err", err)
	var retries sync.WaitGroup
	retries.Go(func() {
		delay := time.Second
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			err := bind()
			if err == nil {
				return
			}
			delay = min(delay*2, 30*time.Second)
			d.log.Debug("web server still cannot listen", "err", err, "retry_in", delay)
		}
	})
	return func() { cancel(); retries.Wait() }
}

// RunningAgents returns the number of agents currently running.
func (d *Daemon) RunningAgents() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.running) + len(d.actionRuns) + len(d.retainedActionSlots) + int(d.automationActive.Load())
}

// ListTickets returns info for all tracked tickets.
func (d *Daemon) ListTickets(opts web.ListTicketsOptions) []web.TicketInfo {
	d.mu.Lock()
	defer d.mu.Unlock()

	cfg := d.config()
	tickets := make([]web.TicketInfo, 0, len(d.tickets))
	for _, ts := range d.tickets {
		// Only tickets whose status maps to a board column appear in the list.
		// This hides archived, plus foreign statuses (closed, tombstone, ...)
		// that have no column. All of them stay on disk and remain reachable
		// by ID via GetTicket, and a caller that asks for the complete set
		// gets them here too.
		if !opts.IncludeHidden && !cfg.IsBoardStatus(string(ts.ticket.Status)) && !ts.ticket.IsRunning() {
			continue
		}
		tickets = append(tickets, d.buildTicketInfo(cfg, ts, false))
	}
	return tickets
}

// GetTicket returns detailed info for a single ticket, including the body.
type ticketReadMode int

const (
	cachedTicket ticketReadMode = iota
	exactTicket
	overviewTicket
)

func (d *Daemon) GetTicket(id string) (web.TicketInfo, error) {
	return d.getTicket(id, cachedTicket)
}

func (d *Daemon) GetTicketDetail(id string) (web.TicketInfo, error) {
	return d.getTicket(id, exactTicket)
}

func (d *Daemon) GetTicketOverview(id string) (web.TicketInfo, error) {
	return d.getTicket(id, overviewTicket)
}

func (d *Daemon) getTicket(id string, mode ticketReadMode) (web.TicketInfo, error) {
	d.mu.Lock()
	ts, ok := d.tickets[id]
	if !ok {
		d.mu.Unlock()
		return web.TicketInfo{}, web.ErrTicketNotFound
	}
	cfg := d.config()
	dir := expandTilde(cfg.TicketsDir)
	var revision string
	if mode != cachedTicket && ticket.IsSafeID(id) && filepath.Clean(ts.filePath) == filepath.Join(dir, id+".md") {
		st, err := store.NewDiskRepo(dir).GetRegular(id)
		if err != nil {
			d.mu.Unlock()
			if errors.Is(err, os.ErrNotExist) {
				return web.TicketInfo{}, web.ErrTicketNotFound
			}
			return web.TicketInfo{}, err
		}
		ts = newTicketState(st.Ticket, st.FilePath)
		revision = d.reviewRevisionLocked(dir, st.Ticket)
	}
	var info web.TicketInfo
	t := ts.ticket
	// Match the desktop landing tab. Other tickets need their document on the first read.
	if mode == overviewTicket && !t.IsRunning() && t.Kind != ticket.KindEpic &&
		(t.Status == ticket.StatusHumanReview || t.Status == ticket.StatusDone) && len(t.History) > 0 && t.Summary != "" {
		info = d.projectTicketInfo(cfg, ts, app.BuildOverview(cfg, t), true)
		info.DocumentDeferred = true
		info.BodyHash = ticket.BodyHash(t.Body)
		count := 0
		for _, note := range ticket.ParseNotes(t.Body) {
			if note.ParentID == "" {
				count++
			}
		}
		info.NoteCount = &count
	} else {
		info = d.buildTicketDetailLocked(cfg, ts)
	}
	info.ReviewRevision = revision
	info.EditRevision = t.EditRevision()
	d.setFollowUpLinkLocked(&info, t)
	snapshot := runPreviewSnapshot(ts.ticket)
	path := ts.filePath
	d.mu.Unlock()

	if snapshot != nil {
		info.RunPreview = d.buildRunPreview(cfg, snapshot, path)
	}
	info.BotActions = d.botTicketActions(id)
	return info, nil
}

func (d *Daemon) setFollowUpLinkLocked(info *web.TicketInfo, t *ticket.Ticket) {
	if f := t.FollowUp; f != nil {
		source := d.tickets[f.Ticket]
		info.FollowUpLinkMissing = source != nil && (!slices.Contains(t.Links, f.Ticket) || !slices.Contains(source.ticket.Links, t.ID))
	}
}

func (d *Daemon) buildTicketDetailLocked(cfg *config.Config, ts *ticketState) web.TicketInfo {
	info := d.buildTicketInfo(cfg, ts, true)
	if ts.ticket.Status == ticket.StatusTodo {
		if notice := d.disk.notice.Load(); notice != nil {
			info.LaunchDelay = *notice
		}
	}
	info.BodyHash = ticket.BodyHash(info.Body)
	return info
}

func (d *Daemon) reviewRevisionLocked(dir string, t *ticket.Ticket) string {
	revision, err := app.ReviewRevision(t)
	if err != nil || ticket.CheckBoardControl(dir) != nil ||
		d.checkTransferAdmissionLocked(t.ID) != nil || d.checkReviewExecutionLocked(t) != nil {
		return ""
	}
	return revision
}

func runPreviewSnapshot(t *ticket.Ticket) *ticket.Ticket {
	if t.Kontora && t.Kind != ticket.KindEpic && t.Status == ticket.StatusOpen && t.ScheduledAt == "" {
		return t.Clone()
	}
	return nil
}

// CreateTicket creates a new ticket file and registers it in the daemon.
func (d *Daemon) CreateTicket(req web.CreateTicketRequest) (web.TicketInfo, error) {
	return d.CreateTicketContext(context.Background(), req)
}

// createTicket is the bot and plugin entry point. Its legacy request shape
// shares operator fields but does not confer permission to set them.
func (d *Daemon) createTicket(ctx context.Context, req web.CreateTicketRequest) (web.TicketInfo, error) {
	if req.Fields != nil || req.SchemaRevision != "" {
		return web.TicketInfo{}, invalidTicketInput("ticket fields require direct operator creation")
	}
	return d.CreateTicketContext(ctx, req)
}

func (d *Daemon) CreateTicketContext(ctx context.Context, req web.CreateTicketRequest) (web.TicketInfo, error) {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, "")
	if admissionErr != nil {
		return web.TicketInfo{}, admissionErr
	}
	defer release()
	cfg := d.config()
	plan, err := planTicketCreation(ctx, cfg, req, d.findBranchHandover(cfg, ""))
	if err != nil {
		return web.TicketInfo{}, err
	}
	if err := plan.resolved.CheckRepository(); err != nil {
		return web.TicketInfo{}, fmt.Errorf("creating ticket: %w", mapAppError(err))
	}
	if blocker := d.queuedCheckoutBlocker(ctx, plan); blocker != "" {
		return web.TicketInfo{}, fmt.Errorf("%w: %s Save the ticket as a draft", web.ErrInvalidState, strings.TrimSuffix(blocker, "."))
	}
	return d.publishTicketCreation(ctx, plan)
}

// queueCheckoutCheck refuses to queue a draft whose pull request or branch
// checkout is taken. Pickup and launch check again.
func (d *Daemon) queueCheckoutCheck(ctx context.Context, cfg *config.Config, id string) error {
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return err
	}
	var t *ticket.Ticket
	if ts, ok := d.tickets[id]; ok && ts.ticket != nil && ts.ticket.Status == ticket.StatusOpen && ts.ticket.HasCheckoutInput() {
		t = ts.ticket.Clone()
	}
	d.mu.Unlock()
	if t == nil {
		return nil
	}
	if invalid := validateWorkflowLaunchInputs(cfg, t); invalid != nil {
		return nil //nolint:nilerr // The queue transition reports an invalid input with its own error.
	}
	if blocker := d.checkoutPreflight(ctx, cfg, t.Inputs, t.Path, id); blocker != "" {
		return checkoutQueueRefusal{fmt.Errorf("%w: cannot queue ticket %s: %s", web.ErrInvalidState, id, blocker)}
	}
	return nil
}

// checkoutQueueRefusal marks a queue attempt that the checkout preflight
// refused, so a move does not fall back to a retry that skips the check.
type checkoutQueueRefusal struct{ err error }

func (r checkoutQueueRefusal) Error() string { return r.err.Error() }
func (r checkoutQueueRefusal) Unwrap() error { return r.err }

// queuedCheckoutBlocker checks the checkout of a ticket created as todo.
// A draft may name an occupied checkout; queueing it checks again.
func (d *Daemon) queuedCheckoutBlocker(ctx context.Context, plan *ticketCreationPlan) string {
	opts := plan.resolved.Opts()
	if opts.Status != string(ticket.StatusTodo) {
		return ""
	}
	return d.checkoutPreflight(ctx, plan.cfg, plan.inputs, opts.Path, "")
}

// ticketCreationPlan is a checked creation request before ID generation.
// Building it reads the board, config and lookups but writes nothing.
type ticketCreationPlan struct {
	cfg      *config.Config
	req      web.CreateTicketRequest
	inputs   ticket.InputValues
	uploads  map[string]string
	resolved cli.ResolvedNewTicket
	// followUp is written to the new ticket. precheck runs under the
	// creation lock, before publication.
	followUp *ticket.FollowUp
	precheck func(app.MutationRepository) error
}

func planTicketCreation(ctx context.Context, cfg *config.Config, req web.CreateTicketRequest, handover branchHandover) (*ticketCreationPlan, error) {
	// "none" is the opt-out sentinel, not a pipeline or agent name.
	// Checking here keeps the API answering 400 instead of 500.
	if req.Pipeline != "" && req.Pipeline != config.NoneSentinel {
		if _, ok := cfg.Pipelines[req.Pipeline]; !ok {
			return nil, fmt.Errorf("%w %q", web.ErrUnknownPipeline, req.Pipeline)
		}
	}
	if req.Agent != "" && req.Agent != config.NoneSentinel {
		if _, ok := cfg.Agents[req.Agent]; !ok {
			return nil, fmt.Errorf("%w %q", web.ErrUnknownAgent, req.Agent)
		}
	}

	if req.Fields != nil || req.SchemaRevision != "" {
		// Validate the full patch, including its encoded size, before issuing a
		// preview token or allocating an ID. Keep only detached, typed values.
		candidate, err := ticket.ParseBytes([]byte("---\n{}\n---\n"))
		if err != nil {
			return nil, err
		}
		if err := applyFieldPatch(candidate, cfg.TicketFields, creationFieldPatch(req)); err != nil {
			return nil, err
		}
		values := fieldState(candidate, cfg.TicketFields).Fields
		if len(values) != len(req.Fields) {
			return nil, invalidTicketInput("cannot store all requested ticket fields")
		}
		req.Fields = values
	}
	inputs, uploads, err := prepareCreateTicketInputs(ctx, cfg, &req, handover)
	if err != nil {
		return nil, err
	}
	resolved, err := cli.ResolveNewTicket(cfg, cli.NewOpts{
		Path:           req.Path,
		Pipeline:       req.Pipeline,
		Agent:          req.Agent,
		Status:         req.Status,
		Title:          req.Title,
		Body:           req.Body,
		Branch:         req.Branch,
		BaseBranch:     req.BaseBranch,
		RemoteBase:     inputs.HasCheckoutInput(),
		ScheduledAt:    req.ScheduledAt,
		Kind:           req.Kind,
		Parent:         req.Parent,
		Notify:         req.Notify,
		NotifyChannels: req.NotifyChannels,
	})
	if err != nil {
		return nil, fmt.Errorf("creating ticket: %w", mapAppError(err))
	}
	if err := validateRequiredInputs(cfg.Pipelines[resolved.Opts().Pipeline].Inputs, inputs); err != nil {
		return nil, err
	}
	if req.Template != "" {
		if err := checkTemplateProject(cfg, req.Template, resolved.Opts().Path); err != nil {
			return nil, err
		}
	}
	return &ticketCreationPlan{cfg: cfg, req: req, inputs: inputs, uploads: uploads, resolved: resolved}, nil
}

func (d *Daemon) publishTicketCreation(ctx context.Context, plan *ticketCreationPlan) (web.TicketInfo, error) {
	cfg, req, inputs := plan.cfg, plan.req, plan.inputs
	prepared, err := plan.resolved.Prepare(cfg)
	if err != nil {
		return web.TicketInfo{}, fmt.Errorf("creating ticket: %w", mapAppError(err))
	}
	t, err := ticket.ParseBytes(prepared.Data)
	if err != nil {
		return web.TicketInfo{}, fmt.Errorf("parsing prepared ticket: %w", err)
	}
	inputs, revokeFiles, err := d.publishTicketFiles(cfg, t, inputs, plan.uploads)
	if err != nil {
		return web.TicketInfo{}, err
	}
	published := false
	defer func() {
		if !published {
			revokeFiles()
		}
	}()
	chain := botTriggerChain(ctx)
	if err := applyTicketCreationFields(t, plan, inputs, chain, &prepared); err != nil {
		return web.TicketInfo{}, err
	}
	if plan.followUp != nil {
		if err := t.SetField("follow_up", plan.followUp); err != nil {
			return web.TicketInfo{}, err
		}
		if prepared.Data, err = t.Marshal(); err != nil {
			return web.TicketInfo{}, fmt.Errorf("serializing ticket: %w", err)
		}
	}
	path := filepath.Join(config.ExpandTilde(cfg.TicketsDir), prepared.ID+".md")
	var write event.PluginWrite
	if name := pluginWriter(ctx); name != "" {
		write = event.PluginWrite{Name: name, Kind: event.TicketCreated}
	}
	var info web.TicketInfo
	err = d.withTicketMutationScope(ctx, notify.OriginObserved, func(repo app.MutationRepository) error {
		if (req.Template != "" || len(inputs) > 0 || len(req.Fields) > 0) && d.config() != cfg {
			return fmt.Errorf("%w: configuration changed during ticket creation; retry", web.ErrInvalidState)
		}
		if plan.precheck != nil {
			if err := plan.precheck(repo); err != nil {
				return err
			}
		}
		if t.Parent != "" {
			parent, err := repo.Get(t.Parent)
			if err != nil {
				return fmt.Errorf("parent %s: %w", t.Parent, err)
			}
			if err := prepared.ValidateParent(parent.Ticket); err != nil {
				return err
			}
		}
		ts, err := d.publishNewTicketLocked(ctx, t, path, prepared.Data, notify.OriginObserved, write)
		published = err == nil || errors.Is(err, ticket.ErrPublished)
		if err != nil {
			return err
		}
		d.warnUnmatchedNotifyLocked(cfg, t)
		if t.Status == ticket.StatusTodo {
			d.enqueue(t)
		}
		// A new child moves its epic; a new epic settles against whatever children
		// already name it.
		change := epicPluginChange{writer: write.Name, triggerChain: chain}
		if t.Kind == ticket.KindEpic {
			d.rederiveEpicLocked(t.ID, "", change)
		} else {
			d.rederiveParentEpicLocked(t, change)
		}
		info = d.buildTicketInfo(cfg, ts, false)
		if ctx.Value(pluginTicketWriteKey{}) != nil {
			// Capture the creation revision before a queued run can claim the ticket.
			info.Revision = pluginTicketRevision(ts.ticket)
		}
		d.broadcastTicketUpdate(t.ID)
		d.signalSchedule()
		return nil
	})
	if err != nil {
		return web.TicketInfo{}, fmt.Errorf("creating ticket: %w", mapAppError(err))
	}
	return info, nil
}

func creationFieldPatch(req web.CreateTicketRequest) web.TicketFieldPatch {
	return web.TicketFieldPatch{Set: req.Fields, SchemaRevision: req.SchemaRevision}
}

func applyTicketCreationFields(t *ticket.Ticket, plan *ticketCreationPlan, inputs ticket.InputValues, chain []string, prepared *cli.PreparedNewTicket) error {
	at, scheduled := t.Schedule()
	queued := t.Status == ticket.StatusTodo && len(chain) > 0
	template := plan.req.Template
	if len(plan.req.Fields) > 0 {
		if err := applyFieldPatch(t, plan.cfg.TicketFields, creationFieldPatch(plan.req)); err != nil {
			return err
		}
	} else if template == "" && len(inputs) == 0 && !queued && (!scheduled || len(chain) == 0) {
		return nil
	}
	if queued {
		if err := setTicketRunTrigger(t, chain); err != nil {
			return err
		}
	}
	if scheduled && len(chain) > 0 {
		if err := t.SetScheduleWithTriggerChain(at, chain); err != nil {
			return fmt.Errorf("recording scheduled ticket ancestry: %w", err)
		}
	}
	if template != "" {
		if err := t.SetField("template", template); err != nil {
			return err
		}
	}
	if len(inputs) > 0 {
		if err := t.SetField("inputs", inputs); err != nil {
			return err
		}
	}
	data, err := t.Marshal()
	if err != nil {
		return fmt.Errorf("serializing ticket: %w", err)
	}
	prepared.Data = data
	return nil
}

// UploadTicket imports a ticket from raw .md file content.
func (d *Daemon) UploadTicket(content []byte) (web.TicketInfo, error) {
	release, admissionErr := d.ordinaryMutationAdmission("")
	if admissionErr != nil {
		return web.TicketInfo{}, admissionErr
	}
	defer release()
	cfg := d.config()
	content, err := materializeUploadMerges(content)
	if err != nil {
		return web.TicketInfo{}, fmt.Errorf("invalid ticket file: %w", err)
	}
	t, err := ticket.ParseBytes(content)
	if err != nil {
		return web.TicketInfo{}, fmt.Errorf("invalid ticket file: %w", err)
	}

	if t.Title() == "" {
		return web.TicketInfo{}, fmt.Errorf("ticket must have a title (# heading in body)")
	}

	// Always generate a fresh ID for uploaded tickets — the original ID is an
	// internal identifier with no semantic meaning worth preserving, and
	// accepting user-controlled IDs would allow path traversal via crafted
	// values like "../../etc/cron.d/evil".
	repoPath := t.Path
	if repoPath == "" {
		repoPath = "upload"
	}
	id, err := cli.GenerateID(cfg, repoPath)
	if err != nil {
		return web.TicketInfo{}, fmt.Errorf("generating ticket id: %w", err)
	}
	if err := t.SetField("id", id); err != nil {
		return web.TicketInfo{}, fmt.Errorf("setting ticket id: %w", err)
	}

	// Clamp status to open: an upload is a draft, not a run request. A schedule
	// goes with it, or the file names its own pickup time and the clamp buys
	// nothing — a past scheduled_at would have the daemon start the agent within
	// the second, on a ticket nobody has looked at.
	if err := t.SetField("status", string(ticket.StatusOpen)); err != nil {
		return web.TicketInfo{}, fmt.Errorf("setting ticket status: %w", err)
	}
	if err := t.ClearSchedule(); err != nil {
		return web.TicketInfo{}, fmt.Errorf("clearing %s: %w", ticket.FieldScheduledAt, err)
	}

	for _, field := range []string{"graph_state", "stage", "attempt", "started_at", "completed_at", "claimed_by", "invocation_id", "last_log", "last_error", "annotation_return_status", "running_status", "supervisor_state", ticket.FieldRunTrigger} {
		if err := t.DeleteField(field); err != nil {
			return web.TicketInfo{}, fmt.Errorf("clearing %s: %w", field, err)
		}
	}
	if err := t.SetField("imported_history_count", len(t.History)); err != nil {
		return web.TicketInfo{}, err
	}

	// Ensure created timestamp exists.
	if t.Created == nil {
		now := time.Now().UTC()
		if err := t.SetField("created", now); err != nil {
			return web.TicketInfo{}, fmt.Errorf("setting ticket created: %w", err)
		}
	}

	filePath := filepath.Join(config.ExpandTilde(cfg.TicketsDir), t.ID+".md")
	info, err := d.createTicketFile(t, filePath)
	if err != nil {
		return web.TicketInfo{}, fmt.Errorf("writing ticket file: %w", err)
	}
	return info, nil
}

func (d *Daemon) createTicketFile(t *ticket.Ticket, path string) (web.TicketInfo, error) {
	data, err := t.Marshal()
	if err != nil {
		return web.TicketInfo{}, err
	}
	ctx := context.Background()
	var info web.TicketInfo
	err = d.withTicketMutation(func(_ app.MutationRepository) error {
		ts, err := d.publishNewTicketLocked(ctx, t, path, data, notify.OriginRequest, event.PluginWrite{})
		if err != nil {
			return err
		}
		d.rederiveParentEpicLocked(t, epicPluginChange{})
		info = d.buildTicketInfo(d.config(), ts, false)
		d.broadcastTicketUpdate(t.ID)
		d.signalSchedule()
		return nil
	})
	return info, err
}

// Keep the board mutation lock and d.mu held through first observation.
func (d *Daemon) publishNewTicketLocked(ctx context.Context, t *ticket.Ticket, path string, data []byte, origin notify.Origin, write event.PluginWrite) (*ticketState, error) {
	dir := expandTilde(d.config().TicketsDir)
	if !ticket.IsSafeID(t.ID) || !ticket.IsCanonicalPath(path, t.ID) || filepath.Clean(filepath.Dir(path)) != filepath.Clean(dir) {
		return nil, fmt.Errorf("ticket id does not match destination")
	}
	if err := d.checkTransferAdmissionLocked(t.ID); err != nil {
		return nil, err
	}
	if err := ticket.RejectImportedOwnership(t); err != nil {
		return nil, err
	}
	if _, tracked := d.tickets[t.ID]; tracked {
		return nil, fmt.Errorf("ticket %s is already tracked: %w", t.ID, os.ErrExist)
	}
	for _, destination := range []string{path, filepath.Join(dir, t.ID+".notes.json")} {
		if _, err := os.Lstat(destination); err == nil {
			return nil, fmt.Errorf("%s: %w", destination, os.ErrExist)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	attribution := ticketWrite{plugin: write, triggerChain: botTriggerChain(ctx)}
	deltas, err := d.replacePluginTicket(t, path, data, true, attribution, func() error {
		d.recordSelfWrite(path, data)
		err := ticket.PublishNew(path, data, 0o644)
		if err != nil {
			d.forgetSelfWrite(path)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	ts := newTicketState(t, path)
	d.installTicketLocked(t.ID, ts)
	d.observeTicket(t, origin, attribution, deltas)
	d.reconcileDependentsLocked(t.ID)
	return ts, nil
}

// Materialize root merges so DeleteField cannot expose inherited provenance or schedules.
func materializeUploadMerges(content []byte) ([]byte, error) {
	fm, body, err := frontmatter.Split(string(content))
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(fm), &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return content, nil
	}
	root := doc.Content[0]
	if err := ticket.RejectGraphStateAliases(root); err != nil {
		return nil, err
	}
	hasMerge := false
	for i := 0; i < len(root.Content); i += 2 {
		hasMerge = hasMerge || root.Content[i].Tag == "!!merge"
	}
	if !hasMerge {
		return content, nil
	}

	budget := uploadYAMLBudget{nodes: 10_000, slots: 10_000, textBytes: 8 << 20}
	root, err = expandUploadAliases(root, make(map[*yaml.Node]bool), &budget)
	if err != nil {
		return nil, err
	}
	var validated map[string]any
	if err := root.Decode(&validated); err != nil {
		return nil, err
	}
	var fields map[string]yaml.Node
	if err := root.Decode(&fields); err != nil {
		return nil, err
	}
	original := root.Content
	root.Content = nil
	for i := 0; i < len(original); i += 2 {
		key := original[i]
		if key.Tag == "!!merge" {
			continue
		}
		value := fields[key.Value]
		root.Content = append(root.Content, key, &value)
		delete(fields, key.Value)
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		value := fields[key]
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &value)
	}
	out, err := yaml.Marshal(root)
	if err != nil {
		return nil, err
	}
	return []byte("---\n" + string(out) + "---\n" + body), nil
}

type uploadYAMLBudget struct {
	nodes     int
	slots     int
	textBytes int
}

// Removing a merge can remove anchors that other imported fields still reference.
func expandUploadAliases(node *yaml.Node, active map[*yaml.Node]bool, budget *uploadYAMLBudget) (*yaml.Node, error) {
	// The decoder skips shadowed merge values, but this copy visits every node.
	if budget.nodes == 0 {
		return nil, fmt.Errorf("YAML expansion limit exceeded in upload")
	}
	budget.nodes--
	if active[node] {
		return nil, fmt.Errorf("cyclic YAML alias in upload")
	}
	active[node] = true
	defer delete(active, node)
	if node.Kind == yaml.AliasNode {
		return expandUploadAliases(node.Alias, active, budget)
	}
	if len(node.Content) > budget.slots {
		return nil, fmt.Errorf("YAML expansion limit exceeded in upload")
	}
	budget.slots -= len(node.Content)
	// Strings share storage in the copy, but marshaling emits each occurrence.
	for _, text := range []string{node.Tag, node.Value, node.HeadComment, node.LineComment, node.FootComment} {
		if len(text) > budget.textBytes {
			return nil, fmt.Errorf("YAML expansion limit exceeded in upload")
		}
		budget.textBytes -= len(text)
	}
	cloned := *node
	cloned.Anchor = ""
	if cloned.Kind == yaml.ScalarNode && cloned.Tag != "!!str" {
		cloned.Style |= yaml.TaggedStyle
	}
	cloned.Content = make([]*yaml.Node, len(node.Content))
	for i, child := range node.Content {
		var err error
		cloned.Content[i], err = expandUploadAliases(child, active, budget)
		if err != nil {
			return nil, err
		}
	}
	return &cloned, nil
}

// ThemePreference returns the running dashboard preference without projecting the full config.
func (d *Daemon) ThemePreference() string {
	return d.config().Web.ThemePreference()
}

func (d *Daemon) configRevision(cfg *config.Config) int64 {
	return max(d.initialConfigRevision, cfg.RuntimeRevision)
}

// GetConfig returns available pipelines, agents and the daemon's runtime identity.
func (d *Daemon) GetConfig() web.ConfigInfo {
	cfg := d.config()
	catalog := cfg.PluginCatalog()
	homeDir, _ := os.UserHomeDir()
	var ticketsDir, socket string
	if identity := d.storeIdentity.Load(); identity != nil {
		ticketsDir = *identity
	}
	if discovered := d.tmuxSocket.Load(); discovered != nil {
		socket = *discovered
	}
	pipelines := slices.Sorted(maps.Keys(cfg.Pipelines))
	infos := make([]web.PipelineInfo, len(pipelines))
	for i, name := range pipelines {
		pipeline := cfg.Pipelines[name]
		steps := pipeline.Legacy
		stageNames := make([]string, len(steps))
		stageAgents := make([]string, len(steps))
		maxRetries := make([]int, len(steps))
		for j, s := range steps {
			stageNames[j] = s.Stage
			stageAgents[j] = s.Agent
			maxRetries[j] = s.MaxRetries
		}
		var defaultAgent string
		if len(steps) > 0 {
			defaultAgent = steps[0].Agent
		}
		infos[i] = web.PipelineInfo{Name: name, Stages: stageNames, StageAgents: stageAgents, MaxRetries: maxRetries, DefaultAgent: defaultAgent,
			Inputs: append([]config.InputDefinition{}, pipeline.Inputs...), Pushes: pipeline.Pushes,
			GraphDefinition: app.BuildGraphDefinitionWithCatalog(pipeline.Graph, catalog)}
	}
	templates := make([]web.TemplateInfo, 0, len(cfg.Templates))
	for _, id := range slices.Sorted(maps.Keys(cfg.Templates)) {
		tmpl := cfg.Templates[id]
		tmpl.Inputs = append([]config.InputDefinition{}, tmpl.Inputs...)
		templates = append(templates, web.TemplateInfo{ID: id, TicketTemplate: tmpl})
	}
	agents := slices.Sorted(maps.Keys(cfg.Agents))
	agentInfos := make([]web.AgentInfo, len(agents))
	botAgents := make([]string, 0, len(agents))
	for i, name := range agents {
		agent := cfg.Agents[name]
		if agent.Kind() != "" {
			botAgents = append(botAgents, name)
		}
		model, effort := agent.Effective("", "")
		agentInfos[i] = web.AgentInfo{
			Name:   name,
			Model:  model,
			Effort: effort,
		}
	}
	projectNames := slices.Sorted(maps.Keys(cfg.Projects))
	projects := make([]web.ProjectInfo, len(projectNames))
	for i, name := range projectNames {
		p := cfg.Projects[name]
		projects[i] = web.ProjectInfo{
			Name:              name,
			Path:              p.Path,
			GitHubRepo:        p.GitHubRepository(name),
			ResolvedPath:      config.NormalizeRepoPath(p.Path),
			Pipeline:          p.Pipeline,
			EpicChildPipeline: p.EpicChildPipeline,
			Agent:             p.Agent,
			ArtifactAgent:     p.ArtifactAgent,
			BranchPrefix:      p.BranchPrefix,
			NotifyChannels:    p.NotifyChannels,
			Notify:            p.Notify,
		}
	}
	var channelTypes []config.PluginChannelTypeInfo
	var waitModes []config.PluginWaitModeInfo
	var actionModes []config.PluginActionModeInfo
	if catalog != nil {
		channelTypes = catalog.ChannelTypes()
		waitModes = catalog.WaitModes()
		actionModes = catalog.ActionModes()
	}
	settings := &web.ConfigSettings{MaxConcurrentAgents: new(cfg.MaxConcurrentAgents)}
	if cfg.AutoPickUp != nil {
		settings.AutoPickUp = new(*cfg.AutoPickUp)
	}
	if cfg.Assistant.Enabled() {
		settings.AssistantAutonomy = new(cfg.Assistant.Autonomy)
		settings.AssistantStream = new(cfg.Assistant.StreamEnabled())
	}
	hostname, _ := os.Hostname()
	var fieldRevision string
	if len(cfg.TicketFields) > 0 {
		fieldRevision = cfg.TicketFields.Revision()
	}
	return web.ConfigInfo{
		TicketFields:          cfg.TicketFields.Clone(),
		TicketFieldRevision:   fieldRevision,
		InstanceNameSynthetic: d.instanceNameSynthetic,
		Hostname:              hostname,
		InstanceColor:         cfg.InstanceColor,

		ConfigPath:      d.configPath,
		LogsDir:         cfg.LogsDir,
		InstanceName:    d.instanceName,
		HomeDir:         homeDir,
		TicketsDir:      ticketsDir,
		TmuxSession:     d.tmuxSession,
		TmuxSocket:      socket,
		Theme:           cfg.Web.ThemePreference(),
		Revision:        d.configRevision(cfg),
		Settings:        settings,
		Pipelines:       pipelines,
		PipelineInfos:   infos,
		Templates:       templates,
		Agents:          agents,
		AgentInfos:      agentInfos,
		BotAgents:       botAgents,
		Projects:        projects,
		DefaultAgent:    cfg.DefaultAgent,
		DefaultPipeline: cfg.DefaultPipeline,
		Author:          cfg.Author,
		BranchPrefix:    cfg.BranchPrefix,
		CustomStatuses:  cfg.Statuses,
		Channels:        slices.Sorted(maps.Keys(cfg.Notifications.Channels)),
		DefaultChannels: cfg.Notifications.Default,
		DefaultNotify:   cfg.Notifications.DefaultStatuses,
		ChannelTypes:    channelTypes,
		WaitModes:       waitModes,
		ActionModes:     actionModes,
		WebViews:        cfg.PluginWebViews(),
	}
}

func (d *Daemon) ListPlugins() []registry.Status {
	if r := d.plugins(); r != nil {
		return r.List()
	}
	return nil
}

func (d *Daemon) ReloadPlugin(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()

	if !slices.ContainsFunc(d.ListPlugins(), func(status registry.Status) bool { return status.Name == name }) {
		return fmt.Errorf("%w: %q", web.ErrPluginNotFound, name)
	}
	// Skip work if the caller disconnected while waiting for another reload.
	// Once started, reload uses the daemon's lifetime, not the HTTP request's.
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := d.reloadConfigLocked()
	return err
}

func (d *Daemon) ordinaryMutationAdmission(id string) (func(), error) {
	return d.ordinaryMutationAdmissionContext(context.Background(), id)
}

func (d *Daemon) ordinaryMutationAdmissionContext(ctx context.Context, id string) (func(), error) {
	return d.lockOrdinaryMutation(ctx, id, ticket.LockOrdinaryRouting)
}

// DeleteTicket removes the ticket markdown file without triggering worktree cleanup.
func (d *Daemon) DeleteTicket(id string) error {
	return d.deleteTicket(context.Background(), id)
}

func (d *Daemon) deleteTicket(ctx context.Context, id string) error {
	err := d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		ts, ok := d.tickets[id]
		if !ok {
			return web.ErrTicketNotFound
		}
		if err := d.checkTransferAdmissionLocked(id); err != nil {
			return err
		}
		if err := ticket.RejectImportedOwnership(ts.ticket); err != nil {
			return err
		}
		filePath := ts.filePath
		if err := d.guardDeletePath(filePath); err != nil {
			return err
		}
		st, err := repo.Get(id)
		current := ts.ticket
		if err == nil {
			if filepath.Clean(st.FilePath) != filepath.Clean(filePath) {
				return fmt.Errorf("ticket path changed")
			}
			current = st.Ticket
		} else if !errors.Is(err, app.ErrNotFound) {
			return err
		}
		if err := errors.Join(refuseActionRun(ts.ticket, "delete"), refuseActionRun(current, "delete")); err != nil {
			return err
		}
		if ts.ticket.HasWorkflowWaitAuthority() || current.HasWorkflowWaitAuthority() || d.workflowProbeActiveLocked(id) {
			return fmt.Errorf("%w: cancel the active workflow wait before deleting ticket %s", web.ErrInvalidState, id)
		}
		if err := d.conditionDeleteBlockLocked(current); err != nil {
			return err
		}
		sidecar, err := ticket.NoteSidecarPath(filepath.Dir(filePath), id)
		if err != nil {
			return err
		}
		// Check and detach all current children under the same lock as deletion.
		// Otherwise pickup could claim a child after preflight but before Save.
		if current.Kind == ticket.KindEpic {
			if err := d.orphanEpicChildrenLocked(repo, filepath.Dir(filePath), id); err != nil {
				return err
			}
		}
		if err := os.Remove(filePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if cancel := d.running[id]; cancel != nil {
			cancel()
		}
		d.removeQueuedLocked(id)
		// The watcher may not have adopted a recent archive edit. Preserve
		// archive membership evidence from either the cached or on-disk ticket.
		deleted := *ts
		if current.Status == ticket.StatusArchived {
			deleted.ticket = current
		}
		d.broadcastTicketDeleted(&deleted)
		d.removeTicketLocked(id)
		d.forgetNotifyLocked(id)
		d.reconcileDependentsLocked(id)
		if current.Parent != "" {
			d.rederiveEpicLocked(current.Parent, "", epicPluginChange{triggerChain: botTriggerChain(ctx)})
		}
		if err := os.Remove(sidecar); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		d.revokeTicketFiles(d.config(), id)
		return nil
	})
	if errors.Is(err, ticket.ErrManaged) {
		return fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	}
	return mapAppError(err)
}

func (d *Daemon) conditionDeleteBlockLocked(t *ticket.Ticket) error {
	cfg := d.config()
	if workflowConditionJournalExists(cfg, t.ID) {
		return fmt.Errorf("%w: cannot delete ticket %s while a workflow condition journal exists", web.ErrInvalidState, t.ID)
	}
	if claim := d.executions[t.ID]; claim != nil {
		if graph := cfg.Pipelines[claim.expected.pipeline].Graph; graph != nil {
			if node, ok := graph.Node(claim.expected.stage); ok && node.CommandCondition() {
				return fmt.Errorf("%w: wait for the workflow condition to stop before deleting ticket %s", web.ErrInvalidState, t.ID)
			}
		}
	}
	return nil
}

func (d *Daemon) orphanEpicChildrenLocked(repo app.MutationRepository, dir, epicID string) error {
	// Discovery must see children the watcher has not indexed and children
	// which the scoped List would hide because of a pending transfer.
	stored, err := store.NewDiskRepo(dir).List()
	if err != nil {
		return err
	}
	var children []*app.StoredTicket
	for _, st := range stored {
		child := st.Ticket
		if child.Parent != epicID || child.ID == epicID {
			continue
		}
		if err := d.checkTransferAdmissionLocked(child.ID); err != nil {
			return err
		}
		if err := d.guardParentChangeLocked(child); err != nil {
			return err
		}
		if err := child.SetField("parent", ""); err != nil {
			return err
		}
		children = append(children, st)
	}
	for _, st := range children {
		if err := repo.Save(st); err != nil {
			return fmt.Errorf("clearing parent on %s: %w", st.Ticket.ID, err)
		}
		d.broadcastTicketUpdate(st.Ticket.ID)
	}
	return nil
}

func (d *Daemon) guardDeletePath(filePath string) error {
	ticketsDir, err := filepath.Abs(config.ExpandTilde(d.config().TicketsDir))
	if err != nil {
		return fmt.Errorf("resolve tickets dir: %w", err)
	}
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return fmt.Errorf("resolve ticket path: %w", err)
	}
	if filepath.Dir(absPath) != ticketsDir {
		return fmt.Errorf("%w: file outside tickets dir", web.ErrDeleteRejected)
	}
	if !strings.EqualFold(filepath.Ext(absPath), ".md") {
		return fmt.Errorf("%w: non-markdown ticket file", web.ErrDeleteRejected)
	}
	return nil
}

// PauseTicket parks a running ticket or disarms its workflow wait.
func (d *Daemon) PauseTicket(id string) error {
	return d.pauseTicketRequest(context.Background(), id)
}

func (d *Daemon) pauseTicketRequest(ctx context.Context, id string) error {
	release, admissionErr := d.ordinaryMutationPreflight(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	var cancel func()
	err := d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if t.IsPassiveEpic() {
			return fmt.Errorf("%w: %s is an epic, its status is derived from its children", web.ErrInvalidState, id)
		}
		waiting := t.HasWorkflowWaitAuthority()
		// The journal can precede the ticket binding. Preserve its revision even
		// without invocation_id; an unreadable journal also requires recovery.
		if waiting && t.InvocationID == "" {
			rec, err := loadExecution(d.config(), id)
			if errors.Is(err, os.ErrNotExist) || (err == nil && !executionLifecycleMatches(t, rec)) {
				if _, err := app.PauseWorkflowWait(t); err != nil {
					return err
				}
			}
		}
		if disarmed, err := d.disarmSupervisorLocked(t); err != nil || disarmed {
			if err != nil {
				return err
			}
			cancel = func() {}
			return repo.Save(st)
		}
		if !t.IsRunning() && !waiting {
			return fmt.Errorf("%w: cannot pause ticket %s in status %s (only a running ticket or workflow wait can be paused)", web.ErrInvalidState, id, t.Status)
		}
		if err := t.SetField("status", "paused"); err != nil {
			return err
		}
		if err := t.SetField("last_error", ""); err != nil {
			return err
		}
		// Once Pause is saved, another operator can start a different visit.
		cancel = d.ticketCancellationLocked(id)
		return repo.Save(st)
	})
	if err != nil {
		return mapAppError(err)
	}
	cancel()
	d.signalWorkflowWait()
	d.broadcastTicketUpdateLocking(id)
	return nil
}

// RetryTicket resets a non-running ticket to todo and re-enqueues it.
func (d *Daemon) RetryTicket(id string) error {
	return d.retryTicket(context.Background(), id)
}

func (d *Daemon) retryTicket(ctx context.Context, id string) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	return d.retryTicketRequest(ctx, id, true)
}

func (d *Daemon) prepareActiveEpicRun(svc *app.Service, cfg *config.Config, id string) (*app.PreparedExecutionSettings, error) {
	initial, err := store.NewDiskRepo(cfg.TicketsDir).GetRegular(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil, web.ErrTicketNotFound
	}
	if err != nil {
		return nil, err
	}
	t := initial.Ticket
	if err := ticket.RejectImportedOwnership(t); err != nil {
		return nil, err
	}
	if !t.IsAgentEpic() || (t.Status != ticket.StatusOpen && t.Status != ticket.StatusTodo) {
		return nil, nil
	}
	// Epic preparation reads other tickets before the mutation lock.
	if err := ticket.CheckOrdinaryWrite(expandTilde(cfg.TicketsDir)); err != nil {
		return nil, err
	}
	return svc.PrepareExecutionSettings(t)
}

// RunTicket enqueues a ticket in open or todo status for processing, moving an
// open one to todo first and dropping any schedule it was waiting on: an
// explicit run is the answer to "now", so the timestamp has nothing left to do.
//
// The mutation holds d.mu so it cannot overwrite a scheduler claim. An explicit
// run queues the saved ticket even when auto_pick_up is off.
func (d *Daemon) RunTicket(id string) error {
	return d.runTicketRequest(context.Background(), id)
}

func (d *Daemon) runTicketRequest(ctx context.Context, id string) error {
	release, admissionErr := d.ordinaryMutationPreflight(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	initialCfg := d.config()
	if err := d.queueCheckoutCheck(ctx, initialCfg, id); err != nil {
		return err
	}
	// Resolve Git identities outside the mutation lock. Validate the snapshot
	// inside the lock before retargeting children.
	svc := d.buildServiceContext(ctx)
	prepared, err := d.prepareActiveEpicRun(svc, initialCfg, id)
	if err != nil {
		return mapAppError(err)
	}
	activateEpic := false
	var retargeted []string
	write := &workflowRunWrite{}
	err = d.withTicketMutationContext(context.WithValue(ctx, workflowRunWriteKey{}, write), func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if t.HasWorkflowWaitAuthority() || d.workflowProbeActiveLocked(id) {
			return fmt.Errorf("%w: workflow wait owns the next transition; use retry after its probe stops", web.ErrInvalidState)
		}
		if !t.Kontora {
			return fmt.Errorf("%w: ticket is not initialized", web.ErrInvalidState)
		}
		cfg := d.config()
		if err := d.settleOpenWorkflowInvocationLocked(cfg, repo, st, write); err != nil {
			return err
		}
		// d.running is registered when the scheduler claims the ticket, before the
		// file says in_progress. Without this the run is enqueued a second time
		// while the first is still starting, and the scheduler pops it, finds it
		// running and puts it straight back.
		if _, running := d.running[id]; running {
			return fmt.Errorf("%w: ticket %s is already running", web.ErrInvalidState, id)
		}
		if t.IsPassiveEpic() {
			if t.Status == ticket.StatusArchived {
				return fmt.Errorf("%w: cannot start archived epic %s", web.ErrInvalidState, id)
			}
			activateEpic = true
			return nil
		}
		if err := validateTicketRunRequest(cfg, t); err != nil {
			return err
		}
		if t.IsAgentEpic() {
			if cfg != initialCfg {
				return fmt.Errorf("%w: configuration changed; retry the operation", web.ErrInvalidState)
			}
			if err := prepared.Validate(repo, t); err != nil {
				return err
			}
		}
		changed, err := applyTicketRunRequest(cfg, t, botTriggerChain(ctx))
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if t.IsAgentEpic() {
			retargeted, err = app.SaveRetargetedEpic(repo, cfg, st, changed)
			if err != nil || changed {
				return err
			}
		}
		if changed {
			return repo.Save(st)
		}
		// Enqueue and pickup must see this read even when no write was needed.
		d.setTicketState(id, t.Clone(), st.FilePath)
		return nil
	})
	for _, childID := range retargeted {
		d.broadcastTicketUpdateLocking(childID)
	}
	if err != nil {
		return mapAppError(err)
	}
	if activateEpic {
		_, err := svc.Init(id, app.InitRequest{Status: string(ticket.StatusTodo)})
		return mapAppError(err)
	}
	(&daemonRuntime{d: d}).Enqueue(&ticket.Ticket{ID: id, Kontora: true})
	d.broadcastTicketUpdateLocking(id)
	d.signalSchedule()
	return nil
}

func applyTicketRunRequest(cfg *config.Config, t *ticket.Ticket, chain []string) (bool, error) {
	changed, err := app.ApplyNotifyDefaults(cfg, t)
	if err != nil {
		return false, err
	}
	// An explicit plugin run can claim an already queued ticket without
	// changing its status. Save its ancestry before the scheduler sees it.
	if t.Status == ticket.StatusTodo && len(chain) != 0 {
		if err := setTicketRunTrigger(t, chain); err != nil {
			return false, err
		}
		changed = true
	}
	if t.Status != ticket.StatusOpen && t.ScheduledAt == "" {
		return changed, nil
	}
	if err := t.SetField("status", string(ticket.StatusTodo)); err != nil {
		return false, err
	}
	if err := t.SetField("last_error", ""); err != nil {
		return false, err
	}
	return true, t.ClearSchedule()
}

func validateTicketRunRequest(cfg *config.Config, t *ticket.Ticket) error {
	if err := app.ValidateWorkflowReentry(cfg, t); err != nil {
		return err
	}
	if t.Status != ticket.StatusOpen && t.Status != ticket.StatusTodo {
		return fmt.Errorf("%w: cannot run ticket in status %s (must be open or todo)", web.ErrInvalidState, t.Status)
	}
	if err := validateWorkflowLaunchInputs(cfg, t); err != nil {
		return fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	}
	return nil
}

func (d *Daemon) SkipStage(id string) error {
	_, err := d.ChangeTicketStage(id, nil, "")
	return err
}

func (d *Daemon) SetStage(id string, stage string) error {
	_, err := d.ChangeTicketStage(id, &stage, "")
	return err
}

func (d *Daemon) ChangeTicketStage(id string, target *string, expectedKind string) (web.TicketInfo, error) {
	return d.changeTicketStage(context.Background(), id, target, expectedKind)
}

func (d *Daemon) changeTicketStage(ctx context.Context, id string, target *string, expectedKind string) (web.TicketInfo, error) {
	var graphChanged bool
	var noOp *ticketState
	var noOpConfig *config.Config
	var noOpInfo web.TicketInfo
	runtime := &daemonRuntime{d: d}
	repo := store.NewDaemonRepo(store.DaemonRepoCallbacks{
		WithMutation: func(legacy func(app.MutationRepository) error) error {
			// Release acceptance takes this lock before board and ticket admission.
			if err := lockWithContext(ctx, &workflowEventsMu); err != nil {
				return err
			}
			defer workflowEventsMu.Unlock()
			release, err := d.ordinaryMutationAdmissionContext(ctx, id)
			if err != nil {
				return err
			}
			defer release()
			return d.withTicketMutationContext(ctx, func(scoped app.MutationRepository) error {
				st, err := scoped.Get(id)
				if err != nil {
					return err
				}
				cfg := d.config()
				graph := st.Ticket.GraphState != nil || cfg.Pipelines[st.Ticket.Pipeline].IsGraph()
				kind := web.StagePipelineLegacy
				if graph {
					kind = web.StagePipelineGraph
				}
				if expectedKind != "" && expectedKind != kind {
					return fmt.Errorf("%w: expected a %s pipeline, but the daemon has a %s pipeline; check kontora view and retry after config reload", web.ErrInvalidState, expectedKind, kind)
				}
				if graph {
					graphChanged, err = d.overrideWorkflowStageLocked(cfg, scoped, st, target)
					if err == nil && !graphChanged {
						noOp = newTicketState(st.Ticket, st.FilePath)
						noOpConfig = cfg
						noOpInfo = d.buildTicketInfo(cfg, noOp, true)
					}
					return err
				}
				// A paused file does not prove that the runner or review has stopped.
				_, running := d.running[id]
				_, live := d.liveRuns[id]
				_, annotating := d.plannotator[id]
				if running || live || annotating {
					return fmt.Errorf("%w: cannot change the stage of ticket %s while execution or review is active; pause first and wait for the agent and review to stop", app.ErrInvalidState, id)
				}
				if err := d.GuardTicketLaunch(id, "", "", ""); err != nil {
					return fmt.Errorf("%w: %w", app.ErrInvalidState, err)
				}
				return legacy(scoped)
			})
		},
	})
	svc := app.New(d.config, repo, runtime)
	var err error
	if target == nil {
		_, err = svc.Skip(id)
	} else {
		_, err = svc.SetStage(id, *target)
	}
	if err != nil {
		return web.TicketInfo{}, mapAppError(err)
	}
	if noOp != nil {
		if snapshot := runPreviewSnapshot(noOp.ticket); snapshot != nil {
			noOpInfo.RunPreview = d.buildRunPreview(noOpConfig, snapshot, noOp.filePath)
		}
		return noOpInfo, nil
	}
	if graphChanged {
		d.signalSchedule()
		runtime.BroadcastUpdated(id)
	}
	return d.GetTicket(id)
}

// MoveTicket sets a ticket's status to newStatus with transition validation.
func (d *Daemon) MoveTicket(id string, newStatus string) error {
	return d.moveTicket(context.Background(), id, newStatus)
}

func (d *Daemon) moveTicket(ctx context.Context, id string, newStatus string) error {
	release, admissionErr := d.ordinaryMutationPreflight(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return err
	}
	ts, known := d.tickets[id]
	isEpic := known && ts.ticket.IsPassiveEpic()
	d.mu.Unlock()
	if isEpic {
		return fmt.Errorf("%w: %s is an epic, its status is derived from its children", web.ErrInvalidState, id)
	}

	switch newStatus {
	case "paused":
		return d.pauseTicketRequest(ctx, id)
	case "todo", "in_progress":
		t, err := d.readTicketForMove(ctx, id)
		if err != nil {
			return err
		}
		if workflowWait(t) != nil {
			return fmt.Errorf("%w: use retry to re-arm the workflow wait", web.ErrInvalidState)
		}
		if t.Status == ticket.StatusOpen || t.Status == ticket.StatusTodo {
			return d.runTicketRequest(ctx, id)
		}
		// Retry reads related tickets before it takes the mutation lock.
		if t.IsAgentEpic() || t.Parent != "" {
			if err := ticket.CheckOrdinaryWrite(expandTilde(d.config().TicketsDir)); err != nil {
				return mapAppError(err)
			}
		}
		return d.retryTicketRequest(ctx, id, false)
	default:
		switch newStatus {
		case "open", "done", "cancelled", "human_review":
			// valid
		default:
			if !d.config().IsCustomStatus(newStatus) {
				return fmt.Errorf("%w: unknown status %q", web.ErrInvalidState, newStatus)
			}
		}
		status := ticket.Status(newStatus)
		if isTerminalOverride(status) {
			ctx = context.WithValue(ctx, terminalTransitionKey{}, id)
		}
		_, err := d.buildServiceContext(ctx).SetStatus(id, status)
		return mapAppError(err)
	}
}

func (d *Daemon) CompleteReview(ctx context.Context, id string, req web.ReviewCompleteRequest) (web.TicketInfo, error) {
	return d.completeReview(ctx, id, req, nil)
}

// completeReview runs authorize, if set, inside the mutation with d.mu held.
func (d *Daemon) completeReview(ctx context.Context, id string, req web.ReviewCompleteRequest, authorize func() error) (web.TicketInfo, error) {
	if !ticket.IsSafeID(id) {
		return web.TicketInfo{}, fmt.Errorf("%w: invalid ticket ID", web.ErrInvalidConfig)
	}
	if err := req.Validate(); err != nil {
		return web.TicketInfo{}, fmt.Errorf("%w: %v", web.ErrInvalidConfig, err)
	}
	ctx = context.WithValue(ctx, terminalTransitionKey{}, id)
	var info web.TicketInfo
	repo := store.NewDaemonRepo(store.DaemonRepoCallbacks{
		WithMutation: func(complete func(app.MutationRepository) error) error {
			return d.withTicketMutationContext(ctx, func(scoped app.MutationRepository) error {
				if err := complete(scoped); err != nil {
					return err
				}
				// Confirm the saved transition even if another request moves the ticket next.
				info = d.buildTicketDetailLocked(d.config(), d.tickets[id])
				return nil
			})
		},
	})
	svc := app.New(d.config, repo, &daemonRuntime{d: d})
	_, err := svc.CompleteReview(id, req.ReviewRevision, func(t *ticket.Ticket) error {
		if authorize != nil {
			if err := authorize(); err != nil {
				return err
			}
		}
		return d.checkReviewExecutionLocked(t)
	})
	switch {
	case errors.Is(err, app.ErrNotFound):
		return web.TicketInfo{}, fmt.Errorf("%w: ticket %s is no longer on the primary board", web.ErrInvalidState, id)
	case errors.Is(err, ticket.ErrManaged):
		return web.TicketInfo{}, fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	case err != nil:
		return web.TicketInfo{}, mapAppError(err)
	}
	info.BotActions = d.botTicketActions(id)
	return info, nil
}

// errReviewHeld marks a refusal that can end without a change to the ticket.
var errReviewHeld = errors.New("review held")

func (d *Daemon) checkReviewExecutionLocked(t *ticket.Ticket) error {
	id := t.ID
	_, running := d.running[id]
	_, live := d.liveRuns[id]
	_, recovering := d.recoveredReservations[id]
	_, waiting := d.waiting[id]
	_, reviewing := d.plannotator[id]
	cfg := d.config()
	if d.claimedElsewhere(t) || running || live || recovering || waiting || reviewing || d.executions[id] != nil ||
		d.workflowProbeActiveLocked(id) || d.workflowPluginPolls[id] != nil || d.workflowProbeRecoveryPendingLocked(id) ||
		workflowConditionJournalExists(cfg, id) || workflowControlPending(cfg, id) {
		return &mappedError{errReviewHeld, fmt.Errorf("%w: execution or a wait still owns ticket %s", web.ErrInvalidState, id)}
	}
	if _, err := os.Lstat(executionPath(cfg, id)); !errors.Is(err, os.ErrNotExist) {
		return &mappedError{errReviewHeld, fmt.Errorf("%w: ticket %s has an unresolved invocation", web.ErrInvalidState, id)}
	}
	return nil
}

// ListArchivedTickets returns every primary archived ticket in no particular order.
func (d *Daemon) ListArchivedTickets() []web.ArchivedTicketInfo {
	rows, _ := d.listArchivedTickets(context.Background())
	return rows
}

// historyWallSeconds is the interval from the first run that started to the
// last one that completed, so a ticket that ran three times reports the span of
// all three rather than the newest. Zero when no run has both ends.
func historyWallSeconds(history []ticket.HistoryEntry) int {
	var first, last *time.Time
	for i := range history {
		if h := history[i].StartedAt; h != nil && first == nil {
			first = h
		}
		if h := history[i].CompletedAt; h != nil {
			last = h
		}
	}
	if first == nil || last == nil {
		return 0
	}
	secs := int(last.Sub(*first).Seconds())
	if secs < 0 {
		return 0
	}
	return secs
}

// ArchiveTicket archives one closed ticket from the web UI.
func (d *Daemon) ArchiveTicket(id string, note string) error {
	return d.archiveTicket(context.Background(), id, note)
}

func (d *Daemon) archiveTicket(ctx context.Context, id, note string) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	ctx = context.WithValue(ctx, terminalTransitionKey{}, id)
	ctx = context.WithValue(ctx, archiveTransitionKey{}, id)
	_, err := d.buildServiceContext(ctx).ArchiveTicket(id, note, app.ArchivedByWeb)
	return mapAppError(err)
}

var _ web.BulkArchiveService = (*Daemon)(nil)

// ArchiveTickets archives several closed tickets in one mutation. If a save
// fails, the error names the tickets already archived.
func (d *Daemon) ArchiveTickets(ctx context.Context, req web.ArchiveTicketsRequest) (web.ArchiveTicketsResponse, error) {
	if err := req.Validate(); err != nil {
		return web.ArchiveTicketsResponse{}, err
	}
	release, err := d.ordinaryMutationAdmissionContext(ctx, req.Tickets[0].ID)
	if err != nil {
		return web.ArchiveTicketsResponse{}, err
	}
	defer release()
	targets := make([]app.ArchiveTarget, len(req.Tickets))
	batch := make(ticketBatch, len(req.Tickets))
	for i, ref := range req.Tickets {
		if err := d.ordinaryMutationAllowedContext(ctx, ref.ID); err != nil {
			return web.ArchiveTicketsResponse{}, err
		}
		targets[i] = app.ArchiveTarget{ID: ref.ID, Revision: ref.Revision}
		batch[ref.ID] = true
	}
	ctx = context.WithValue(ctx, terminalTransitionKey{}, batch)
	ctx = context.WithValue(ctx, archiveTransitionKey{}, batch)
	result, err := d.buildServiceContext(ctx).ArchiveTickets(targets)
	if err != nil {
		return web.ArchiveTicketsResponse{}, mapAppError(result.WithArchived(err))
	}
	return web.ArchiveTicketsResponse{Archived: result.IDs()}, nil
}

// RestoreTicket returns an archived ticket to the status it was archived from.
func (d *Daemon) RestoreTicket(id string) error {
	return d.restoreTicket(context.Background(), id)
}

func (d *Daemon) restoreTicket(ctx context.Context, id string) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	ctx = context.WithValue(ctx, archiveTransitionKey{}, id)
	_, err := d.buildServiceContext(ctx).RestoreTicket(id)
	return mapAppError(err)
}

// AddNote appends a note to a ticket's body, using the same persistence as the
// local cli.Note path. An empty author signs as the configured one, so a note
// from the web composer carries the name of the person running the daemon.
func (d *Daemon) AddNote(id string, req web.AddNoteRequest) error {
	return d.addNote(context.Background(), id, req)
}

func (d *Daemon) addNote(ctx context.Context, id string, req web.AddNoteRequest) error {
	release, admissionErr := d.ordinaryMutationPreflight(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	author := req.Author
	if author == "" {
		author = d.config().Author
	}
	return d.mutateTicketContext(ctx, id, func(t *ticket.Ticket) error {
		_, err := t.AddNote(ticket.AddNoteOptions{
			Text:     req.Text,
			Author:   author,
			ParentID: req.Parent,
			At:       time.Now(),
		})
		return err
	})
}

// EditNote replaces one note's text and flags its byline as edited.
func (d *Daemon) EditNote(id, noteID, text string) error {
	return d.editNote(context.Background(), id, noteID, text)
}

func (d *Daemon) editNote(ctx context.Context, id, noteID, text string) error {
	release, admissionErr := d.ordinaryMutationPreflight(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	return d.mutateTicketContext(ctx, id, func(t *ticket.Ticket) error {
		_, err := t.EditNote(noteID, text)
		return err
	})
}

// DeleteNote removes one note and its replies.
func (d *Daemon) DeleteNote(id, noteID string) error {
	return d.deleteNote(context.Background(), id, noteID)
}

func (d *Daemon) deleteNote(ctx context.Context, id, noteID string) error {
	release, admissionErr := d.ordinaryMutationPreflight(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	return d.mutateTicketContext(ctx, id, func(t *ticket.Ticket) error {
		return t.DeleteNote(noteID)
	})
}

// SetReaction toggles one actor's reaction on a note. The chip lives in the
// ticket's sidecar rather than its body, but the write still broadcasts, so
// every open page sees it move. A note that has no id yet is minted one first,
// because the sidecar keys on that id.
func (d *Daemon) SetReaction(id, noteID, emoji, actor string, on bool) error {
	return d.setReaction(context.Background(), id, noteID, emoji, actor, on)
}

func (d *Daemon) setReaction(ctx context.Context, id, noteID, emoji, actor string, on bool) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	cfg := d.config()
	if actor == "" {
		actor = cfg.Author
	}
	dir := config.ExpandTilde(cfg.TicketsDir)

	resolved := noteID
	if err := d.mutateTicketContext(ctx, id, func(t *ticket.Ticket) error {
		minted, changed, err := t.EnsureNoteID(noteID)
		if err != nil {
			return err
		}
		resolved = minted
		if !changed {
			return errNoteUnchanged
		}
		return nil
	}); err != nil && !errors.Is(err, errNoteUnchanged) {
		return err
	}

	if err := ticket.SetNoteReaction(dir, id, resolved, emoji, actor, on); err != nil {
		return err
	}
	d.broadcastTicketUpdateLocking(id)
	return nil
}

// errNoteUnchanged tells the note mutation that there is nothing to write.
var errNoteUnchanged = errors.New("note unchanged")

// SetSummary sets a ticket's summary frontmatter field, mirroring the local
// cli.Summary path.
func (d *Daemon) SetSummary(id string, text string) error {
	return d.setSummary(context.Background(), id, text)
}

func (d *Daemon) setSummary(ctx context.Context, id, text string) error {
	release, admissionErr := d.ordinaryMutationPreflight(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	return d.mutateTicketContext(ctx, id, func(t *ticket.Ticket) error {
		return t.SetField("summary", text)
	})
}

// InitTicket initializes a non-kontora ticket: sets pipeline, path, kontora=true,
// status=todo, stage to the first pipeline stage, and enqueues it.
func (d *Daemon) InitTicket(id string, req web.InitTicketRequest) error {
	return d.initTicket(context.Background(), id, req)
}

func (d *Daemon) initTicket(ctx context.Context, id string, req web.InitTicketRequest) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	if err := validateNotifyFields(d.config(), req.Notify, req.NotifyChannels); err != nil {
		return err
	}
	if err := d.settleOpenWorkflowInvocation(ctx, id); err != nil {
		return mapAppError(err)
	}
	_, err := d.buildServiceContext(ctx).Init(id, app.InitRequest{
		Pipeline:       req.Pipeline,
		Path:           req.Path,
		Agent:          req.Agent,
		Branch:         req.Branch,
		BaseBranch:     req.BaseBranch,
		Status:         req.Status,
		Notify:         req.Notify,
		NotifyChannels: req.NotifyChannels,
	})
	if err == nil {
		d.signalSchedule()
	}
	return mapAppError(err)
}

// AddDependency records that a ticket waits on another one. Like every relation
// mutation it goes through the application service, so the daemon and the CLI
// reject the same calls and the queue is reconciled the same way.
func (d *Daemon) AddDependency(id string, dependencyID string) error {
	return d.changeDependency(context.Background(), id, dependencyID, true)
}

// RemoveDependency drops a dependency edge.
func (d *Daemon) RemoveDependency(id string, dependencyID string) error {
	return d.changeDependency(context.Background(), id, dependencyID, false)
}

func (d *Daemon) changeDependency(ctx context.Context, id, dependencyID string, add bool) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	if err := d.ordinaryMutationAllowedContext(ctx, dependencyID); err != nil {
		return err
	}
	svc := d.buildServiceContext(ctx)
	mutate := svc.RemoveDependency
	if add {
		mutate = svc.AddDependency
	}
	_, err := mutate(id, dependencyID)
	return mapAppError(err)
}

// LinkTickets relates a ticket to each of relatedIDs, on both sides.
func (d *Daemon) LinkTickets(id string, relatedIDs []string) error {
	return d.changeLinks(context.Background(), id, relatedIDs, true)
}

// UnlinkTickets removes the relation between a ticket and each of relatedIDs.
func (d *Daemon) UnlinkTickets(id string, relatedIDs []string) error {
	return d.changeLinks(context.Background(), id, relatedIDs, false)
}

func (d *Daemon) changeLinks(ctx context.Context, id string, relatedIDs []string, add bool) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	for _, related := range relatedIDs {
		if err := d.ordinaryMutationAllowedContext(ctx, related); err != nil {
			return err
		}
	}
	svc := d.buildServiceContext(ctx)
	mutate := svc.Unlink
	if add {
		mutate = svc.Link
	}
	_, err := mutate(id, relatedIDs...)
	return mapAppError(err)
}

// SetParent files a ticket under an epic.
func (d *Daemon) SetParent(id string, parentID string) error {
	return d.setParent(context.Background(), id, parentID)
}

func (d *Daemon) setParent(ctx context.Context, id, parentID string) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	if err := d.ordinaryMutationAllowedContext(ctx, parentID); err != nil {
		return err
	}
	_, err := d.buildServiceContext(ctx).SetParent(id, parentID)
	return mapAppError(err)
}

// ClearParent takes a ticket out of its epic.
func (d *Daemon) ClearParent(id string) error {
	return d.clearParent(context.Background(), id)
}

func (d *Daemon) clearParent(ctx context.Context, id string) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	_, err := d.buildServiceContext(ctx).ClearParent(id)
	return mapAppError(err)
}

// SetChildOrder writes an epic's manual child order.
func (d *Daemon) SetChildOrder(id string, children []string) error {
	return d.setChildOrder(context.Background(), id, children)
}

func (d *Daemon) setChildOrder(ctx context.Context, id string, children []string) error {
	release, admissionErr := d.ordinaryMutationAdmissionContext(ctx, id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	for _, child := range children {
		if err := d.ordinaryMutationAllowedContext(ctx, child); err != nil {
			return err
		}
	}
	_, err := d.buildServiceContext(ctx).SetChildOrder(id, children)
	return mapAppError(err)
}

// UpdateTicket updates body and frontmatter fields of a ticket.
func (d *Daemon) UpdateTicket(id string, req web.UpdateTicketRequest) error {
	return d.UpdateTicketContext(context.Background(), id, req)
}

func (d *Daemon) UpdateTicketContext(ctx context.Context, id string, req web.UpdateTicketRequest) error {
	return d.updateTicket(ctx, id, req)
}

func (d *Daemon) updateTicket(ctx context.Context, id string, req web.UpdateTicketRequest) error {
	_, err := d.updateTicketWithinMutation(ctx, id, req, updateGuard{})
	return err
}

type updateGuard struct {
	bodyHash     string
	editRevision string
}

func checkEditRevision(t *ticket.Ticket, expected string) error {
	if expected != "" && expected != t.EditRevision() {
		return fmt.Errorf("%w: ticket changed; reload before editing", web.ErrInvalidState)
	}
	return nil
}

func (d *Daemon) EditTicket(ctx context.Context, id string, edit web.EditTicketRequest) (web.TicketInfo, error) {
	req, err := edit.Update()
	if err != nil {
		return web.TicketInfo{}, fmt.Errorf("%w: %v", web.ErrInvalidConfig, err)
	}
	return d.updateTicketWithinMutation(ctx, id, req, updateGuard{editRevision: edit.ExpectedEditRevision})
}

func (d *Daemon) ReplaceTicketBody(ctx context.Context, id string, req web.TicketBodyReplacementRequest) (web.TicketBodyReplacement, error) {
	if err := req.Validate(); err != nil {
		return web.TicketBodyReplacement{}, fmt.Errorf("%w: %v", web.ErrInvalidConfig, err)
	}
	info, err := d.updateTicketWithinMutation(ctx, id, web.UpdateTicketRequest{Body: req.Body}, updateGuard{bodyHash: req.ExpectedBodyHash})
	if err != nil {
		return web.TicketBodyReplacement{}, err
	}
	return web.TicketBodyReplacement{ID: id, BodyHash: info.BodyHash}, nil
}

func checkEditableTicket(cfg *config.Config, t *ticket.Ticket, req web.UpdateTicketRequest) error {
	if !t.IsPassiveEpic() && (t.IsRunning() || !cfg.StatusAllowsEdit(string(t.Status))) {
		return fmt.Errorf("%w: cannot edit ticket %s in status %s", web.ErrInvalidState, t.ID, t.Status)
	}
	if req.Pipeline != nil || req.Path != nil || req.Agent != nil || req.Branch != nil || req.BaseBranch != nil || req.Inputs != nil {
		return refuseActionRun(t, "change the workflow, checkout or inputs of")
	}
	return nil
}

func (d *Daemon) updateTicketWithinMutation(ctx context.Context, id string, req web.UpdateTicketRequest, guard updateGuard) (web.TicketInfo, error) {
	if err := req.ValidateDescription(); err != nil {
		return web.TicketInfo{}, err
	}
	release, admissionErr := d.ordinaryMutationPreflight(ctx, id)
	if admissionErr != nil {
		return web.TicketInfo{}, admissionErr
	}
	defer release()
	cfg := d.config()
	prepared, inputUpdate, err := d.prepareTicketUpdate(ctx, cfg, id, req, guard.editRevision)
	if err != nil {
		return web.TicketInfo{}, err
	}
	var info web.TicketInfo
	var preview *ticket.Ticket
	var path string
	err = d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(id)
		if err != nil {
			return err
		}
		t := st.Ticket
		if guard.bodyHash != "" && ticket.BodyHash(t.Body) != guard.bodyHash {
			return ticket.ErrBodyChanged
		}
		if err := checkEditRevision(t, guard.editRevision); err != nil {
			return err
		}
		st.GuardFile = guard.editRevision != ""
		liveCfg := d.config() // Reload publishes under the same d.mu held by this mutation.
		if err := checkEditableTicket(liveCfg, t, req); err != nil {
			return err
		}
		if (inputUpdate != nil || req.Pipeline != nil) && liveCfg != cfg {
			return fmt.Errorf("%w: configuration changed during ticket edit; retry", web.ErrInvalidState)
		}
		if inputUpdate == nil && needsInputUpdate(liveCfg, t, req) {
			return fmt.Errorf("%w: ticket workflow or inputs changed during edit; retry", web.ErrInvalidState)
		}
		if inputUpdate != nil {
			if err := d.guardInputUpdateLocked(liveCfg, t, inputUpdate); err != nil {
				return err
			}
		}
		if err := inputUpdate.apply(liveCfg, t, req); err != nil {
			return err
		}
		if prepared != nil {
			if err := prepared.Validate(repo, t); err != nil {
				return err
			}
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		if guard.bodyHash != "" {
			info.BodyHash = ticket.BodyHash(t.Body)
		}
		if guard.editRevision != "" {
			saved := d.tickets[id]
			info = d.buildTicketDetailLocked(liveCfg, saved)
			info.EditRevision = saved.ticket.EditRevision()
			info.ReviewRevision = d.reviewRevisionLocked(expandTilde(liveCfg.TicketsDir), saved.ticket)
			d.setFollowUpLinkLocked(&info, saved.ticket)
			preview, path, cfg = runPreviewSnapshot(saved.ticket), saved.filePath, liveCfg
		}
		return nil
	})
	if err != nil {
		return web.TicketInfo{}, mapAppError(err)
	}
	d.broadcastTicketUpdateLocking(id)
	if preview != nil {
		info.RunPreview = d.buildRunPreview(cfg, preview, path)
	}
	if guard.editRevision != "" {
		info.BotActions = d.botTicketActions(id)
	}
	return info, nil
}

func (d *Daemon) prepareTicketUpdate(ctx context.Context, cfg *config.Config, id string, req web.UpdateTicketRequest, expectedEditRevision string) (*app.PreparedExecutionSettings, *preparedInputUpdate, error) {
	if req.Path == nil && req.Branch == nil && req.Inputs == nil && req.Pipeline == nil {
		return nil, nil, nil
	}
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return nil, nil, err
	}
	ts, ok := d.tickets[id]
	if !ok {
		d.mu.Unlock()
		return nil, nil, web.ErrTicketNotFound
	}
	path := ts.filePath
	d.mu.Unlock()
	st, err := store.NewDiskRepo(cfg.TicketsDir).GetRegular(id)
	if err != nil {
		return nil, nil, err
	}
	if filepath.Clean(path) != filepath.Clean(st.FilePath) {
		return nil, nil, fmt.Errorf("ticket path changed")
	}
	before := st.Ticket
	if err := ticket.RejectImportedOwnership(before); err != nil {
		return nil, nil, mapAppError(err)
	}
	if err := checkEditRevision(before, expectedEditRevision); err != nil {
		return nil, nil, err
	}
	// Check the board before remote input lookups or reads of related tickets.
	if needsInputUpdate(cfg, before, req) || before.IsAgentEpic() || before.Parent != "" {
		if err := ticket.CheckOrdinaryWrite(expandTilde(cfg.TicketsDir)); err != nil {
			return nil, nil, mapAppError(err)
		}
	}
	inputUpdate, err := prepareInputUpdate(ctx, cfg, before, req, d.findBranchHandover(cfg, before.ID))
	if err != nil {
		return nil, nil, err
	}
	if req.Path == nil && req.Branch == nil && (inputUpdate == nil || inputUpdate.binding == nil) {
		return nil, inputUpdate, nil
	}
	proposal := before.Clone()
	if err := inputUpdate.apply(cfg, proposal, req); err != nil {
		return nil, nil, mapAppError(err)
	}
	// A queued ticket keeps the queue's promise: its checkout is free.
	if before.Status == ticket.StatusTodo && proposal.HasCheckoutInput() {
		if blocker := d.checkoutPreflight(ctx, cfg, proposal.Inputs, proposal.Path, id); blocker != "" {
			return nil, nil, fmt.Errorf("%w: ticket %s is queued: %s Move it to open before you change its checkout", web.ErrInvalidState, id, blocker)
		}
	}
	prepared, err := d.buildServiceContext(ctx).PrepareExecutionSettings(proposal)
	return prepared, inputUpdate, mapAppError(err)
}

func applyTicketUpdate(cfg *config.Config, t2 *ticket.Ticket, req web.UpdateTicketRequest) error {
	if req.Inputs != nil {
		return invalidTicketInput("workflow inputs can only be edited on the primary board")
	}
	if err := validatePullRequestSettings(t2, req.Path, req.Branch, req.BaseBranch); err != nil {
		return err
	}
	if err := validateNotifyFields(cfg, req.Notify, req.NotifyChannels); err != nil {
		return err
	}
	if req.Pipeline != nil {
		pipeline := config.ClearNone(*req.Pipeline)
		if pipeline != t2.Pipeline {
			if err := app.ValidatePipelineEdit(cfg, t2, pipeline); err != nil {
				return err
			}
			if err := checkoutDeclarationConflict(cfg.Pipelines[pipeline].Inputs, t2.Inputs); err != nil {
				return err
			}
			if err := validateRequiredInputs(cfg.Pipelines[pipeline].Inputs, t2.Inputs); err != nil {
				return err
			}
			if err := t2.SetField("pipeline", pipeline); err != nil {
				return err
			}
		}
	}
	if req.Path != nil {
		if err := t2.SetField("path", *req.Path); err != nil {
			return err
		}
	}
	if req.Agent != nil {
		agent := config.ClearNone(*req.Agent)
		if agent != "" {
			if _, ok := cfg.Agents[agent]; !ok {
				return fmt.Errorf("%w %q", web.ErrUnknownAgent, agent)
			}
		}
		if err := t2.SetField("agent", agent); err != nil {
			return err
		}
	}
	if req.Branch != nil {
		if err := t2.SetField("branch", *req.Branch); err != nil {
			return err
		}
	}
	if req.BaseBranch != nil {
		if err := t2.SetField("base_branch", *req.BaseBranch); err != nil {
			return err
		}
	}
	if err := app.SetNotifyFields(t2, req.Notify, req.NotifyChannels); err != nil {
		return err
	}
	if req.Body != nil {
		t2.SetBody(*req.Body)
	}
	if req.Description != nil {
		return t2.SetDescription(*req.Description)
	}

	return nil
}

func validatePullRequestSettings(t *ticket.Ticket, path, branch, baseBranch *string) error {
	if app.ValidateCheckoutFields(t, path, branch, baseBranch) != nil {
		return fmt.Errorf("%w: path, branch and base branch follow the pull request or branch input; edit that input", web.ErrInvalidState)
	}
	return nil
}

// GetLogs returns an exact run or the named stage log. With neither selector,
// it keeps the CLI behavior, which can return another stage or ticket history.
func (d *Daemon) GetLogs(q web.LogQuery) (string, error) {
	cfg := d.config()
	logsDir := expandTilde(cfg.LogsDir)
	if (q.Run != nil || q.StageOnly) && (!session.ValidLogStage(q.Stage) || q.Run != nil && (*q.Run < 0 || q.StageOnly)) {
		return "", fmt.Errorf("%w: invalid raw log selection", web.ErrInvalidConfig)
	}
	if q.Run == nil {
		d.mu.Lock()
		ts := d.tickets[q.ID]
		var graph *config.WorkflowGraph
		if ts != nil {
			graph = cfg.Pipelines[ts.ticket.Pipeline].Graph
		}
		d.mu.Unlock()
		if ts == nil {
			return "", web.ErrTicketNotFound
		}
		if data, condition, err := cli.ReadConditionLog(session.TicketDir(logsDir, q.ID), graph, q.Stage); condition {
			return rawLogResult(string(data), err)
		}
		if !q.StageOnly {
			var buf bytes.Buffer
			err := cli.LogsExact(cfg.TicketsDir, logsDir, q.ID, q.Stage, &buf)
			return rawLogResult(buf.String(), err)
		}
	}

	if q.StageOnly {
		snapshot, err := d.snapshotStageRun(q.ID, q.Stage, -1)
		if err != nil {
			return "", err
		}
		path, _ := snapshot.fallbackLog(logsDir)
		return readRawLog(logsDir, q.ID, path)
	}

	snapshot, err := d.snapshotStageRun(q.ID, q.Stage, *q.Run)
	if err != nil {
		return "", err
	}
	return readRawLog(logsDir, q.ID, snapshot.exactLog(logsDir))
}

func readRawLog(logsDir, id, path string) (string, error) {
	if path == "" {
		return "", web.ErrLogNotFound
	}
	data, err := cli.ReadLogFile(session.TicketDir(logsDir, id), path)
	if err == nil && len(data) == 0 {
		return "", web.ErrLogNotFound
	}
	return rawLogResult(string(data), err)
}

func rawLogResult(content string, err error) (string, error) {
	if errors.Is(err, os.ErrNotExist) {
		return "", web.ErrLogNotFound
	}
	if err != nil {
		return "", err
	}
	return content, nil
}

type stageRunSnapshot struct {
	ticket       *ticket.Ticket
	stage        string
	run          int
	liveRun      liveRun
	registered   bool
	liveMatch    bool
	stageRunning bool
	nextRun      int
}

// The in-flight invocation's stage and occurrence need not match the ticket's
// metadata (for example, built-in rework). Capture both under the same lock.
func (d *Daemon) snapshotStageRun(id, stage string, run int) (stageRunSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ts, ok := d.tickets[id]
	if !ok {
		return stageRunSnapshot{}, web.ErrTicketNotFound
	}
	if run >= 0 && ts.ticket.IsImportedRun(stage, run) {
		return stageRunSnapshot{}, web.ErrLogNotFound
	}
	lr, registered := d.liveRuns[id]
	return stageRunSnapshot{
		ticket:       ts.ticket.Clone(),
		stage:        stage,
		run:          run,
		liveRun:      lr,
		registered:   registered,
		liveMatch:    registered && stage == lr.stage && run == lr.run,
		stageRunning: ts.ticket.IsRunning() && ts.ticket.Stage == stage,
		nextRun:      stageRunIndex(ts.ticket, stage),
	}, nil
}

func (s stageRunSnapshot) fallbackLog(logsDir string) (path string, stale bool) {
	if path, stale, graph := cli.GraphRunLog(s.ticket, logsDir, s.stage, s.run); graph {
		return path, stale
	}
	return session.LogPath(logsDir, s.ticket.ID, s.stage), s.run < s.nextRun-1 || s.stageRunning
}

// Neither a stage log nor a visit log identifies the run that wrote its bytes.
func (s stageRunSnapshot) exactLog(logsDir string) string {
	if s.liveMatch {
		return s.liveRun.rawPath
	}
	occurrence := 0
	for _, h := range s.ticket.History {
		if h.Stage != s.stage {
			continue
		}
		if occurrence != s.run {
			occurrence++
			continue
		}
		if ticket.IsSafeID(h.RawLogID) {
			return session.RawLogPath(logsDir, s.ticket.ID, h.RawLogID, s.stage)
		}
		if ticket.IsSafeID(s.stage) && ticket.IsSafeID(h.NodeVisitID) && ticket.IsSafeID(h.InvocationID) {
			return session.GraphLogPath(logsDir, s.ticket.ID, s.stage, h.NodeVisitID, h.InvocationID)
		}
		break
	}
	return ""
}

// GetActivity returns the transcript of one run of a stage. A run still in
// flight is read from the session JSONL the agent is appending to; a finished
// run is read from its structured sidecar, and from the plaintext log
// when it has none.
//
// Activity marks a shared stage log stale when history records a newer run or
// when the stage is running. Run indexes count stage occurrences because legacy
// history rows can all store run 0.
// Historical graph attempts use visit-specific logs. A fallback is stale if a
// later attempt reused the same visit log or that visit is currently running.
func (d *Daemon) GetActivity(q web.ActivityQuery) (web.ActivityInfo, error) {
	if q.LogTailBytes < 0 || q.LogTailBytes > web.MaxLogTailBytes {
		return web.ActivityInfo{}, fmt.Errorf("%w: log_tail_bytes must be between 0 and %d", web.ErrInvalidConfig, web.MaxLogTailBytes)
	}
	snapshot, err := d.snapshotStageRun(q.ID, q.Stage, q.Run)
	if err != nil {
		return web.ActivityInfo{}, err
	}

	// Polling also treats the next occurrence as live while it waits for
	// registration. Exact exports cannot use this provisional selection.
	live := q.Stage != "" && (snapshot.liveMatch || (!snapshot.registered && snapshot.stageRunning && q.Run == snapshot.nextRun))
	if snapshot.liveMatch {
		if info, ok := d.liveActivity(q, snapshot.liveRun); ok {
			info.TrimEvents(q)
			return info, nil
		}
	}
	logPath, fallbackStale := snapshot.fallbackLog(expandTilde(d.config().LogsDir))
	return d.recordedActivity(q, live, fallbackStale, logPath)
}

func (d *Daemon) recordedActivity(q web.ActivityQuery, live, fallbackStale bool, logPath string) (web.ActivityInfo, error) {
	cfg := d.config()
	var a *session.Artifact
	var err error
	if q.Stage == "" {
		a, err = session.OpenNewestLog(expandTilde(cfg.LogsDir), q.ID)
	}
	if q.Stage == "" && a == nil {
		var buf bytes.Buffer
		if err := cli.LogsExact(cfg.TicketsDir, cfg.LogsDir, q.ID, "", &buf); err != nil {
			return web.ActivityInfo{}, err
		}
		content := buf.String()
		size := len(content)
		start := 0
		if q.LogTailBytes > 0 && size > q.LogTailBytes {
			start = size - q.LogTailBytes
			for start < size && !utf8.RuneStart(content[start]) {
				start++
			}
		}
		info := web.ActivityInfo{Source: "log", Run: q.Run, Content: content[start:], ContentStart: int64(start), ContentSize: int64(size), ContentTruncated: start > 0}
		info.ETag = activityETag(web.ContentETag(buf.Bytes(), ""), q, info, "")
		if info.ETag == q.IfNoneMatch {
			return web.ActivityInfo{NotModified: true, ETag: info.ETag}, nil
		}
		return info, nil
	}
	if a == nil {
		a, err = session.OpenActivityLog(expandTilde(cfg.LogsDir), q.ID, q.Stage, q.Run, logPath)
	}
	if err != nil {
		// A live run whose first bytes are still being written has nothing to
		// read yet. Answering with an error would flash one on every poll.
		if errors.Is(err, os.ErrNotExist) && live {
			return web.ActivityInfo{Source: "log", Stage: q.Stage, Run: q.Run, Live: true}, nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return web.ActivityInfo{}, web.ErrLogNotFound
		}
		return web.ActivityInfo{}, err
	}

	defer a.Close()
	info := web.ActivityInfo{Source: a.Source, Stage: q.Stage, Run: q.Run, Live: live}
	if a.Source == "log" && q.Stage != "" {
		info.Stale = fallbackStale
	}
	info.ETag = activityETag(session.FileVersion(a.Path, a.Info), q, info, "")
	if (a.Source != "log" || q.LogTailBytes > 0) && info.ETag == q.IfNoneMatch && a.Stable() {
		return web.ActivityInfo{NotModified: true, ETag: info.ETag}, nil
	}
	if a.Source == "events" {
		err = d.activityIndexes.read(a, q, &info)
	} else {
		info.Content, info.ContentStart, info.ContentSize, err = a.Content(q.LogTailBytes)
		info.ContentTruncated = info.ContentStart > 0
	}
	if err != nil {
		return web.ActivityInfo{}, err
	}
	// Full reads also serve evidence capture, which must detect equal-size
	// rewrites even when a writer preserves the modification time.
	if a.Source == "log" && q.LogTailBytes == 0 {
		info.ETag = activityETag(session.FileVersion(a.Path, a.Info)+web.ContentETag([]byte(info.Content), ""), q, info, "")
	}
	if !a.Stable() {
		info.ETag = ""
	}
	if info.ETag != "" && info.ETag == q.IfNoneMatch {
		return web.ActivityInfo{NotModified: true, ETag: info.ETag}, nil
	}
	return info, nil
}

// liveActivity reads the tape of a registered in-flight run from the session
// JSONL the agent is appending to. It reports false when this run has no
// session file to read, so the caller can fall back to the plaintext log.
func (d *Daemon) liveActivity(q web.ActivityQuery, lr liveRun) (web.ActivityInfo, bool) {
	if lr.params.SessionID == "" && lr.params.SessionDir == "" {
		return web.ActivityInfo{}, false
	}
	path, isPi := liveSessionFile(lr)

	info := web.ActivityInfo{Source: "events", Stage: q.Stage, Run: q.Run, Live: true}
	if path == "" {
		// The agent has started but written nothing yet. The tape comes from the
		// parser rather than a bare literal, so it carries the version and agent
		// fields the client reads from the first poll on.
		tape := emptyTape(isPi)
		info.Tape = &tape
		return info, true
	}

	tape, version, err := d.transcripts.readConditional(path, isPi, func(version string) bool {
		return q.IfNoneMatch != "" && activityETag(version, q, info, transcriptSuffix(version)) == q.IfNoneMatch
	})
	if err != nil {
		return web.ActivityInfo{}, false
	}
	info.ETag = activityETag(version, q, info, transcriptSuffix(version))
	if info.ETag != "" && info.ETag == q.IfNoneMatch {
		return web.ActivityInfo{NotModified: true, ETag: info.ETag}, true
	}
	info.Tape = &tape
	info.Offset = tape.SliceAt(transcriptAfter(q.After, q.IfNoneMatch, version))
	return info, true
}

// emptyTape is the tape of a run that has produced no session file yet. Parsing
// nothing fills the fields a Tape literal would leave zero.
func emptyTape(isPi bool) logfmt.Tape {
	var tape logfmt.Tape
	if isPi {
		tape, _ = logfmt.EventsPi(bytes.NewReader(nil))
	} else {
		tape, _ = logfmt.Events(bytes.NewReader(nil))
	}
	return tape
}

func activityETag(version string, q web.ActivityQuery, info web.ActivityInfo, suffix string) string {
	if version == "" {
		return ""
	}
	return web.ContentETag(fmt.Appendf(nil, "%s|id=%s|stage=%s|run=%d|source=%s|live=%t|stale=%t|tail=%d|schema=%d", version, q.ID, q.Stage, q.Run, info.Source, info.Live, info.Stale, q.LogTailBytes, logfmt.TapeVersion), suffix)
}

// chainNodeCap bounds the ladder the ticket page draws. The critical path is
// kept whatever the cap, so a chain too wide to render still names what is
// holding it up.
const chainNodeCap = 200

// GetChain walks the dependency closure around a ticket. The index is built
// from the whole store, not from the board list, so archived tickets and
// statuses with no column stay in the graph.
func (d *Daemon) GetChain(id string) (web.ChainInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if _, ok := d.tickets[id]; !ok {
		return web.ChainInfo{}, web.ErrTicketNotFound
	}
	index := make(map[string]*ticket.Ticket, len(d.tickets))
	for tid, ts := range d.tickets {
		index[tid] = ts.ticket
		for _, dep := range ts.ticket.Deps {
			if prerequisite, source := d.dependencyLocked(dep); source != "" {
				index[dep] = prerequisite
			}
		}
	}

	res := ticket.Chain(index, id, chainNodeCap)
	info := web.ChainInfo{
		ID:         res.ID,
		Verdict:    res.Verdict,
		Position:   res.Position,
		PathLength: res.PathLength,
		Goal:       res.Goal,
		Total:      res.Total,
		Done:       res.Done,
		Cycle:      res.Cycle,
		Nodes:      make([]web.ChainNode, 0, len(res.Nodes)),
	}
	for _, n := range res.Nodes {
		node := web.ChainNode{
			ID:             n.ID,
			Depth:          n.Depth,
			Direction:      n.Direction,
			OnCriticalPath: n.OnCriticalPath,
			Resolved:       n.Resolved,
			HoldsChain:     n.HoldsChain,
			WaitsOn:        web.ChainWaits{Open: n.WaitsOpen, Total: n.WaitsTotal},
			Missing:        n.Missing,
		}
		if prerequisite, source := d.dependencyLocked(n.ID); prerequisite != nil {
			node.Title = prerequisite.Title()
			node.Status = string(prerequisite.Status)
			node.Source = source
		}
		info.Nodes = append(info.Nodes, node)
	}
	return info, nil
}

// GetChanges compares a ticket's branch with its base or the repository's
// default branch. A missing branch returns no changes because the user may
// have deleted the branch after merging it.
func (d *Daemon) GetChanges(id string) (web.ChangesInfo, error) {
	result, err := d.ticketChanges(id, false)
	return result.ChangesInfo, err
}

func (d *Daemon) GetOpeningChanges(id string) (web.OpeningChanges, error) {
	return d.ticketChanges(id, true)
}

func (d *Daemon) ticketChanges(id string, opening bool) (web.OpeningChanges, error) {
	d.mu.Lock()
	ts, ok := d.tickets[id]
	if !ok {
		d.mu.Unlock()
		return web.OpeningChanges{}, web.ErrTicketNotFound
	}
	t := ts.ticket
	// The browser has not yet learned whether this link redirects to Archive.
	if opening && t.Status == ticket.StatusArchived {
		d.mu.Unlock()
		return web.OpeningChanges{}, nil
	}
	result := web.OpeningChanges{ID: id, Path: t.Path, BaseBranch: t.BaseBranch}
	branch, base := t.Branch, ticketBase(t)
	d.mu.Unlock()

	var err error
	result.ChangesInfo, err = d.compareBranches(result.Path, branch, base)
	return result, err
}

func (d *Daemon) compareBranches(ticketPath, branch, base string) (web.ChangesInfo, error) {
	info := web.ChangesInfo{
		Branch:  branch,
		Commits: []web.CommitInfo{},
		Files:   []web.FileChangeInfo{},
	}
	if branch == "" || ticketPath == "" {
		return info, nil
	}
	repoPath := expandTilde(ticketPath)

	baseRef, err := worktree.ResolveBase(repoPath, base)
	if err != nil {
		return web.ChangesInfo{}, err
	}
	if base == "" {
		base = baseRef
	}
	info.Base = base
	remote := make(chan string, 1)
	go func() { remote <- gitRemoteURL(repoPath) }()

	// A replacement or a shallow boundary can change the comparison without
	// moving either branch. Ask Git about both while resolving the tips.
	out, err := runGit(repoPath, "rev-parse", "--path-format=absolute", "--git-common-dir",
		"--glob=refs/replace/*", "--is-shallow-repository", "--revs-only", "--end-of-options",
		baseRef+"^{commit}", "refs/heads/"+branch+"^{commit}", "--")
	info.Remote = <-remote
	if err != nil {
		if !gitBranchExists(repoPath, branch) {
			return info, nil
		}
		return web.ChangesInfo{}, err
	}
	commonDir, revisions, _ := strings.Cut(out, "\n")
	fields := strings.Fields(revisions)
	// The shallow flag separates any replacement refs from the two tips.
	n := len(fields)
	if n < 3 || (fields[n-3] != "false" && fields[n-3] != "true") {
		return web.ChangesInfo{}, errors.New("git rev-parse: expected a shallow flag and two commits")
	}
	key := changesKey{repoPath: repoPath, commonDir: commonDir, baseCommit: fields[n-2], branchCommit: fields[n-1]}
	var comparison *cachedChanges
	if n == 3 && fields[0] == "false" && key.canShare() {
		comparison, err = d.changes.get(key, func() (*cachedChanges, error) {
			return key.compare(runPlainChangesGit)
		})
	} else {
		comparison, err = key.compare(runGit)
	}
	if err != nil {
		return web.ChangesInfo{}, err
	}
	info.Commits = slices.Clone(comparison.commits)
	info.Files = slices.Clone(comparison.files)
	return info, nil
}

func gitBranchExists(repoPath, branch string) bool {
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = repoPath
	return cmd.Run() == nil
}

// gitRemoteURL reads the repository's origin. A repository without one, or one
// this cannot render as an address, reports no remote rather than an error: the
// changes payload is still correct without it.
func gitRemoteURL(repoPath string) string {
	cmd := exec.Command("git", "config", "--get", "remote.origin.url")
	cmd.Dir = repoPath
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return normalizeRemoteURL(string(out))
}

// normalizeRemoteURL rewrites a git remote as the https address of the same
// repository, without the .git suffix.
//
// Two forms need care. git@host:owner/repo.git is scp syntax rather than a URL,
// so it is given a scheme before parsing. And a remote may carry credentials
// (https://user:token@host/...), which url.Parse keeps apart from the host, so
// rebuilding the address from the host drops them instead of publishing a token
// to every reader of the page.
//
// A remote that does not end up as http or https yields "": the result is a
// link target in the browser, where a javascript: URL is not a broken link.
func normalizeRemoteURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		host, path, ok := strings.Cut(raw, ":")
		// A local path has no colon, and a Windows drive letter puts the colon
		// in front of a rooted path.
		if !ok || path == "" || strings.HasPrefix(path, "/") || !looksLikeHost(host) {
			return ""
		}
		raw = "ssh://" + host + "/" + path
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	host := u.Host
	switch u.Scheme {
	case "http", "https":
	case "ssh", "git":
		// An ssh port says nothing about where the web UI listens.
		host = u.Hostname()
	default:
		return ""
	}
	path := strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), ".git")
	if path == "" || path == "/" {
		return ""
	}
	return "https://" + host + path
}

// looksLikeHost accepts the left half of scp syntax: an optional user, then a
// dotted name. Cutting on the colon alone would read "javascript:alert(1)" as a
// host and a path, and hand back an https URL built out of it.
func looksLikeHost(s string) bool {
	if _, after, ok := strings.Cut(s, "@"); ok {
		s = after
	}
	if !strings.Contains(s, ".") {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
		default:
			return false
		}
	}
	return true
}

func parseGitCommits(out string) []web.CommitInfo {
	commits := []web.CommitInfo{}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		sha, subject, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		commits = append(commits, web.CommitInfo{SHA: sha, Subject: subject})
	}
	return commits
}

// Binary files report zero counts.
func parseGitNumstat(out string) []web.FileChangeInfo {
	files := []web.FileChangeInfo{}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		added, _ := strconv.Atoi(parts[0])
		deleted, _ := strconv.Atoi(parts[1])
		files = append(files, web.FileChangeInfo{Path: parts[2], Added: added, Deleted: deleted})
	}
	return files
}

// GetRawConfig returns the daemon's on-disk config file contents.
func (d *Daemon) GetRawConfig() (string, error) {
	if d.configPath == "" {
		return "", web.ErrConfigPathNotSet
	}
	data, err := os.ReadFile(d.configPath)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// PutRawConfig validates content, writes it to the daemon's config file
// atomically, and reloads the running config before returning. Settings outside
// the live-reload set keep their startup values until the daemon restarts; see
// pinRestartOnly. If the write succeeds but the reload fails, the file stays on
// disk and the running config is unchanged.
func (d *Daemon) PutRawConfig(content string) error {
	d.configMutationMu.Lock()
	defer d.configMutationMu.Unlock()
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()
	if d.configPath == "" {
		return web.ErrConfigPathNotSet
	}
	if _, err := os.Lstat(d.configPath); os.IsNotExist(err) {
		if err := d.validateConfigDraft(content); err != nil {
			return fmt.Errorf("%w: %w", web.ErrInvalidConfig, err)
		}
		if err := durableConfigWrite(d.configPath, []byte(content), 0o644); err != nil {
			return err
		}
		if _, err := d.reloadConfigLocked(); err != nil {
			return &web.ConfigSavedReloadError{Err: err}
		}
		return nil
	} else if err != nil {
		return err
	}
	_, err := d.replaceConfigAndReload(content, nil, d.reloadConfigLocked)
	return err
}

// atomicWriteFile writes data to a temp file in the same directory and renames
// it over path, so a crash or concurrent reader never sees a half-written file.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".kontora-config-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Subscribe returns a channel that receives ticket events and an unsubscribe function.
func (d *Daemon) Subscribe() (<-chan web.TicketEvent, func()) {
	return d.broker.Subscribe()
}

// broadcastTicketUpdate sends a ticket_updated event for the given ticket ID.
// Must be called with d.mu held.
func (d *Daemon) broadcastTicketUpdate(id string) {
	d.signalAutomations()
	d.wakeCompanion()
	d.wakeTicketMergeStateLocked(id)
	d.publishTicketSnapshotLocked(id)
}

func (d *Daemon) publishTicketSnapshotLocked(id string) {
	d.pluginViews.invalidateTicket(id)
	if d.broker == nil {
		return
	}
	ts, ok := d.tickets[id]
	if !ok {
		return
	}
	info := d.buildTicketInfo(d.config(), ts, true)
	// No subscriber renders the body off this event: the board never shows it
	// and both detail views fetch their own copy. The event stream is excluded from gzip.
	info.Body = ""
	info.Description = nil
	info.DescriptionTail = nil
	d.broker.Broadcast(web.TicketEvent{Type: "ticket_updated", Ticket: info})
}

// broadcastTicketUpdateLocking is like broadcastTicketUpdate but acquires d.mu.
func (d *Daemon) broadcastTicketUpdateLocking(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.broadcastTicketUpdate(id)
}

func (d *Daemon) broadcastBotTicketActions(id string) {
	if d.broker != nil {
		d.broker.Broadcast(web.TicketEvent{Type: "ticket_bot_actions_updated", Ticket: web.TicketInfo{ID: id}})
	}
}

// broadcastTicketRestored tells Archive that an existing row left the archive.
// The ordinary ticket_updated event still carries the ticket's new state.
// Must be called with d.mu held.
func (d *Daemon) broadcastTicketRestored(id string) {
	if d.broker != nil {
		d.broker.Broadcast(web.TicketEvent{Type: "ticket_restored", Ticket: web.TicketInfo{ID: id}})
	}
}

// broadcastTicketDeleted sends a ticket_deleted event for the given ticket.
// Must be called with d.mu held.
func (d *Daemon) broadcastTicketDeleted(ts *ticketState) {
	if ts != nil {
		d.pluginViews.invalidateTicket(ts.ticket.ID)
	}
	d.signalAutomations()
	d.wakeCompanion()
	if d.broker == nil || ts == nil {
		return
	}
	d.broker.Broadcast(web.TicketEvent{
		Type:   "ticket_deleted",
		Ticket: d.buildTicketInfo(d.config(), ts, false),
	})
}

// broadcastTerminalReady sends a terminal_ready event for the given ticket ID.
// Called from the runner callback after the tmux window is created.
func (d *Daemon) broadcastTerminalReady(id string) {
	if d.broker == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ts, ok := d.tickets[id]
	if !ok {
		return
	}
	d.broker.Broadcast(web.TicketEvent{
		Type:   "terminal_ready",
		Ticket: d.buildTicketInfo(d.config(), ts, false),
	})
}

// buildTicketInfo passes the caller's config snapshot to app.BuildView.
// Workflow card progress comes from the claim's pickup config instead.
// Must be called with d.mu held.
func (d *Daemon) buildTicketInfo(cfg *config.Config, ts *ticketState, includeBody bool) web.TicketInfo {
	return d.projectTicketInfo(cfg, ts, app.BuildView(cfg, ts.ticket, includeBody), includeBody)
}

func (d *Daemon) projectTicketInfo(cfg *config.Config, ts *ticketState, v app.View, detail bool) web.TicketInfo {
	info := web.TicketInfoFromView(v)
	info.PauseHint = pauseHint(ts.ticket)
	info.WorkflowCardProgress = d.workflowCardProgressLocked(ts)
	if info.Supervisor = supervisorInfo(ts.ticket); info.Supervisor != nil {
		info.Supervisor.Branch = epicBranch(cfg, ts.ticket)
	}
	info.CanEdit, info.CanControl = v.OwnershipAllowsMutation, v.OwnershipAllowsMutation
	if info.CanControl {
		info.PluginRelease = d.pluginReleaseInfo(cfg, ts.ticket)
	}
	if strings.TrimSpace(info.Branch) == "" {
		info.AutoBranch = autoTicketBranch(cfg, ts.ticket)
	}
	merge := d.ticketMergeState(ts.ticket)
	info.MergeState, info.MergeTarget, info.MergeViaEpic = merge.state, merge.target, merge.viaEpic
	info.CanAnnotate = d.annotateRefusal(ts.ticket) == nil
	info.Project, _, _ = cfg.ProjectFor(ts.ticket.Path)
	if parent := d.tickets[ts.ticket.Parent]; parent != nil && ts.ticket.Kind != ticket.KindEpic {
		info.EpicChild = parent.ticket.Kind == ticket.KindEpic
	}
	d.decorateNotes(cfg, ts.ticket.ID, info.Notes)
	info.Blockers = d.blockersLocked(ts.ticket)
	info.Ready = len(info.Blockers) == 0
	info.UpdatedAt = ticketModTime(ts)
	if w, ok := d.waiting[ts.ticket.ID]; ok {
		since := w.Since
		info.WaitingForInput = true
		info.WaitingSince = &since
		info.WaitingTool = w.Tool
		info.WaitingQuestion = w.Question
	}
	// Relations are resolved for the detail projection only. A board card shows
	// the ids it already has; the rail is what names the other ticket.
	if detail {
		for i := range info.Deps {
			ref := &info.Deps[i]
			if prerequisite, source := d.dependencyLocked(ref.ID); prerequisite != nil {
				ref.Title = prerequisite.Title()
				ref.Status = string(prerequisite.Status)
				ref.Source = source
			}
		}
		for i := range info.Links {
			d.resolveRefLocked(&info.Links[i])
		}
		d.resolveRefLocked(info.Parent)
		info.Blocks, info.Children = d.relatedLocked(cfg, ts.ticket.ID)
	}
	return info
}

func (d *Daemon) workflowCardProgressLocked(ts *ticketState) *web.WorkflowCardProgress {
	if ts == nil {
		return nil
	}
	t := ts.ticket
	claim := d.executions[t.ID]
	cached := d.tickets[t.ID]
	if claim == nil || claim.cardProgress.Total == 0 || !t.IsRunning() || t.HasOwnershipMetadata() || cached == nil || cached.filePath != ts.filePath {
		return nil
	}
	if _, recovering := d.recoveredReservations[t.ID]; recovering || claim.expected != executionOf(t) {
		return nil
	}
	progress := claim.cardProgress
	progress.Done = slices.Clone(progress.Done)
	return &progress
}

func ticketModTime(ts *ticketState) *time.Time {
	return resolveTicketModTime(ts.modTime, ts.filePath)
}

func resolveTicketModTime(mt time.Time, path string) *time.Time {
	if mt.IsZero() && path != "" {
		if st, err := os.Stat(path); err == nil {
			mt = st.ModTime()
		}
	}
	if mt.IsZero() {
		return nil
	}
	return &mt
}

type pluginReleaseFacts struct {
	pipeline, path, agent, claimant, fingerprint string
	deadline                                     time.Time
	ticketFields                                 map[string]ticket.WorkflowField
}

func newPluginReleaseFacts(t *ticket.Ticket) *pluginReleaseFacts {
	if t.Status != ticket.StatusPaused || t.HasOwnershipMetadata() {
		return nil
	}
	w := workflowWait(t)
	if w == nil || !ticket.IsPluginWaitKind(w.Kind) || w.Disarmed || w.Phase != "pending" || w.Deadline.IsZero() {
		return nil
	}
	return &pluginReleaseFacts{pipeline: t.Pipeline, path: t.Path, agent: t.Agent, claimant: t.ClaimedBy,
		fingerprint: t.GraphState.DefinitionFingerprint, deadline: w.Deadline, ticketFields: maps.Clone(t.GraphState.TicketFields)}
}

func (f *pluginReleaseFacts) info(cfg *config.Config, owner string, revision int64, now time.Time) *web.PluginReleaseInfo {
	if f == nil || f.claimant != owner {
		return nil
	}
	ms := f.deadline.Sub(now).Milliseconds()
	if ms <= 0 {
		return nil
	}
	// Reload publishes the new graph before wait reconciliation can disarm the old wait.
	t := ticket.Ticket{Pipeline: f.pipeline, Path: f.path, Agent: f.agent,
		GraphState: &ticket.GraphState{DefinitionFingerprint: f.fingerprint, TicketFields: f.ticketFields}}
	if _, err := validatedWaitGraph(cfg, &t); err != nil {
		return nil
	}
	return &web.PluginReleaseInfo{ConfigRevision: revision, RemainingMS: ms}
}

func (d *Daemon) pluginReleaseInfo(cfg *config.Config, t *ticket.Ticket) *web.PluginReleaseInfo {
	f := newPluginReleaseFacts(t)
	if f == nil || f.claimant != d.instanceName {
		return nil
	}
	return f.info(cfg, d.instanceName, d.configRevision(cfg), d.waitNow())
}

// decorateNotes fills in what the body alone cannot say: the author's kind,
// which only the config knows, and the reactions, which live in the sidecar.
// Both are added here rather than in web.ParseNotes so the SSE event carries
// them too — it builds its payload through this same function.
func (d *Daemon) decorateNotes(cfg *config.Config, ticketID string, notes []web.NoteInfo) {
	if len(notes) == 0 {
		return
	}
	reactions, err := ticket.LoadNoteReactions(config.ExpandTilde(cfg.TicketsDir), ticketID)
	if err != nil {
		d.log.Warn("reading note reactions", "ticket", ticketID, "err", err)
	}
	for i := range notes {
		notes[i].AuthorKind = authorKind(cfg, notes[i].Author)
		for _, chip := range reactions.For(notes[i].ID) {
			notes[i].Reactions = append(notes[i].Reactions, web.ReactionInfo{Emoji: chip.Emoji, Actors: chip.Actors})
		}
	}
}

// authorKind sorts a note's author into the three the UI draws differently. An
// author no agent is named after is a person; an empty one is a note written
// before notes carried an author at all, and stays unclassified.
func authorKind(cfg *config.Config, author string) string {
	switch author {
	case "":
		return ""
	case ticket.SystemAuthor:
		return web.AuthorKindSystem
	default:
		if _, ok := cfg.Agents[author]; ok {
			return web.AuthorKindAgent
		}
		return web.AuthorKindHuman
	}
}

// resolveRefLocked fills a relation ref's title and status from the store,
// which holds every ticket file on disk and not only the ones the board shows.
// An id with no ticket left keeps its bare form, and the UI renders that as
// text rather than a link.
// Must be called with d.mu held.
func (d *Daemon) resolveRefLocked(ref *web.TicketRef) {
	if ref == nil {
		return
	}
	ts, ok := d.tickets[ref.ID]
	if !ok {
		return
	}
	ref.Title = ts.ticket.Title()
	ref.Status = string(ts.ticket.Status)
}

// relatedLocked projects reverse dependencies and children from all primary
// tickets, including archived ones. Detail omits self-edges and sorts by ID.
// Must be called with d.mu held.
func (d *Daemon) relatedLocked(cfg *config.Config, id string) (blocks []web.TicketRef, children []web.TicketChild) {
	dependents := d.ticketIndexes.dependents[id]
	for otherID := range dependents {
		if otherID == id {
			continue
		}
		if blocks == nil {
			blocks = make([]web.TicketRef, 0, len(dependents))
		}
		t := d.tickets[otherID].ticket
		blocks = append(blocks, web.TicketRef{ID: otherID, Title: t.Title(), Status: string(t.Status)})
	}
	parented := d.ticketIndexes.children[id]
	for childID := range parented {
		if childID == id {
			continue
		}
		if children == nil {
			children = make([]web.TicketChild, 0, len(parented))
		}
		children = append(children, childInfo(cfg, d.tickets[childID].ticket))
	}
	slices.SortFunc(blocks, func(a, b web.TicketRef) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(children, func(a, b web.TicketChild) int { return strings.Compare(a.ID, b.ID) })
	return blocks, children
}

// childInfo projects one sub-ticket for the tree. The wall bounds come from the
// history when there is one: the frontmatter's started_at holds the current
// stage's pickup, so a child that ran four stages would otherwise report only
// the fourth. A running child gets no CompletedAt, and the page clocks it live.
func childInfo(cfg *config.Config, t *ticket.Ticket) web.TicketChild {
	c := web.TicketChild{
		ID:              t.ID,
		Title:           t.Title(),
		Status:          string(t.Status),
		Stage:           t.Stage,
		ExecutionActive: t.IsRunning() && !t.IsPassiveEpic(),
	}
	if steps, ok := cfg.Pipelines[t.Pipeline]; ok {
		c.StageCount = len(steps.Legacy)
		for i, step := range steps.Legacy {
			if step.Stage == t.Stage {
				c.StageIndex = i + 1
				break
			}
		}
	}
	c.StartedAt = t.StartedAt
	if len(t.History) > 0 {
		if h := t.History[0]; h.StartedAt != nil {
			c.StartedAt = h.StartedAt
		}
	}
	if !t.IsRunning() {
		c.CompletedAt = app.FinishedAt(t)
	}
	return c
}

// mappedError reports a web sentinel to errors.Is while printing the app
// layer's message. Replacing the error outright would drop the only part a user
// can act on: "invalid state transition" alone does not say which ticket, or
// which status it is already in.
type mappedError struct {
	sentinel error
	cause    error
}

func (e *mappedError) Error() string { return e.cause.Error() }
func (e *mappedError) Unwrap() error { return e.cause }
func (e *mappedError) Is(target error) bool {
	return target == e.sentinel
}

// mapAppError translates app-level sentinel errors to web-level sentinel errors
// so that HTTP handlers and tests that check for web.ErrInvalidState etc.
// continue to work, while the message the app layer wrote reaches the client.
func mapAppError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ticket.ErrManaged) && !errors.Is(err, web.ErrInvalidState) {
		return fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	}
	for _, m := range []struct{ from, to error }{
		{app.ErrNotFound, web.ErrTicketNotFound},
		{app.ErrInvalidState, web.ErrInvalidState},
		{app.ErrUnknownAgent, web.ErrUnknownAgent},
		{app.ErrUnknownPipeline, web.ErrUnknownPipeline},
		// A refused relation is a conflict with the graph the store already
		// holds, not a malformed request, so it maps to the same 409 as every
		// other "the store will not allow this" rejection.
		{app.ErrRelationCycle, web.ErrInvalidState},
		{app.ErrSelfRelation, web.ErrInvalidState},
		{app.ErrNotAnEpic, web.ErrInvalidState},
	} {
		if errors.Is(err, m.from) {
			return &mappedError{sentinel: m.to, cause: err}
		}
	}
	return err
}

// removeQueuedLocked drops a ticket from the dedupe map and scheduler heap.
// Must be called with d.mu held.
func (d *Daemon) removeQueuedLocked(id string) {
	delete(d.queued, id)
	if d.queue.Len() == 0 {
		return
	}
	filtered := make(priorityQueue, 0, len(d.queue))
	for _, item := range d.queue {
		if item.ticketID != id {
			filtered = append(filtered, item)
		}
	}
	if len(filtered) == len(d.queue) {
		return
	}
	d.queue = filtered
	heap.Init(&d.queue)
	d.syncQueueDepthLocked()
}
