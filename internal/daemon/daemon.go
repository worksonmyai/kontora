package daemon

import (
	"container/heap"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/template"
	"time"
	"unicode/utf8"

	charmlog "github.com/charmbracelet/log"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/hook"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/metrics"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/prompt"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/tmux"
	"github.com/worksonmyai/kontora/internal/watcher"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

const defaultPromptTemplate = "Work on this ticket: {{ .Ticket.ID }} — {{ .Ticket.Title }}\n\n{{ .Ticket.Description }}"

// defaultAnnotationPrompt is sent to the run a submitted set of Plannotator
// annotations schedules. A stage carries no tool policy, so the restriction to
// the ticket file can only be stated here.
const defaultAnnotationPrompt = `A reviewer annotated ticket {{ .Ticket.ID }} — {{ .Ticket.Title }} and submitted these notes:

{{ plannotatorAnnotations }}

Change the ticket at {{ .Ticket.FilePath }} so that it satisfies every note. Do not add replies to reviewer annotations in the ticket text. Record new user clarifications as ticket notes using the shared handoff instructions below. Preserve existing ticket notes when rewriting the body. Leave the parts the reviewer did not comment on as they are.

Rules for this run:

- Edit only {{ .Ticket.FilePath }}. You may create temporary files outside the repository solely for note and summary submission.
- Do not modify other project files.
- Change the markdown body only. Leave the YAML frontmatter between the --- lines exactly as it is; the daemon owns those fields.
- Do not write code, do not run tests, and do not commit or push anything.
- Do not do the work the ticket describes. This run changes what the ticket asks for, nothing else.`

// defaultResumePrompt is sent instead of the stage prompt when a restart
// interrupted a stage and the daemon reattaches the agent to its own session.
// The stage prompt would tell the agent to begin the stage, which is the one
// thing a resumed run must not do.
const defaultResumePrompt = "Your previous run on ticket {{ .Ticket.ID }} — {{ .Ticket.Title }} was interrupted when the daemon restarted. " +
	"This is the same conversation, and the worktree still holds every change you made.\n\n" +
	"Re-read the ticket and check the worktree to see how far you got, then finish the stage you were working on. " +
	"Do not start it over and do not undo work that is already there."

// defaultStageBrief is appended to a stage agent's own system prompt. The
// daemon treats a status change as a human override and discards the stage
// outcome, even when the agent made the change itself.
var defaultStageBrief = template.Must(template.New("stage-brief").Parse(
	`You are running as stage "{{ .Stage }}" of Kontora ticket {{ .Ticket }}, in a
git worktree Kontora created for it.

Kontora decides the ticket's next status. Follow the result instructions in
the run prompt before exiting. A zero exit, note or final message cannot replace a required result.
If the run has no result instructions, exit 0 on success and non-zero on failure.

Do not set the status yourself. Kontora refuses done, cancel, move, pause,
retry, skip, set-stage, schedule, workflow-restart and release on {{ .Ticket }}.
Do not edit the ticket file by hand unless this run explicitly asks you to
revise its body. The daemon owns the frontmatter. Stage agents cannot run
archive, publish deployment receipts, or use plugin run, plugin redeliver or
plugin resolve-delivery. Stage agents also cannot use plugin install,
disable, uninstall, export or import.

Record what you did using the shared handoff instructions in the run prompt.
Use "kontora skills list" for topics and "kontora skills show <topic> [SECTION]"
for the installed reference.`))

// stageBrief renders the brief one run is given. An override replaces it whole
// and is used verbatim: a user who writes their own brief has said what they
// want the agent told.
func stageBrief(override, ticketID, stageName string) string {
	if strings.TrimSpace(override) != "" {
		return override
	}
	var b strings.Builder
	_ = defaultStageBrief.Execute(&b, struct{ Ticket, Stage string }{ticketID, stageName})
	return b.String()
}

func (d *Daemon) renderTicketPrompt(cfg *config.Config, tmpl string, t *ticket.Ticket, filePath, wtPath string) (string, error) {
	opts := prompt.Options{
		ReviewsDir: expandTilde(cfg.Plannotator.ReviewsDir),
		Logger:     d.log,
	}
	definition := cfg.Pipelines[t.Pipeline]
	if err := config.ValidateWorkflowFields(definition.Graph, t.GraphState); err != nil {
		return "", err
	}
	if definition.Graph != nil {
		opts.TicketFieldKeys = definition.Graph.TicketFields
	}
	var wake *ticket.WakeContext
	if t.GraphState != nil {
		wake = t.GraphState.Wake
	}
	inputs := definition.Inputs
	inputIDs := make([]string, len(inputs))
	for i, input := range inputs {
		inputIDs[i] = input.ID
	}
	files, err := d.materializeTicketFiles(cfg, t)
	if err != nil {
		return "", err
	}
	rendered, err := prompt.RenderWithOptions(tmpl, prompt.Data{
		Wake:         wake,
		TicketFields: t.GraphState.SelectedFields(),
		Ticket: prompt.TicketData{
			ID:          t.ID,
			Title:       t.Title(),
			Description: t.Body,
			FilePath:    filePath,
			Inputs:      prompt.WorkflowInputs(t.Inputs, inputIDs, files),
		},
	}, wtPath, opts)
	if err != nil {
		return "", err
	}
	if rendered == "" {
		return "", nil
	}

	rendered += "\n\n---"
	rendered += fmt.Sprintf("\nTask ID: %s", t.ID)
	rendered += fmt.Sprintf("\nTicket: %s", filePath)
	rendered += fmt.Sprintf("\nWorkspace: %s", wtPath)
	rendered += d.epicPromptContext(t.Parent)
	rendered += d.dependencyPromptContext(t, wtPath)

	return rendered, nil
}

// RunnerFunc runs a command and returns its result. The daemon calls the
// configured runner for every agent spawn. Two implementations are provided:
// DirectRunner (wraps process.Run) and the default tmux-based runner.
type RunnerFunc func(ctx context.Context, p RunnerParams) (process.Result, error)

// RunnerParams contains the parameters passed to a RunnerFunc.
type RunnerParams struct {
	Binary               string
	Args                 []string
	Dir                  string
	Timeout              time.Duration
	TicketID             string // ticket ID; also the tmux window name when AttemptID is empty
	AttemptID            string
	ReplaceEnv           bool
	RequireTermination   bool
	SessionName          string // tmux session; ignored by DirectRunner
	LogFile              string // path for agent output log (PTY capture or materialized session log)
	WaitForLog           bool   // wait for the log sink or report a capture error separately from the exit
	FailurePatterns      []string
	Interactive          bool              // use interactive tmux wait-for flow (for Claude agents)
	SessionID            string            // Claude session ID; used for session JSONL materialization after agent exit
	SessionDir           string            // pi session directory; used for session JSONL materialization after agent exit
	Env                  map[string]string // environment variables to set for the agent process
	OnReady              func()            // called after the agent process is running (e.g. tmux window created)
	StableWindowIdentity bool
	OnWindowCreated      func(tmux.WindowIdentity) error
	BeforeRelease        func() error
	withLaunchScope      func(release func() error) error
	ObservePayloadExit   bool
	// OnIdle is asked what to do each time an interactive agent signals it is
	// idle. Nil, which is every run but a checkpointing Claude one, finishes the
	// run on the first signal. DirectRunner ignores it: without a terminal there
	// is nothing to type into.
	OnIdle func(context.Context, tmux.IdleEvent) tmux.IdleDecision
	// IdleChannel and CompactChannel match this launch's Claude settings.
	// CompactChannel is empty for runs without a PostCompact hook.
	IdleChannel      string
	CompactChannel   string
	TerminalReported func() bool
}

// DirectRunner wraps process.Run for use without tmux (useful in tests).
func DirectRunner(ctx context.Context, p RunnerParams) (process.Result, error) {
	var logFile *os.File
	if p.LogFile != "" {
		if err := os.MkdirAll(filepath.Dir(p.LogFile), 0o755); err == nil {
			f, err := os.OpenFile(p.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err == nil {
				logFile = f
				defer logFile.Close()
			}
		}
	}
	env := p.Env
	if !p.ReplaceEnv {
		env = withCommonPath(env)
	}
	return process.Run(ctx, process.RunParams{
		Binary:             p.Binary,
		Args:               p.Args,
		Dir:                p.Dir,
		Timeout:            p.Timeout,
		Stdout:             logFile,
		Stderr:             logFile,
		Env:                envPairs(env),
		ReplaceEnv:         p.ReplaceEnv,
		RequireTermination: p.RequireTermination,
		OnReady:            p.OnReady,
	})
}

// withCommonPath returns env with PATH extended by the directories
// LookupBinary searches. A direct spawn inherits the daemon's own PATH, which
// under launchd omits ~/.local/bin, so a wrapper binary such as `nono` cannot
// find the agent named after its `--`. The tmux runner does not use this: its
// wrapper script appends the same directories to whatever the login shell
// built, rather than replacing it.
func withCommonPath(env map[string]string) map[string]string {
	out := make(map[string]string, len(env)+1)
	maps.Copy(out, env)
	current := out["PATH"]
	if current == "" {
		current = os.Getenv("PATH")
	}
	out["PATH"] = process.PathWith(current, process.CommonBinDirs()...)
	return out
}

// envPairs renders an environment map as the KEY=VALUE slice a subprocess
// takes.
func envPairs(env map[string]string) []string {
	pairs := make([]string, 0, len(env))
	for k, v := range env {
		pairs = append(pairs, k+"="+v)
	}
	return pairs
}

// tmuxRunner wraps tmux.Run for use as a RunnerFunc.
func tmuxRunner(ctx context.Context, p RunnerParams) (process.Result, error) {
	if p.ReplaceEnv {
		return process.Result{}, fmt.Errorf("tmux replacement environment requires the managed authority integration")
	}
	patterns := p.FailurePatterns
	if p.SessionID != "" || p.SessionDir != "" {
		patterns = nil
	}
	if p.SessionDir != "" { // Only Pi launches have a session directory.
		p.Args = piTmuxArgs(p.Binary, p.Args)
	}
	return tmux.Run(ctx, tmux.RunParams{
		Binary:               p.Binary,
		Args:                 p.Args,
		Dir:                  p.Dir,
		Timeout:              p.Timeout,
		TicketID:             p.TicketID,
		AttemptID:            p.AttemptID,
		SessionName:          p.SessionName,
		LogFile:              p.LogFile,
		WaitForLog:           p.WaitForLog,
		FailurePatterns:      patterns,
		Interactive:          p.Interactive,
		SessionID:            p.SessionID,
		Env:                  p.Env,
		PathDirs:             process.CommonBinDirs(),
		OnReady:              p.OnReady,
		OnIdle:               p.OnIdle,
		IdleChannel:          p.IdleChannel,
		CompactChannel:       p.CompactChannel,
		RequireTermination:   p.RequireTermination,
		TerminalReported:     p.TerminalReported,
		StableWindowIdentity: p.StableWindowIdentity,
		OnWindowCreated:      p.OnWindowCreated,
		BeforeRelease:        p.BeforeRelease,
		WithLaunchRelease:    p.withLaunchScope,
		ObservePayloadExit:   p.ObservePayloadExit,
	})
}

type Option func(*Daemon)

func WithLogger(l *slog.Logger) Option {
	return func(d *Daemon) { d.log = l }
}

func WithDebounce(dur time.Duration) Option {
	return func(d *Daemon) { d.debounce = dur }
}

// WithWaitPollInterval overrides how often a run's poller stats its waiting
// marker. Tests shorten it so a marker's appearance is observed in milliseconds.
func WithWaitPollInterval(dur time.Duration) Option {
	return func(d *Daemon) { d.waitPoll = dur }
}

func WithLockPath(path string) Option {
	return func(d *Daemon) { d.lockPath = path }
}

// WithConfigPath records the path the config was loaded from, so the daemon can
// serve and rewrite the on-disk config via the raw-config API.
func WithConfigPath(path string) Option {
	return func(d *Daemon) { d.configPath = path }
}

// WithStartupConfigHash pins the on-disk bytes observed before loading plugins.
func WithStartupConfigHash(hash [sha256.Size]byte) Option {
	return func(d *Daemon) { d.startupConfigHash = &hash }
}

// WithLoadedPlugins transfers the runtimes from the startup config load to Run.
func WithLoadedPlugins(plugins configload.Plugins) Option {
	return func(d *Daemon) { d.startupPlugins = plugins }
}

// WithWebTokenOverride sets the trimmed startup credential from the service environment.
func WithWebTokenOverride(token string) Option {
	return func(d *Daemon) { d.webTokenOverride = token }
}

// WithPocketIDConfig overrides the configured path to the private Pocket ID file.
func WithPocketIDConfig(path string) Option {
	return func(d *Daemon) { d.pocketIDConfigPath = path }
}

// WithConfigOverride registers the caller's command-line overrides. New applies
// fn to the starting config and every reload applies it again, so the running
// config and a freshly loaded one never disagree about a flag.
//
// `kontora start --address` and `--port` set fields that are never written to
// the config file. Without this, a reload would drop them: the daemon would
// keep serving on the flag's address, because the web listener is pinned, while
// warning on every reload that the file says otherwise.
//
// fn runs on each load, so it must be idempotent.
func WithConfigOverride(fn func(*config.Config)) Option {
	return func(d *Daemon) { d.configOverride = fn }
}

// WithRunner overrides the default runner (tmux-based). Use DirectRunner for
// tests that don't need tmux. Custom runners skip tmux preparation unless
// WithExecutionPreparer is also supplied.
func WithRunner(fn RunnerFunc) Option {
	return func(d *Daemon) {
		d.runner = fn
		d.journalRunner = fn != nil && reflect.ValueOf(fn).Pointer() == reflect.ValueOf(tmuxRunner).Pointer()
		if !d.executionPreparerExplicit {
			d.executionPreparer = nil
		}
	}
}

// WithSkipOrphanCleanup verifies recorded windows at startup but does not stop them.
func WithSkipOrphanCleanup() Option {
	return func(d *Daemon) { d.skipOrphanCleanup = true }
}

// WithMeterProvider records metrics through mp instead of building an exporter
// from the config. Tests pass a provider over an sdkmetric.ManualReader.
func WithMeterProvider(mp metric.MeterProvider) Option {
	return func(d *Daemon) { d.meterProvider = mp }
}

// WithNotifier replaces the notification seam, so a test can record what the
// daemon observed without standing up an HTTP endpoint.
func WithNotifier(n Notifier) Option {
	return func(d *Daemon) { d.notifier = n }
}

// WithVersion sets the build version for the web UI and telemetry.
func WithVersion(v string) Option {
	return func(d *Daemon) { d.version = v }
}

// PlannotatorSpawner runs the `plannotator review` subprocess and returns its
// captured stdout. Kept as a separate seam from the generic RunnerFunc because
// the rest of the codebase conflates "runner for an agent" with tmux lifecycle
// hooks that don't apply here.
type PlannotatorSpawner func(ctx context.Context, params PlannotatorParams) (stdout string, err error)

// PlannotatorParams carries inputs for a single plannotator invocation.
type PlannotatorParams struct {
	Binary string
	// Args is the full argument list, starting with the plannotator subcommand.
	// Code review passes "review"; a ticket annotation passes "annotate" and the
	// ticket file.
	Args    []string
	Dir     string
	Env     map[string]string
	Timeout time.Duration
}

// PlannotatorLookup resolves the plannotator binary to an absolute path.
// Returns the resolved path on success (usable directly as argv[0]) so the
// daemon can invoke the binary even when it lives outside the restricted
// PATH the daemon inherits. Tests inject this to skip real filesystem
// lookups when pairing with a fake spawner.
type PlannotatorLookup func(binary string) (string, error)

// AgentLookup resolves an agent binary to an absolute path. The daemon calls
// this before spawning so a missing binary fails with a clear, early error
// (instead of surfacing later as "agent exited too quickly" when the tmux
// shell wrapper can't find the binary on its stripped PATH).
type AgentLookup func(binary string) (string, error)

// WithPlannotatorSpawner overrides the default plannotator subprocess runner.
// Tests use this to return canned stdout without forking a real process.
func WithPlannotatorSpawner(fn PlannotatorSpawner) Option {
	return func(d *Daemon) { d.plannotatorSpawner = fn }
}

// WithPlannotatorLookup overrides the binary-available check. Tests use this
// to bypass exec.LookPath when pairing with a fake spawner.
func WithPlannotatorLookup(fn PlannotatorLookup) Option {
	return func(d *Daemon) { d.plannotatorLookup = fn }
}

// WithAgentLookup overrides the agent binary resolver. Tests inject a
// passthrough so they can use stand-in binary names (e.g. "agent1") without
// touching the filesystem.
func WithAgentLookup(fn AgentLookup) Option {
	return func(d *Daemon) { d.agentLookup = fn }
}

func defaultAgentLookup(binary string) (string, error) {
	return process.LookupBinary(binary)
}

// windowOps is the tmux identity surface used during recovery. The legacy
// list/kill hooks are only installed by tests for injected non-tmux runners.
type windowOps struct {
	list            func(session string) ([]string, error)
	kill            func(session, window string) error
	inspectIdentity func(tmux.WindowIdentity) (bool, error)
	killIdentity    func(tmux.WindowIdentity) error
}

var defaultWindowOps = windowOps{
	inspectIdentity: tmux.InspectWindowIdentity, killIdentity: tmux.KillWindowIdentity,
}

type Daemon struct {
	cfg                       atomic.Pointer[config.Config]
	initialConfigRevision     int64
	worktrees                 *worktree.Manager
	runner                    RunnerFunc
	executionPreparer         ExecutionPreparer
	executionPreparerExplicit bool
	plannotatorSpawner        PlannotatorSpawner
	plannotatorLookup         PlannotatorLookup
	finalSummarySpawner       FinalSummarySpawner
	turnSpawner               TurnSpawner
	agentLookup               AgentLookup
	skipOrphanCleanup         bool
	windows                   windowOps
	broker                    *web.SSEBroker
	svc                       *app.Service

	watchRetries map[string]ticketWatchRetry // owned by the ticket event loop
	disk         launchDiskGuard
	debounce     time.Duration
	waitPoll     time.Duration // how often a run's marker poller stats its file
	lockPath     string
	configPath   string
	instanceName string
	tmuxSession  string
	version      string
	log          *slog.Logger

	instanceNameSynthetic bool

	configuredTicketsDir string
	storeIdentityOnce    sync.Once
	storeIdentity        atomic.Pointer[string]
	tmuxSocket           atomic.Pointer[string]

	// metrics is never nil: New installs a no-op-backed recorder so no call
	// site needs an enabled check. Run replaces it when the config turns
	// export on. meterProvider, when set by WithMeterProvider, takes
	// precedence over the config and keeps Run from building an exporter.
	metrics       *metrics.Recorder
	meterProvider metric.MeterProvider

	// notifier is never nil: New installs a dispatcher, unless WithNotifier
	// supplies one. writeTicketFile and applyWaitMarker call it on
	// paths that hold d.mu, so it must never block or do I/O.
	//
	// notifierPinned marks one passed to WithNotifier, which outranks the
	// config the same way an injected meter provider does: a test that hands in
	// a recorder must see its own, not a dispatcher New would build.
	notifier            Notifier
	notifierPinned      bool
	events              *event.Bus
	pluginHistory       *observe.Recorder
	pluginJournal       *event.Journal
	pluginSubscriptions atomic.Pointer[pluginSubscriptions]

	// queueDepth mirrors len(d.queue). It exists so the queue-depth gauge can
	// be read from the exporter's collect path without taking d.mu:
	// that lock is held across tmux fork/exec and ticket file writes.
	queueDepth atomic.Int64

	// configOverride re-applies the caller's command-line overrides to every
	// config a reload loads. Set once at construction, read without a lock.
	configOverride func(*config.Config)

	webTokenOverride      string
	webToken              string // Resolved before the listener and workers start.
	pocketIDConfigPath    string
	pocketIDFallbackToken string // Bots still require a configured token.

	startupConfigHash *[sha256.Size]byte
	startupPlugins    configload.Plugins

	telegramReviews *telegramReviews
	telegramAPI     string

	pluginRuntime  atomic.Pointer[registry.Registry]
	pluginViews    pluginViewCache
	pluginJobs     pluginJobQueue
	pluginRecords  pluginRecordStore
	pluginOverride registry.Caller

	// reloadMu serializes reloads from SIGHUP, the watcher, config saves, and
	// manual plugin requests. It also protects config watch state and script paths.
	reloadMu    sync.Mutex
	reloadCtx   context.Context
	configWatch *configWatcher
	scriptPaths []string

	remoteMu sync.Mutex
	remote   map[string]remoteBoard

	secondaryMu     sync.Mutex
	secondary       map[string]*secondaryCatalog
	transferBlocked map[string]bool

	mu                     sync.Mutex
	tickets                map[string]*ticketState
	ticketIndexes          ticketIndexes
	externalDependencies   map[string]externalDependency
	executions             map[string]*executionClaim
	running                map[string]context.CancelFunc
	liveRuns               map[string]liveRun // ticket ID → the agent invocation in flight
	queued                 map[string]bool    // dedupe: prevents same ticket being enqueued twice
	runningBranches        map[string]string  // commonDir\x00branch → ticketID holding the branch
	recoveredReservations  map[string]recoveredReservation
	journalRunner          bool
	launches               atomic.Pointer[launchjournal.Journal]
	launchHeld             map[string]*slotPool // unresolved startup records, including deleted tickets
	pendingFinalizations   map[string]func(*ticket.Ticket)
	pendingOverrideCleanup map[string]terminalCleanupRequest
	sem                    *slotPool
	epicSem                *slotPool
	// actionRuns holds the in-place actions this process runs, by ticket ID.
	actionRuns map[string]*ticketActionExecution
	// retainedActionSlots keeps the agent slot of an action whose
	// termination is unconfirmed, by action ID, until the operator releases it.
	retainedActionSlots map[string]string
	// actionLifetime is the daemon run context that in-place actions use.
	actionLifetime atomic.Pointer[context.Context]
	// linkFollowUp replaces LinkTickets for a new follow-up in tests.
	linkFollowUp    func(id string, related []string) error
	managedDispatch *managedDispatch
	// waiting holds, per ticket, the question its running agent is blocked on,
	// as the run's marker poller last read it. Only a live run has an entry.
	waiting map[string]waitingState

	mergeStates    map[string]mergeStateEntry // guarded by d.mu
	mergeStateWake chan struct{}
	// waitAnnounced remembers, per live run, the question tool calls a waiting
	// notification already went out for. The pi extension rewrites the marker
	// back to an older still-open question when a newer one is answered, so the
	// previous marker alone cannot tell a new question from a returning one.
	waitAnnounced map[string]map[string]bool
	// notifyWarned remembers what each ticket was last warned about for its
	// notify: and notify_channels: fields, so re-reading an unchanged ticket
	// does not repeat the warning on every watcher event.
	notifyWarned       map[string]string
	plannotator        map[string]context.CancelFunc // in-flight plannotator subprocesses
	plannotatorReviews sync.Map                      // ticket ID -> *plannotatorReview; observed even outside d.mu
	// plannotatorDeferred holds the tickets whose pickup runTicket dropped
	// because a Plannotator session was open. releasePlannotator offers each of
	// them again when the session closes.
	plannotatorDeferred map[string]bool

	// selfWrites remembers, per ticket path, the bytes the daemon last wrote
	// there; a watcher event whose file content matches is the daemon's own.
	// One run can write a ticket twice inside one debounce interval, so
	// matching is by content.
	selfWrites   map[string][sha256.Size]byte
	selfWritesMu sync.Mutex

	// background tracks post-processing that outlives the ticket run that
	// started it, so Run does not return while it is still writing tickets.
	background sync.WaitGroup

	queue     priorityQueue
	queueCond *sync.Cond

	// scheduleWake asks the schedule loop to recompute its next deadline. It is
	// buffered so every path that can change a schedule can signal it without
	// blocking and without caring whether the loop is awake.
	scheduleWake        chan struct{}
	workflowWaitWake    chan struct{}
	supervisorWake      chan struct{}
	workflowProbes      map[string]*workflowProbe
	workflowPluginPolls map[string]*pluginWaitPoll
	workflowProbeJobs   []*workflowProbeJob
	preferWorkflowProbe bool
	workflowClock       WorkflowWaitClock
	workflowWaitRetries map[workflowWaitKey]time.Time // guarded by workflowEventsMu

	// scheduleRetry holds the backoff of a promotion that failed, keyed by
	// ticket id. Guarded by mu.
	scheduleRetry map[string]scheduleBackoff

	transcripts     transcriptCache
	unread          chatUnreadCache
	changes         changesCache
	activityIndexes activityIndexCache

	// assistant holds the dashboard assistant's in-flight turns and the tool
	// calls parked on a person. It keeps its own lock: a parked write blocks
	// the agent's tool boundary for as long as the person takes, and d.mu is
	// held across ticket writes.
	assistant *assistantState
	companion *companionState

	// automationMu serializes management and admission. Never take it under mu.
	automationMu              sync.Mutex
	automationStore           *automation.Store
	automationErr             error
	automationRoot            string
	automationWake            chan struct{}
	automationEventRoutes     atomic.Pointer[automationEventRoutes]
	automationExecutions      map[string]*automationExecution
	automationJobs            []*automationDispatchJob
	preferAutomation          bool
	automationActive          atomic.Int64
	automationLogLock         *os.File
	automationRecoveryBlocked bool
	configMutationMu          sync.Mutex
	botStoreOnce              sync.Once
	botRoot                   string
	botStore                  *bot.Store
	botCapabilities           sync.Map
	supervisorCapabilities    sync.Map
	pluginToolCapabilities    sync.Map
	supervisorPullRequests    SupervisorPullRequests
	botActions                sync.Map

	// webAddr is the address the web server listens on, so an assistant turn
	// can tell its agent where to send its own kontora calls. Empty until the
	// server starts, and empty for a daemon running without one.
	webAddr atomic.Pointer[string]

	// webBound closes when the web server first binds an address.
	webBound     chan struct{}
	webBoundOnce sync.Once

	// stats caches the Stats page payload and the sidecars it reads. It keeps
	// its own lock so aggregation never holds d.mu across file I/O.
	stats      *statsCache
	todayBrief todayBriefingCache
}

type ticketState struct {
	triggerChain []string
	ticket       *ticket.Ticket
	filePath     string
	modTime      time.Time
}

// liveRun addresses the agent invocation a ticket is running right now, so a
// reader can follow the session JSONL the agent is still appending to. params
// is read for its session locators only (SessionID, SessionDir, Env);
// startedAt tells a pi retry's session file apart from the previous attempt's
// in the directory they share.
//
// agent is the agent actually running, which on a pipeline ticket is the stage's
// and not the ticket's.
//
// It is deliberately not a ticketState field: an agent rewrites its own ticket
// mid-run, and every write replaces that struct.
type liveRun struct {
	stage     string
	agent     string
	run       int
	params    RunnerParams
	startedAt time.Time
	rawPath   string
}

func (d *Daemon) setLiveRun(ticketID string, lr liveRun) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.liveRuns[ticketID] = lr
}

func (d *Daemon) clearLiveRun(ticketID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.liveRuns, ticketID)
	d.telegramReviews.wake(ticketID)
}

// newTicketState builds a ticketState and stats filePath once to cache its
// modtime, so buildTicketInfo can set UpdatedAt without a stat per read.
// Construction sites all run after the file has been written/parsed, so the
// cached modtime is fresh.
func newTicketState(t *ticket.Ticket, filePath string) *ticketState {
	info, _ := os.Stat(filePath)
	return ticketStateFromFile(t, filePath, info)
}

func ticketStateFromFile(t *ticket.Ticket, filePath string, info os.FileInfo) *ticketState {
	ts := &ticketState{ticket: t, filePath: filePath}
	if continuesTicketRun(t) {
		ts.triggerChain = t.RunTriggerChain()
	}
	if info != nil {
		ts.modTime = info.ModTime()
	}
	return ts
}

func New(cfg *config.Config, opts ...Option) *Daemon {
	d := &Daemon{
		instanceNameSynthetic: cfg.InstanceNameSynthetic,

		worktrees:           worktree.New(expandTilde(cfg.WorktreesDir)),
		runner:              tmuxRunner,
		journalRunner:       true,
		launchHeld:          make(map[string]*slotPool),
		plannotatorSpawner:  defaultPlannotatorSpawner,
		plannotatorLookup:   defaultPlannotatorLookup,
		finalSummarySpawner: defaultFinalSummarySpawner,
		turnSpawner:         defaultTurnSpawner,
		agentLookup:         defaultAgentLookup,
		windows:             defaultWindowOps,
		broker:              web.NewSSEBroker(),
		watchRetries:        make(map[string]ticketWatchRetry),
		disk:                launchDiskGuard{freeMiB: availableDiskMiB},
		debounce:            time.Second,
		waitPoll:            defaultWaitPollInterval,
		lockPath:            defaultLockPath(),
		instanceName:        cfg.InstanceName,
		tmuxSession:         cfg.TmuxSessionName(),
		log: slog.New(charmlog.NewWithOptions(os.Stderr, charmlog.Options{
			ReportTimestamp: true,
		})),
		tickets:         make(map[string]*ticketState),
		running:         make(map[string]context.CancelFunc),
		liveRuns:        make(map[string]liveRun),
		queued:          make(map[string]bool),
		runningBranches: make(map[string]string),
		executions:      make(map[string]*executionClaim),
		sem:             &slotPool{limit: cfg.MaxConcurrentAgents},
		epicSem:         &slotPool{limit: cfg.MaxConcurrentEpicSupervisors},
		waiting:         make(map[string]waitingState),
		waitAnnounced:   make(map[string]map[string]bool),
		notifyWarned:    make(map[string]string),
		plannotator:     make(map[string]context.CancelFunc),

		mergeStates:         make(map[string]mergeStateEntry),
		mergeStateWake:      make(chan struct{}, 1),
		scheduleWake:        make(chan struct{}, 1),
		workflowWaitWake:    make(chan struct{}, 1),
		supervisorWake:      make(chan struct{}, 1),
		workflowProbes:      make(map[string]*workflowProbe),
		workflowPluginPolls: make(map[string]*pluginWaitPoll),
		workflowClock:       realWorkflowWaitClock{},
		scheduleRetry:       make(map[string]scheduleBackoff),
		plannotatorDeferred: make(map[string]bool),
		selfWrites:          make(map[string][sha256.Size]byte),
		assistant:           newAssistantState(),
		companion:           newCompanionState(),
		automationWake:      make(chan struct{}, 1),
		webBound:            make(chan struct{}),
		telegramReviews:     newTelegramReviews(),
		automationRoot:      os.Getenv("KONTORA_AUTOMATIONS_ROOT"),
		stats:               newStatsCache(),
	}
	d.initialConfigRevision = time.Now().UnixMicro()
	d.cfg.Store(cfg)
	for _, opt := range opts {
		opt(d)
	}
	// Same treatment the starting config gets and every reloaded one gets, in
	// the same order, so pinRestartOnly never compares a flag-set field against
	// the file's own value.
	if d.configOverride != nil {
		d.configOverride(cfg)
	}
	if d.pocketIDConfigPath == "" {
		d.pocketIDConfigPath = cfg.PocketIDConfigPath
	}
	d.configuredTicketsDir = cfg.TicketsDir
	d.queueCond = sync.NewCond(&d.mu)
	// An injected provider wins over the config: a test that passes one must
	// see its own reader, not an exporter Run would build. Everything else
	// starts on the no-op provider, so recording is free and safe before Run
	// decides whether to export.
	mp := metric.MeterProvider(noop.NewMeterProvider())
	if d.meterProvider != nil {
		mp = d.meterProvider
	}
	rec, err := metrics.NewWithProvider(mp)
	if err != nil {
		// Recorder methods tolerate a nil receiver, so the daemon runs on
		// without metrics rather than failing construction over them.
		d.log.Warn("building metric instruments failed, continuing without metrics", "err", err)
	}
	d.metrics = rec
	d.pluginHistory = observe.New(func(ctx context.Context, phase string, duration time.Duration) {
		d.metrics.PluginPhase(ctx, phase, duration)
	})
	d.telegramReviews.attach(d)
	d.notifierPinned = d.notifier != nil
	d.initNotifications()
	d.initEvents()
	d.svc = d.buildService()
	return d
}

// config returns the config currently in effect. A reload replaces the whole
// pointer, so a function that reads several fields must take one snapshot and
// use it throughout. Otherwise a concurrent reload can leave it with half the
// old values and half the new ones.
func (d *Daemon) config() *config.Config { return d.cfg.Load() }

// ticketLog returns a logger with the ticket ID pre-set.
func (d *Daemon) ticketLog(ticketID string) *slog.Logger {
	return d.log.With("ticket", ticketID)
}

func (d *Daemon) prepareStartup(cfg *config.Config) (string, error) {
	if err := cfg.Web.ValidateConnection(); err != nil {
		return "", err
	}
	token, err := cfg.Web.ResolveToken(d.webTokenOverride)
	if err != nil {
		return "", err
	}
	d.webToken = token
	d.pocketIDFallbackToken = ""
	// HTTP strips trailing spaces and tabs before bearer comparison.
	if d.pocketIDConfigPath != "" && (token == "" || strings.TrimRight(token, " \t") != token) {
		d.pocketIDFallbackToken = rand.Text()
	}
	tasksDir := expandTilde(cfg.TicketsDir)
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		return "", fmt.Errorf("creating tickets dir: %w", err)
	}
	// Resolve before scanning or watching so a symlink cannot redirect later writes.
	resolved, err := config.DirectoryIdentity(tasksDir)
	if err != nil {
		return "", fmt.Errorf("resolving tickets dir: %w", err)
	}
	return resolved, nil
}

func (d *Daemon) Run(ctx context.Context) error {
	return d.run(ctx, nil)
}

func (d *Daemon) run(ctx context.Context, ready chan<- struct{}) error {
	// Claim SIGHUP first. A signal delivered before signal.Notify takes its
	// default disposition and terminates the process, so every statement above
	// this one would be a window where a reload request kills the daemon. The
	// buffered channel holds one signal until the consumer goroutine starts.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	startupPlugins := d.startupPlugins
	d.startupPlugins = nil
	defer func() { startupPlugins.Close() }()

	lockFile, err := d.acquireLock()
	if err != nil {
		return fmt.Errorf("acquiring lock: %w", err)
	}
	defer d.releaseLock(lockFile)

	// Offline maintenance uses this same lock. Reject a superseded load
	// before creating directories, recovering work or starting plugins.
	if d.startupConfigHash != nil {
		raw, err := os.ReadFile(d.configPath)
		if err != nil {
			return fmt.Errorf("rechecking startup config: %w", err)
		}
		if sha256.Sum256(raw) != *d.startupConfigHash {
			return fmt.Errorf("config %s changed during startup; retry startup", d.configPath)
		}
	}

	// Startup snapshot. The values read here are frozen for the daemon's
	// lifetime, which is why reloadConfig pins them (see pinRestartOnly).
	startup := *d.config()
	cfg := &startup
	tasksDir, err := d.prepareStartup(cfg)
	if err != nil {
		return err
	}
	cfg.SetEffectiveTicketsDir(tasksDir)
	d.cfg.Store(cfg)
	pocketID, err := d.prepareWebAuth(ctx, cfg, tasksDir)
	if err != nil {
		return err
	}
	botStateLock, err := d.prepareBoardLogs(cfg)
	if err != nil {
		return err
	}
	defer d.releaseLock(botStateLock)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d.actionLifetime.Store(&ctx)

	// Flush metrics after the workers finish and the plugin registry closes or reaches its shutdown deadline.
	stopMetrics := d.startMetrics(ctx, cfg)
	defer stopMetrics()

	startupScripts := scriptSnapshots(startupPlugins)
	stopPlugins, err := d.startPlugins(ctx, cfg, startupPlugins)
	if err != nil {
		return err
	}
	startupPlugins = nil
	defer stopPlugins()
	if err := d.openPluginJournal(tasksDir); err != nil {
		return fmt.Errorf("reconcile plugin delivery journal: %w", err)
	}

	stopConfigWatch := d.openConfigWatcher()
	defer stopConfigWatch()

	// The dispatcher is configured before the scan and before the web server.
	// The scan's seeds are what a later transition diffs against, so a
	// dispatcher built after it would treat every ticket as newly seen and stay
	// silent on the first transition after every restart; and the web server
	// answers CreateTicket, which reads d.notifier from its own goroutine.
	notifyWorker := d.startNotifications(cfg)

	// Watch before scanning. A ticket written after the scan reads the
	// directory but before the watch is in place produces no event and no scan
	// entry, so it sits at todo until someone touches the file again. Events
	// that arrive during the rest of startup wait in the watcher's buffer until
	// the event loop below drains them; a ticket the scan already enqueued is
	// not enqueued twice, because handleFileChanged only acts on a status that
	// changed.
	w, err := watcher.New(tasksDir, d.debounce, watcher.MarkdownFilter)
	if err != nil {
		return fmt.Errorf("starting watcher: %w", err)
	}
	defer w.Close()

	blocked, recoveryErr := store.RecoverTransfers(tasksDir)
	d.mu.Lock()
	d.transferBlocked = blocked
	d.mu.Unlock()
	if recoveryErr != nil {
		if len(blocked) == 0 {
			return fmt.Errorf("recovering ticket transfers: %w", recoveryErr)
		}
		d.log.Error("recovering ticket transfers", "err", recoveryErr)
	}
	launches, err := launchjournal.Open(cfg.LogsDir, tasksDir, d.lockPath)
	if err != nil {
		return fmt.Errorf("open ticket launch journal: %w", err)
	}
	d.launches.Store(launches)
	if err := d.reconcileTicketLaunchesContext(ctx, true); err != nil {
		return fmt.Errorf("reconcile ticket launches: %w", err)
	}

	stopSecondary, err := d.startSecondary(ctx)
	if err != nil {
		return err
	}
	defer stopSecondary()

	if err := d.initialScan(tasksDir); err != nil {
		return fmt.Errorf("initial scan: %w", err)
	}

	d.recoverWorkflowProbes()
	stopAutomations := d.startAutomations(expandTilde(d.configuredTicketsDir))
	defer stopAutomations()
	d.recoverAutomationRuns()
	d.recoverTicketActions()

	d.applyEventConsumers(cfg)
	d.events.Start(ctx)
	defer d.events.Stop()

	stopCompanion := d.startCompanion()
	defer stopCompanion()
	stopMergeStates := d.startMergeStates(ctx)
	defer stopMergeStates()

	d.mu.Lock()
	taskCount, queuedCount := len(d.tickets), d.queue.Len()
	d.mu.Unlock()
	d.log.Info("daemon started", "dir", tasksDir, "tasks", taskCount, "queued", queuedCount, "tmux_session", d.tmuxSession)

	if err := d.openPluginJobs(); err != nil {
		return fmt.Errorf("reconcile plugin jobs: %w", err)
	}
	defer d.closePluginJobs()

	stopWeb, err := d.startWebServer(cfg.Web, pocketID)
	if err != nil {
		return err
	}
	defer stopWeb()

	// Registered before the cancel below so it runs after it: background work
	// stops on a cancelled context, and waiting first would hang.
	defer d.background.Wait()

	// Between the two: an assistant turn runs on a context of its own, so
	// cancelling the daemon's does not reach it and the wait above would sit
	// out the whole assistant timeout.
	defer d.assistant.stopAll()

	defer cancel()

	// On the cancellable context, so a cancelled daemon stops the worker before
	// the background wait registered above it drains.
	if notifyWorker != nil {
		d.background.Go(func() { notifyWorker(ctx) })
		d.background.Go(func() { d.telegramReviews.run(ctx) })
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		select {
		case <-d.webBound:
			d.discoverTmuxSocket(ctx, 5*time.Second, 5*time.Second)
		case <-ctx.Done():
		}
	})

	wg.Go(func() { d.runPluginDeliveries(ctx) })
	wg.Go(func() { d.runPluginSchedules(ctx) })
	wg.Go(func() { d.runPluginJobs(ctx) })
	wg.Go(func() { d.automationLoop(ctx) })
	wg.Go(func() { d.activityLoop(ctx) })
	wg.Go(func() { d.workflowWaitLoop(ctx) })
	wg.Go(func() { d.supervisorLoop(ctx) })
	wg.Go(func() { d.reconcileTicketLaunchLoop(ctx) })

	// Scheduler goroutine.
	wg.Go(func() {
		d.scheduler(ctx, &wg)
	})

	// Started after the initial scan, so its first pass sees every ticket the
	// scan registered and promotes the schedules that came due while the daemon
	// was down.
	wg.Go(func() {
		d.scheduleLoop(ctx)
	})

	d.startReloadTriggers(ctx, &wg, hup, startupScripts)

	removals := time.NewTicker(time.Second)
	defer removals.Stop()

	if ready != nil {
		close(ready)
	}

	// Event loop.
	for {
		select {
		case ev, ok := <-w.Events():
			if !ok {
				cancel()
				wg.Wait()
				return nil
			}
			d.handleEvent(ev)

		case err, ok := <-w.Errors():
			if !ok {
				cancel()
				wg.Wait()
				return nil
			}
			d.log.Error("watcher error", "err", err)

		case now := <-removals.C:
			d.recheckWatchedTickets(now)
			d.reconcileRegisteredRemovals()
			d.reconcileConditionFinalizations()

		case <-ctx.Done():
			d.log.Info("shutting down")
			d.killAll()
			wg.Wait()
			return nil
		}
	}
}

// startMetrics builds the configured exporter, registers the scheduler gauges,
// and returns the function that flushes and stops export.
//
// Failing to export must never keep tickets from running, so every error here
// warns and leaves the no-op recorder in place. An injected provider skips
// exporter construction entirely.
func (d *Daemon) startMetrics(ctx context.Context, cfg *config.Config) func() {
	stop := func() {}

	if d.meterProvider == nil && cfg.Metrics.Enabled != nil && *cfg.Metrics.Enabled {
		insecure, conflict := cfg.Metrics.ResolveInsecure()
		if conflict {
			d.log.Warn("metrics.endpoint states its own scheme, which overrides metrics.insecure",
				"endpoint", cfg.Metrics.Endpoint, "insecure", cfg.Metrics.Insecure)
		}
		rec, shutdown, err := metrics.New(ctx, metrics.Options{
			Enabled:     true,
			Endpoint:    cfg.Metrics.Endpoint,
			Headers:     cfg.Metrics.Headers,
			Interval:    cfg.Metrics.Interval.Duration,
			Insecure:    insecure,
			ServiceName: metrics.DefaultServiceName,
			Version:     d.version,
			Instance:    d.instanceName,
		})
		if err != nil {
			d.log.Warn("metrics exporter failed to start, continuing without it", "err", err)
		} else {
			d.metrics = rec
			stop = func() {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := shutdown(shutdownCtx); err != nil {
					d.log.Warn("metrics shutdown failed", "err", err)
				}
			}
			d.log.Info("metrics export started",
				"endpoint", cfg.Metrics.Endpoint, "interval", cfg.Metrics.Interval, "insecure", insecure)
		}
	}

	// Registered against whichever recorder is in place; on the no-op one this
	// costs nothing. Pool reads share the scheduler's mutex with admissions,
	// releases and reload resizing.
	if err := d.metrics.ObserveScheduler(
		func() int64 {
			d.mu.Lock()
			defer d.mu.Unlock()
			return int64(d.sem.used + d.epicSem.used)
		},
		func() int64 {
			d.mu.Lock()
			defer d.mu.Unlock()
			return int64(d.sem.limit + d.epicSem.limit)
		},
		func() int64 { return d.queueDepth.Load() },
	); err != nil {
		d.log.Warn("registering scheduler gauges failed", "err", err)
	}

	return stop
}

func (d *Daemon) acquireLock() (*os.File, error) {
	path := expandTilde(d.lockPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock held by another process: %w", err)
	}
	return f, nil
}

func (d *Daemon) releaseLock(f *os.File) {
	// Keep the inode stable for offline commands sharing this lock. Unlinking
	// it would permit a second process to lock a different inode at this path.
	f.Close()
}

// initialScan registers every canonical ticket in the directory and queues the
// ones that are ready to run. It is two passes: readiness is decided against the
// whole store, which a single pass would still be building when it reached the
// first todo ticket.
func (d *Daemon) initialScan(dir string) error {
	d.freezeStoreIdentity(dir)
	paths, err := ticket.ListFiles(dir)
	if err != nil {
		return err
	}
	cfg := d.config()
	scanned := make([]*ticket.Ticket, 0, len(paths))
	ticket.ParseFilesOrdered(paths, d.readInitialTicket, func(f ticket.ParsedFile) {
		if t := d.registerInitialTicket(cfg, f); t != nil {
			scanned = append(scanned, t)
		}
	})

	// Recovery needs the complete ticket set before deciding supervision scope.
	d.mu.Lock()
	for _, t := range scanned {
		d.recoverInitialTicketLocked(cfg, t)
	}
	d.rederiveAllEpicsLocked()
	d.mu.Unlock()

	if !*cfg.AutoPickUp {
		return nil
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range scanned {
		if !t.Kontora || t.Status != ticket.StatusTodo {
			continue
		}
		if len(d.blockersLocked(t)) == 0 {
			d.ticketLog(t.ID).Info("enqueuing", "pipeline", t.Pipeline, "stage", t.Stage)
		}
		// enqueue applies the readiness guard and logs the dependencies that
		// hold the ticket back.
		d.enqueueAutomatic(t)
	}
	return nil
}

func (d *Daemon) recoverInitialTicketLocked(cfg *config.Config, t *ticket.Ticket) {
	id := t.ID
	if d.launchBlocksRecovery(id) || d.reconcileClaimedExecutionLocked(cfg, t) {
		return
	}
	_, journalErr := os.Stat(executionPath(cfg, id))
	if errors.Is(journalErr, os.ErrNotExist) && !workflowConditionJournalExists(cfg, id) {
		started := t.StartedAt != nil && !t.StartedAt.IsZero()
		if t.IsPassiveEpic() || (!t.IsRunning() && t.InvocationID == "" && (!started || t.GraphState != nil)) {
			return
		}
		if !t.IsRunning() || !t.Kontora {
			if d.journalRunner && inactiveLegacyRunCommitted(t) {
				return
			}
			epicID, scopeErr := d.supervision(t, t.AnnotationReturnStatus != "")
			if epicID == "" && scopeErr == nil {
				// A legacy status override can be saved before the worker stops.
				if d.journalRunner && (t.Kontora || t.ClaimedBy == d.instanceName) &&
					(t.Status == ticket.StatusPaused || t.Status == ticket.StatusTodo) {
					d.confirmRecoveryTerminationLocked(t)
				}
				return
			}
		}
	}
	path := d.tickets[id].filePath
	if handled, err := d.reconcileExecutionLocked(t, path); err != nil {
		return
	} else if !handled {
		before := t.Clone()
		_ = t.SetField("status", string(ticket.StatusTodo))
		if err := d.writeTicketLocked(t, path, notify.OriginObserved); err != nil {
			d.ticketLog(id).Error("crash recovery: write failed", "err", err)
			*t = *before
			d.reserveRecoveredExecutionLocked(t)
		}
	}
	d.installTicketLocked(id, newTicketState(t, path))
}

// An inactive legacy ticket may be the committed result of its last run. Use
// its local history, not the status or completed_at (which an override can set).
func inactiveLegacyRunCommitted(t *ticket.Ticket) bool {
	if t.IsRunning() || t.InvocationID != "" || t.StartedAt == nil || t.StartedAt.IsZero() {
		return false
	}
	for i, h := range t.History {
		if i < t.ImportedHistoryCount || h.StartedAt == nil || h.CompletedAt == nil || h.CompletedAt.Before(*h.StartedAt) {
			continue
		}
		// A bound invocation required verified termination and can record the
		// process start instead of the claim start. For an ordinary run, a
		// successful noninteractive Pi launch did not keep a shell. Legacy
		// failures could leave one, and Claude could report success after an
		// unconfirmed /exit, so their history alone is not stop evidence.
		if h.InvocationID != "" && !h.StartedAt.Before(*t.StartedAt) ||
			h.SessionKind == agentKindPi && h.ExitCode == 0 && h.StartedAt.Equal(*t.StartedAt) {
			return true
		}
	}
	return false
}

func (d *Daemon) handleEvent(ev watcher.Event) {
	// Atomic replacement can report either event, in either order.
	if ev.Op == watcher.OpChanged || ev.Op == watcher.OpRemoved {
		d.retryWatchedTicket(ev.Path, d.observeFileChange(ev.Path, true))
	}
}

func (d *Daemon) handleFileChanged(path string) {
	if err := d.observeFileChange(path, false); err != nil {
		d.log.Error("read failed", "path", path, "err", err)
	}
}

func (d *Daemon) observeFileChange(path string, fromWatcher bool) error {
	if d.isTransferBlocked(strings.TrimSuffix(filepath.Base(path), ".md")) {
		return nil
	}
	if err := ticket.CheckBoardControl(expandTilde(d.config().TicketsDir)); err != nil {
		return fmt.Errorf("external ticket event refused while board authority requires reconciliation: %w", err)
	}
	observed, err := os.Stat(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return d.adoptObservedTicket(path, observed, data, fromWatcher)
}

func (d *Daemon) adoptObservedTicket(path string, observed os.FileInfo, data []byte, fromWatcher bool) error {
	t, parseErr := ticket.ParseBytes(data)
	d.mu.Lock()
	defer d.mu.Unlock()
	id := strings.TrimSuffix(filepath.Base(path), ".md")
	if d.transferBlocked[id] || ticket.CheckPeerTransfer(filepath.Dir(path), id) != nil {
		return nil
	}
	// A daemon replacement during parsing already updated the cached state.
	current, err := os.Stat(path)
	if !sameObservedFile(observed, current, nil, err) {
		return err
	}
	// Explicit reconciliation also handles metadata-only changes.
	if fromWatcher && d.isObservedSelfWrite(path, data) {
		return nil
	}
	if parseErr != nil {
		d.log.Error("parse failed", "path", path, "err", parseErr)
		return nil
	}
	t.FilePath = path
	if d.acceptObservedTicket(t, path) {
		d.applyObservedTicketLocked(t, path)
	}
	return nil
}

func (d *Daemon) applyObservedTicketLocked(t *ticket.Ticket, path string) {
	id := t.ID
	log := d.ticketLog(id)
	cfg := d.config()
	prev := d.replaceTicketStateLocked(id, newTicketState(t, path))
	known := prev != nil
	var prevT *ticket.Ticket
	if known {
		prevT = prev.ticket
	}
	d.warnObservedWorkflowMismatchLocked(prevT, t)
	// An external edit, the local CLI writing a ticket file itself for example,
	// sends only with notifications.all_changes. The watcher debounces, so a
	// burst arrives as one settling point rather than as every status it passed through.
	d.observeTicket(t, notify.OriginObserved, ticketWrite{}, d.recordObservedTicket(prevT, t))
	d.warnUnmatchedNotifyLocked(cfg, t)
	d.broadcastTicketUpdate(t.ID)

	// An external edit can change this ticket's own deps or a status that
	// releases the tickets waiting on it, so the queue is reconciled whether or
	// not the status switch below has anything to do.
	defer d.reconcileDependenciesLocked(t.ID)
	// The edit can also add, move or remove a schedule, so the timer's next
	// deadline is recomputed whether or not this ticket is the nearest one.
	defer d.signalSchedule()
	defer d.signalWorkflowWait()
	defer d.signalSupervisors()
	// An external edit to a child, or to the epic's own kind or children list,
	// is a reason to derive the epic again. A hand-edited parent field moves the
	// ticket between two epics, so both ends are derived.
	if t.Kind == ticket.KindEpic {
		defer d.rederiveEpicLocked(t.ID, "", epicPluginChange{})
	} else {
		defer d.rederiveEpicMoveLocked(prevT, t, epicPluginChange{})
	}

	if retained, _ := d.reconcileRetainedExecutionLocked(t, path); retained {
		return
	}

	d.cancelChangedExecutionLocked(t)
	if !t.Kontora {
		return
	}

	switch {
	case t.Status == ticket.StatusTodo:
		if !known || prev.ticket.Status != ticket.StatusTodo {
			if cancel, ok := d.running[t.ID]; ok {
				log.Info("killing agent", "reason", "status changed to todo")
				cancel()
			}
			if !*cfg.AutoPickUp {
				log.Info("skipping auto pick-up", "pipeline", t.Pipeline)
			} else if !known {
				log.Info("new ticket", "pipeline", t.Pipeline)
				d.enqueueAutomatic(t)
			} else {
				log.Info("enqueuing", "previous_status", string(prev.ticket.Status), "pipeline", t.Pipeline, "stage", t.Stage)
				d.enqueueAutomatic(t)
			}
		}
	case t.IsRunning():
		if d.claimedElsewhere(t) {
			// Another instance claimed this ticket and its claim reached us
			// through sync. If we're running it, yield: cancel our agent and
			// leave the file alone. The cancelled-context path in the exit
			// handlers writes nothing, so the foreign claim and worktree survive.
			if cancel, ok := d.running[t.ID]; ok {
				log.Info("yielding: ticket claimed by another instance", "claimed_by", t.ClaimedBy)
				cancel()
			}
			return
		}
		// Claimed by us but no local agent is running it: a stale self-claim that
		// came back through sync, or the both-sides-yielded state. Reset it to
		// todo and re-enqueue, matching live crash recovery.
		if _, running := d.running[id]; !running && !d.launchBlocksRecovery(id) && t.ClaimedBy == d.instanceName && !t.IsPassiveEpic() {
			log.Info("recovering stale self-claim", "claimed_by", t.ClaimedBy)
			if handled, err := d.reconcileExecutionLocked(t, path); err != nil {
				return
			} else if !handled {
				before := t.Clone()
				_ = t.SetField("status", string(ticket.StatusTodo))
				if err := d.writeTicketLocked(t, path, notify.OriginObserved); err != nil {
					log.Error("recover stale self-claim: write failed", "err", err)
					*t = *before
					d.reserveRecoveredExecutionLocked(t)
				}
			}
			d.installTicketLocked(id, newTicketState(t, path))
			d.enqueueAutomatic(t)
			d.broadcastTicketUpdate(id)
		}
	case t.Status == ticket.StatusPaused, t.Status == ticket.StatusHumanReview, t.Status == ticket.StatusCancelled, t.Status == ticket.StatusOpen:
		if cancel, ok := d.running[t.ID]; ok {
			log.Info("killing agent", "reason", "user set "+string(t.Status))
			cancel()
		}
	case t.Status == ticket.StatusDone, t.Status == ticket.StatusArchived:
		if cancel, ok := d.running[t.ID]; ok {
			log.Info("killing agent", "reason", "user set "+string(t.Status))
			cancel()
		}
	default:
		if cfg.IsCustomStatus(string(t.Status)) {
			if cancel, ok := d.running[t.ID]; ok {
				log.Info("killing agent", "reason", "user set "+string(t.Status))
				cancel()
			}
		}
	}
	if known {
		d.authorizeObservedTerminalCleanupLocked(log, prev.ticket, t, path)
	}
}

func (d *Daemon) cancelChangedExecutionLocked(t *ticket.Ticket) {
	// Marker removal cancels even after config removal; teardown retains the reservation.
	if claim := d.executions[t.ID]; claim != nil && (!t.IsRunning() || executionOf(t) != claim.expected) {
		if cancel := d.running[t.ID]; cancel != nil {
			d.ticketLog(t.ID).Info("killing agent", "reason", "execution identity changed")
			cancel()
		}
	}
}

func (d *Daemon) handleFileRemovedLocked(ts *ticketState) {
	id := ts.ticket.ID
	d.forgetSelfWrite(ts.filePath)
	if cancel := d.running[id]; cancel != nil {
		d.ticketLog(id).Info("killing agent", "reason", "confirmed ticket deletion", "path", ts.filePath)
		cancel()
	}
	d.cancelWorkflowProbeLocked(id)
	d.removeQueuedLocked(id)
	d.broadcastTicketDeleted(ts)
	d.removeTicketLocked(id)
	d.forgetNotifyLocked(id)
	d.signalSchedule()
	d.reconcileDependenciesLocked(id)
	if parent := ts.ticket.Parent; parent != "" {
		d.rederiveEpicLocked(parent, "", epicPluginChange{})
	}
}

// ticketBranch returns the branch name for a ticket, using the ticket's
// existing branch if set, otherwise generating one from the config prefix.
// It takes the caller's config snapshot because branch_prefix reloads live: a
// caller that reads it twice can reserve one branch name and check out another.
func ticketBranch(cfg *config.Config, t *ticket.Ticket) string {
	if b := strings.TrimSpace(t.Branch); b != "" {
		return b
	}
	return worktree.BranchName(cfg.BranchPrefixFor(t.Path), t.ID)
}

// autoTicketBranch returns the branch a ticket that carries none would run on:
// the slug-derived name when its project has branch naming on and the title
// yields a slug, the ID-derived name otherwise. Pickup produces the same two
// names, one through the claim transaction and one through ticketBranch,
// so the web UI can show this before a run starts.
func autoTicketBranch(cfg *config.Config, t *ticket.Ticket) string {
	_, project, _ := cfg.ProjectFor(t.Path)
	prefix, naming := cfg.BranchSettings(project)
	return autoBranchName(prefix, naming, t.ID, t.Title)
}

func autoBranchName(prefix string, naming config.BranchNaming, id string, title func() string) string {
	if naming.Mode == config.BranchNamingModeSlug {
		if slugID, ok := ticketSlugID(id, title()); ok {
			id = slugID
		}
	}
	return worktree.BranchName(prefix, id)
}

func generatedTicketBranch(cfg *config.Config, t *ticket.Ticket) (string, bool) {
	id, ok := ticketSlugID(t.ID, t.Title())
	if !ok {
		return "", false
	}
	return worktree.BranchName(cfg.BranchPrefixFor(t.Path), id), true
}

func ticketSlugID(id, title string) (string, bool) {
	slug := worktree.Slug(title)
	if slug == "" {
		return "", false
	}
	return slug + "-" + id, true
}

// ticketBase returns the branch a ticket's worktree is cut from. Empty means
// the repository's default branch. Unlike ticketBranch it takes no config
// snapshot, because no config value feeds it.
func ticketBase(t *ticket.Ticket) string {
	return strings.TrimSpace(t.BaseBranch)
}

// removeWorktreeAt removes the git worktree at wtPath. Logs but does not
// propagate errors — a failed cleanup should not block ticket completion.
// Dirty worktrees are preserved (branch and directory kept intact).
func (d *Daemon) removeWorktreeAt(log *slog.Logger, t *ticket.Ticket, repoPath, wtPath string) {
	if wtPath == "" {
		return
	}
	cfg := d.config()
	removed, err := d.removeKnownTicketWorktree(cfg, t, repoPath, wtPath, ticketBranch(cfg, t))
	d.logRemoveResult(log, removed, err)
}

// The caller supplies the path used by the execution, not a new branch lookup
// based on edited ticket fields. A recorded checkout must agree with both.
func (d *Daemon) removeKnownTicketWorktree(cfg *config.Config, t *ticket.Ticket, repoPath, wtPath, branch string) (bool, error) {
	if t.HasOwnershipMetadata() || d.claimedElsewhere(t) || ticket.CheckBoardControl(expandTilde(cfg.TicketsDir)) != nil {
		return false, fmt.Errorf("ordinary cleanup refused for managed or foreign control state")
	}
	if repoPath == "" {
		return false, fmt.Errorf("%w: execution checkout repository missing", worktree.ErrRecoveryRequired)
	}
	common, err := worktree.CommonDir(repoPath)
	if err != nil {
		return false, err
	}
	if ticketRepo := expandTilde(t.Path); ticketRepo != repoPath {
		if ticketRepo == "" {
			return false, fmt.Errorf("%w: ticket checkout repository missing", worktree.ErrRecoveryRequired)
		}
		ticketCommon, err := worktree.CommonDir(ticketRepo)
		if err != nil || ticketCommon != common {
			return false, fmt.Errorf("%w: ticket checkout repository changed", worktree.ErrRecoveryRequired)
		}
	}
	expected := worktree.Checkout{Repository: common, Path: launchWorktreePath(wtPath), Branch: branch}
	recorded, err := readTicketCheckout(cfg, t.ID)
	if err != nil {
		return false, fmt.Errorf("reading ticket checkout: %w", err)
	}
	if recorded != nil && *recorded != expected {
		return false, fmt.Errorf("%w: recorded ticket checkout does not match the execution", worktree.ErrRecoveryRequired)
	}
	if recorded == nil && t.HasCheckoutInput() {
		return false, fmt.Errorf("%w: pull request or branch checkout has no ticket record", worktree.ErrRecoveryRequired)
	}
	return d.removeGuardedTicketWorktree(cfg, t, repoPath, expected)
}

func (d *Daemon) removeGuardedTicketWorktree(cfg *config.Config, t *ticket.Ticket, repoPath string, checkout worktree.Checkout) (bool, error) {
	if err := d.workflowWorktreeHolder(repoPath, checkout.Path); err != nil {
		return false, err
	}
	if err := d.GuardTicketLaunch("", checkout.Repository, checkout.Branch, checkout.Path); err != nil {
		return false, err
	}
	return d.removeTicketWorktree(cfg, t, repoPath, checkout)
}

func (d *Daemon) logRemoveResult(log *slog.Logger, removed bool, err error) {
	switch {
	case errors.Is(err, worktree.ErrDirtyWorktree):
		log.Warn("worktree has local changes or files, keeping it")
	case err != nil:
		log.Warn("worktree cleanup failed", "err", err)
	case removed:
		log.Info("worktree removed")
	}
}

// claimedElsewhere reports whether the ticket carries a non-empty claim owned
// by a different instance. It guards every place the daemon would otherwise
// overwrite a ticket that another machine on the shared tickets_dir is running.
// This is an ownership guard, independent of the ticket's running status.
func (d *Daemon) claimedElsewhere(t *ticket.Ticket) bool {
	return t.ClaimedBy != "" && t.ClaimedBy != d.instanceName
}

// isUserOverride returns true if the status represents a user-initiated
// override that should prevent the exit handler from changing the status.
func (d *Daemon) isUserOverride(s ticket.Status) bool {
	return s == ticket.StatusPaused || s == ticket.StatusHumanReview ||
		s == ticket.StatusCancelled || s == ticket.StatusOpen ||
		s == ticket.StatusDone || s == ticket.StatusArchived ||
		d.config().IsCustomStatus(string(s))
}

func sameTicketCheckoutTarget(cfg *config.Config, a, b *ticket.Ticket) bool {
	if a.ID != b.ID || a.Path != b.Path || ticketBranch(cfg, a) != ticketBranch(cfg, b) {
		return false
	}
	apr, bpr := a.PullRequest(), b.PullRequest()
	if (apr == nil) != (bpr == nil) || apr != nil && *apr != *bpr {
		return false
	}
	abr, bbr := a.GitBranch(), b.GitBranch()
	if abr == nil || bbr == nil {
		return abr == bbr
	}
	return *abr == *bbr
}

// A branch name in the edited ticket's repository is not proof of ownership.
// Older tickets without a recorded checkout can only clean up the managed path.
// The caller must hold d.mu from ticket validation through removal.
func (d *Daemon) cleanupWorktreeLocked(log *slog.Logger, t *ticket.Ticket, branchKey string) {
	cfg := d.config()
	if t.HasOwnershipMetadata() || d.claimedElsewhere(t) || ticket.CheckBoardControl(expandTilde(cfg.TicketsDir)) != nil {
		log.Warn("ordinary cleanup refused for managed or foreign control state")
		return
	}
	repoName, repoPath, err := d.resolvePath(t)
	if err != nil {
		log.Warn("worktree cleanup: resolve path failed", "err", err)
		return
	}
	commonDir, err := worktree.CommonDir(repoPath)
	if err != nil {
		log.Warn("worktree cleanup: resolve repository identity failed", "err", err)
		return
	}
	branch := ticketBranch(cfg, t)
	key := commonDir + "\x00" + branch
	if branchKey != "" && branchKey != key {
		log.Warn("worktree cleanup skipped because execution checkout identity changed")
		return
	}
	_, running := d.running[t.ID]
	_, branchReserved := d.branchHolderLocked(key)
	if running || branchReserved {
		log.Warn("worktree cleanup deferred while execution remains reserved")
		return
	}
	checkout, err := readTicketCheckout(cfg, t.ID)
	if err != nil {
		log.Warn("worktree cleanup: read checkout identity failed", "err", err)
		return
	}
	if checkout == nil {
		if t.HasCheckoutInput() {
			return
		}
		managed := d.worktrees.Path(repoName, t.ID)
		checkout = &worktree.Checkout{
			Repository: commonDir, Branch: branch,
			Path: filepath.Join(launchWorktreePath(filepath.Dir(managed)), filepath.Base(managed)),
		}
	} else if checkout.Repository != commonDir || checkout.Branch != branch {
		log.Warn("worktree cleanup skipped because recorded checkout identity changed")
		return
	}
	// Keep the daemon reservation check and removal indivisible relative to
	// pickup. TryRemoveCheckout will preserve the checkout rather than wait
	// for a Git ownership lock held by (possibly hook-running) worktree add.
	removed, err := d.removeGuardedTicketWorktree(cfg, t, repoPath, *checkout)
	d.logRemoveResult(log, removed, err)
}

// blockersLocked returns the dependency ids that hold a ticket back: the ones
// naming a ticket that is not closed, and the ones naming no ticket at all.
// Must be called with d.mu held.
func (d *Daemon) blockersLocked(t *ticket.Ticket) []string {
	var blockers []string
	for _, dep := range t.Deps {
		if dep == "" {
			continue
		}
		if prerequisite, _ := d.dependencyLocked(dep); prerequisite != nil && ticket.IsDependencyResolved(prerequisite.Status) {
			continue
		}
		blockers = append(blockers, dep)
	}
	return blockers
}

// dependentsLocked returns the ids of the tracked tickets whose deps name id,
// including a hand-edited self-dependency. Must be called with d.mu held.
func (d *Daemon) dependentsLocked(id string) []string {
	return slices.Collect(maps.Keys(d.ticketIndexes.dependents[id]))
}

// reconcileDependenciesLocked re-checks a ticket and every ticket that depends
// on it against the dependency graph: one that became ready is queued, one that
// became blocked is dropped from the queue. A running ticket is left alone, so
// an edge added mid-run does not interrupt it. Must be called with d.mu held.
func (d *Daemon) reconcileDependenciesLocked(id string) {
	d.reconcileTicketReadinessLocked(id)
	d.reconcileDependentsLocked(id)
}

// Creation, claim and deletion handle their own ticket separately, but also
// change whether a primary dependency can resolve under this ID.
func (d *Daemon) reconcileDependentsLocked(id string) {
	for dependent := range d.ticketIndexes.dependents[id] {
		if dependent != id {
			d.reconcileTicketReadinessLocked(dependent)
		}
	}
}

func (d *Daemon) reconcileTicketReadinessLocked(id string) {
	ts := d.tickets[id]
	if ts == nil || !ts.ticket.Kontora || ts.ticket.Status != ticket.StatusTodo {
		return
	}
	if _, running := d.running[id]; running {
		return
	}
	t := ts.ticket
	if d.foreignWorkflowContinuation(t) {
		d.removeQueuedLocked(id)
		return
	}
	if len(d.blockersLocked(t)) == 0 {
		if t.GraphState != nil && t.GraphState.Continuation {
			d.enqueue(t)
		} else {
			d.enqueueAutomatic(t)
		}
		return
	}
	if d.queued[id] && slices.ContainsFunc(d.queue, func(item *queueItem) bool {
		return item.ticketID == id && item.explicit
	}) && d.pickupDependenciesResolvedLocked(t) {
		return
	}
	d.removeQueuedLocked(id)
}

func (d *Daemon) pickupDependenciesResolvedLocked(t *ticket.Ticket) bool {
	cfg := d.config()
	repo := &daemonMutationRepository{d: d, disk: store.NewDiskRepo(cfg.TicketsDir)}
	return pickupDependenciesResolved(cfg, repo, t.Deps)
}

// enqueue adds an explicit request or pipeline continuation. Unlike automatic
// pickup, these remain eligible when auto_pick_up is disabled. Requires d.mu.
func (d *Daemon) enqueue(t *ticket.Ticket) {
	d.enqueueLocked(t, true)
}

// enqueueAutomatic adds background pickup work, subject to auto_pick_up at
// dequeue as well as enqueue time. Requires d.mu.
func (d *Daemon) enqueueAutomatic(t *ticket.Ticket) {
	d.enqueueLocked(t, false)
}

func (d *Daemon) enqueueLocked(t *ticket.Ticket, explicit bool) {
	if !explicit && !*d.config().AutoPickUp {
		return
	}
	if t != nil && !d.queued[t.ID] {
		if blockers := d.blockersLocked(t); len(blockers) > 0 && (!explicit || !d.pickupDependenciesResolvedLocked(t)) {
			d.ticketLog(t.ID).Info("not queued: blocked by dependencies", "blockers", strings.Join(blockers, ", "))
			return
		}
	}
	d.enqueueReadyLocked(t, explicit)
}

func (d *Daemon) enqueueReadyLocked(t *ticket.Ticket, explicit bool) {
	if t == nil || !t.Kontora || d.checkTransferAdmissionLocked(t.ID) != nil || t.HasOwnershipMetadata() || d.foreignWorkflowContinuation(t) || ticket.CheckBoardControl(expandTilde(d.config().TicketsDir)) != nil {
		return
	}
	// Passive epic statuses summarize children, not an execution request.
	if t.IsPassiveEpic() {
		return
	}
	if d.queued[t.ID] {
		if explicit {
			for _, item := range d.queue {
				if item.ticketID == t.ID {
					item.explicit = true
					break
				}
			}
			d.queueCond.Signal()
		}
		return
	}
	d.queued[t.ID] = true
	heap.Push(&d.queue, &queueItem{
		explicit:   explicit,
		ticketID:   t.ID,
		created:    derefTime(t.Created),
		enqueuedAt: time.Now(),
	})
	d.syncQueueDepthLocked()
	d.queueCond.Signal()
}

// syncQueueDepthLocked republishes the queue length for the depth gauge. Must
// be called with d.mu held, at every point that changes the heap. Storing the
// length rather than stepping a counter keeps the two from drifting when a
// removal finds nothing to remove.
func (d *Daemon) syncQueueDepthLocked() {
	d.queueDepth.Store(int64(d.queue.Len()))
}

func (d *Daemon) scheduler(ctx context.Context, wg *sync.WaitGroup) {
	d.dispatch(ctx, wg)
}

// claimableLocked reports whether a popped ticket may still be started, and
// returns its state when it may. Everything here can have changed between the
// enqueue and this claim. Must be called with d.mu held.
func (d *Daemon) claimableLocked(ticketID string, log *slog.Logger) (*ticketState, bool) {
	return d.claimablePickupLocked(ticketID, log, true)
}

func (d *Daemon) pickupEligible(t *ticket.Ticket) bool {
	return t.Kontora && t.Status == ticket.StatusTodo && !t.IsPassiveEpic() && !t.HasOwnershipMetadata() && !d.foreignWorkflowContinuation(t)
}

func (d *Daemon) claimablePickupLocked(ticketID string, log *slog.Logger, explicit bool) (*ticketState, bool) {
	if d.launchBlocksPickup(ticketID) {
		return nil, false
	}
	if !explicit && !*d.config().AutoPickUp {
		return nil, false
	}
	ts, ok := d.tickets[ticketID]
	if !ok {
		return nil, false
	}

	if d.checkTransferAdmissionLocked(ticketID) != nil || !d.pickupEligible(ts.ticket) || ticket.CheckBoardControl(expandTilde(d.config().TicketsDir)) != nil {
		return nil, false
	}

	// A dependency can be added, or a resolved one reopened, after the enqueue.
	// The queue guard cannot see that, so readiness is checked again here, where
	// the agent is about to be spawned.
	if blockers := d.blockersLocked(ts.ticket); len(blockers) > 0 && (!explicit || !d.pickupDependenciesResolvedLocked(ts.ticket)) {
		log.Info("pickup skipped: blocked by dependencies", "blockers", strings.Join(blockers, ", "))
		return nil, false
	}

	// A Plannotator session open on this ticket owns it. A stage run would edit
	// the file under the reviewer, and the annotations they then submit would be
	// refused because the ticket is running, leaving the notes unapplied.
	// releasePlannotator offers the ticket again once the session closes.
	if _, annotating := d.plannotator[ticketID]; annotating {
		d.deferPlannotatorPickupLocked(ticketID, explicit)
		log.Info("pickup deferred: a plannotator session is open for this ticket")
		return nil, false
	}
	delete(d.plannotatorDeferred, ticketID)

	return ts, true
}

// requeueRunningDelay is how long a pop waits before offering back a ticket
// whose previous run has not finished shutting down.
const requeueRunningDelay = time.Second

// requeueAfter puts a ticket back in the queue once delay has passed, unless the
// daemon is stopping.
func (d *Daemon) requeueAfter(ctx context.Context, ticketID string, delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if ts, ok := d.tickets[ticketID]; ok && ts.ticket.Status == ticket.StatusTodo && ctx.Err() == nil {
		d.enqueueLocked(ts.ticket, pickupExplicit(ctx))
	}
}

func (d *Daemon) runTicket(ctx context.Context, ticketID string) {
	if _, ok := ctx.Value(ordinaryReservationKey{}).(*atomic.Bool); !ok {
		ctx = context.WithValue(ctx, ordinaryReservationKey{}, new(atomic.Bool))
	}
	log := d.ticketLog(ticketID)
	cfg := d.config()

	d.mu.Lock()
	if _, isRunning := d.running[ticketID]; isRunning {
		// Ticket is still running (e.g. shutting down after pause/skip).
		// Re-enqueue it to be picked up later and release the semaphore slot
		// immediately so other tickets can proceed.
		//
		// After a wait, not at once: the pop that lands here holds no slot by the
		// time it returns, so an immediate re-enqueue is popped again straight
		// away and the pair spins on one core for as long as the run lasts.
		d.mu.Unlock()
		go d.requeueAfter(ctx, ticketID, requeueRunningDelay)
		return
	}

	d.mu.Unlock()
	if delay := d.disk.launchDelay(cfg, log); delay > 0 {
		d.background.Go(func() { d.requeueAfter(ctx, ticketID, delay) })
		return
	}
	taskCtx, taskCancel, t, filePath, branchKey, err := d.claimExecution(ctx, cfg, ticketID, log)
	if errors.Is(err, errWorkflowControlOnly) {
		log.Info("picked up without a runner")
		return
	}
	if err != nil {
		log.Info("pickup refused", "err", err)
		return
	}
	defer d.finishOrdinaryRun(taskCtx, taskCancel, ticketID, branchKey, filePath, log)
	defer d.pauseChangedExecution(ctx, taskCtx, ticketID, filePath)
	branch := ticketBranch(cfg, t)
	if !d.prepareExecution(taskCtx, t, filePath) {
		return
	}

	// A pending annotation owns the pickup, whether or not the ticket has a
	// pipeline: the run rewrites the ticket and hands the status back, so no stage
	// runs and no pipeline action is evaluated.
	if t.AnnotationReturnStatus != "" {
		d.runAnnotationRun(ctx, taskCtx, cfg, log, ticketID, t, filePath)
		return
	}

	if !t.IsAgentEpic() && t.Pipeline == "" && t.Stage == config.ReworkStageName {
		if !cfg.ReworkIsBuiltin {
			d.pauseExecution(taskCtx, t, filePath, "standalone review requires the built-in rework stage")
			return
		}
		d.runReworkStage(ctx, taskCtx, cfg, log, ticketID, t, filePath)
		return
	}
	if t.IsAgentEpic() || t.Pipeline == "" {
		d.runSimpleTicket(ctx, taskCtx, cfg, log, ticketID, t, filePath)
		return
	}
	if definition, exists := cfg.Pipelines[t.Pipeline]; exists && definition.IsGraph() {
		d.runGraphTicket(ctx, taskCtx, cfg, log, t, filePath)
		return
	}

	definition := cfg.Pipelines[t.Pipeline]
	stageName, builtinRework, err := legacyPickupStage(cfg, t, definition.Legacy)
	if err != nil {
		log.Error("resolve pipeline", "err", err)
		d.pauseExecution(taskCtx, t, filePath, err.Error())
		return
	}
	if builtinRework {
		d.runReworkStage(ctx, taskCtx, cfg, log, ticketID, t, filePath)
		return
	}

	log.Info("picked up", "pipeline", t.Pipeline, "stage", t.Stage)
	d.broadcastTicketUpdateLocking(ticketID)

	// Check if we were paused/cancelled between pickup and now.
	if err := taskCtx.Err(); err != nil {
		log.Info("cancelled before worktree creation")
		return
	}

	resolved, err := definition.Resolve(stageName, t.Agent)
	if err != nil {
		d.pauseExecution(taskCtx, t, filePath, err.Error())
		return
	}
	agentName := resolved.Agent
	agentCfg, agentOK := cfg.Agents[agentName]
	if !agentOK {
		log.Error("unknown agent", "agent", agentName)
		d.pauseExecution(taskCtx, t, filePath, fmt.Sprintf("unknown agent %q", agentName))
		return
	}
	stageCfg := cfg.Stages[stageName]

	repoPath, wtPath, prepOK := d.prepareWorktreeForAgent(taskCtx, prepareWorktreeParams{
		cfg:        cfg,
		log:        log,
		t:          t,
		filePath:   filePath,
		ticketID:   ticketID,
		stageName:  stageName,
		agentName:  agentName,
		branch:     branch,
		isPipeline: true,
	})
	if !prepOK {
		return
	}

	rendered, err := d.renderTicketPrompt(cfg, stageCfg.Prompt, t, filePath, wtPath)
	if err != nil {
		log.Error("render prompt failed", "stage", stageName, "err", err)
		d.pauseExecution(taskCtx, t, filePath, "render prompt failed: "+err.Error())
		return
	}
	if rendered != "" {
		rendered += buildOperationalAppendix(t.ID, filePath, wtPath, true, checkpointKind(agentCfg))
	}

	log.Info("spawning agent", "agent", agentName, "stage", stageName, "binary", agentCfg.Binary)

	runIndex := stageRunIndex(t, stageName)
	run, spawnOK := d.spawnAgentRun(taskCtx, t, spawnAgentParams{
		cfg:          cfg,
		ctx:          ctx,
		log:          log,
		ticketID:     ticketID,
		filePath:     filePath,
		agentName:    agentName,
		pipelineName: t.Pipeline,
		stageName:    stageName,
		run:          runIndex,
		wtPath:       wtPath,
		repoPath:     repoPath,
		branch:       branch,
		rendered:     rendered,
		agentCfg:     agentCfg,
		stageCfg:     stageCfg,
		isPipeline:   true,
		finalOutcome: resolved.FinalOutcome,
	})
	defer cleanupReviewStage(log, run.ReviewStage)
	if !spawnOK {
		return
	}

	d.handleAgentExit(ctx, taskCtx, handleExitParams{
		cfg:          cfg,
		agentName:    agentName,
		log:          log,
		ticketID:     ticketID,
		filePath:     filePath,
		stageName:    stageName,
		run:          runIndex,
		result:       run.Result,
		runData:      run,
		finalMessage: run.FinalMessage,
		model:        run.Model,
		effort:       run.Effort,
		sessionKind:  run.SessionKind,
		sessionRef:   run.SessionRef,
		pipelineCfg:  definition.Legacy,
		finalOutcome: resolved.FinalOutcome,
		repoPath:     repoPath,
		wtPath:       wtPath,
		branch:       branch,
	})
}

// simpleStageName keys the log, the session and the history rows of a ticket
// that runs without a pipeline. It is not a configured stage, so nothing reads
// a prompt or a timeout under this name.
const simpleStageName = "default"

func simpleTicketAgent(cfg *config.Config, t *ticket.Ticket) string {
	if t.Agent != "" {
		return t.Agent
	}
	return cfg.DefaultAgent
}

func (d *Daemon) runSimpleTicket(ctx, taskCtx context.Context, cfg *config.Config, log *slog.Logger, ticketID string, t *ticket.Ticket, filePath string) {
	agentName := simpleTicketAgent(cfg, t)
	agentCfg, ok := cfg.Agents[agentName]
	if !ok {
		log.Error("unknown agent", "agent", agentName)
		d.pauseExecution(taskCtx, t, filePath, fmt.Sprintf("unknown agent %q", agentName))
		return
	}

	log.Info("picked up (simple)", "agent", agentName)

	// Check if we were paused/cancelled between pickup and now.
	if err := taskCtx.Err(); err != nil {
		log.Info("cancelled before worktree creation")
		return
	}

	branch := ticketBranch(cfg, t)
	repoPath, wtPath, prepOK := d.prepareWorktreeForAgent(taskCtx, prepareWorktreeParams{
		cfg:       cfg,
		log:       log,
		t:         t,
		filePath:  filePath,
		ticketID:  ticketID,
		stageName: simpleStageName,
		agentName: agentName,
		branch:    branch,
	})
	if !prepOK {
		return
	}

	rendered, err := d.renderTicketPrompt(cfg, defaultPromptTemplate, t, filePath, wtPath)
	if err != nil {
		log.Error("render prompt failed", "err", err)
		d.pauseExecution(taskCtx, t, filePath, "render prompt failed: "+err.Error())
		return
	}
	if rendered != "" {
		rendered += buildOperationalAppendix(t.ID, filePath, wtPath, false, checkpointKind(agentCfg))
	}

	feedback, err := epicFeedback(cfg, t)
	if err != nil {
		d.pauseExecution(taskCtx, t, filePath, err.Error())
		return
	}
	rendered += feedback
	log.Info("spawning agent", "agent", agentName, "binary", agentCfg.Binary)

	runIndex := stageRunIndex(t, simpleStageName)
	var turn *supervisorTurn
	if t.IsAgentEpic() {
		turn = &supervisorTurn{children: make(map[string]string)}
		defer d.revokeSupervisorTools(ticketID)
	}
	run, spawnOK := d.spawnAgentRun(taskCtx, t, spawnAgentParams{
		cfg:            cfg,
		ctx:            ctx,
		log:            log,
		ticketID:       ticketID,
		filePath:       filePath,
		agentName:      agentName,
		stageName:      simpleStageName,
		run:            runIndex,
		wtPath:         wtPath,
		repoPath:       repoPath,
		branch:         branch,
		rendered:       rendered,
		agentCfg:       agentCfg,
		stageCfg:       config.Stage{},
		isPipeline:     false,
		supervisorTurn: turn,
	})
	defer cleanupReviewStage(log, run.ReviewStage)
	if !spawnOK {
		return
	}
	result := run.Result
	defer d.recordStoppedInvocation(ctx, taskCtx, filePath, agentName, simpleStageName, runIndex, run)

	guard := exitGuardParams{log: log, ticketID: ticketID, filePath: filePath,
		execution: run.Execution, claim: executionFrom(taskCtx), snapshot: t}
	if d.runInterrupted(ctx, taskCtx, guard) {
		return
	}

	// Checked before the hooks for what it rules out, not for the ticket it
	// returns: hooks that write the worktree must not run for an exit this
	// instance may not act on.
	if _, ok := d.readTicketForExit(guard); !ok {
		return
	}

	if err := d.beginFinalization(cfg, run.Execution, run); err != nil {
		log.Error("persist finalization marker", "err", err)
		return
	}
	// A ticket without a pipeline runs one stage under simpleStageName, so it
	// fires the post-run event too. spawnAgentRun already fired the pre-run one.
	hookErr := d.runHooks(taskCtx, cfg, log, hook.Context{
		Event:      config.HookStageEnd,
		TicketID:   ticketID,
		TicketFile: filePath,
		Worktree:   wtPath,
		RepoPath:   repoPath,
		Branch:     branch,
		Stage:      simpleStageName,
		Agent:      agentName,
		ExitCode:   &result.ExitCode,
		RunOutcome: run.Outcome,
	})
	if taskCtx.Err() != nil {
		log.Info("interrupted during stage_end hooks")
		return
	}

	var completionErr error
	var plan supervisorExit
	supervisor := run.Execution != nil && run.Execution.Invocation.Version == session.SupervisorResultVersion
	switch {
	case supervisor:
		plan = d.planSupervisorExit(ticketID, wtPath, branch, run, hookErr, turn)
	case t.IsAgentEpic() && result.ExitCode == 0 && hookErr == nil:
		completionErr = d.epicCompletionError(ticketID)
	}

	// Hooks and fresh child reads can outlast a user's pause request.
	t2, guardOK := d.readTicketForExit(guard)
	if !guardOK {
		return
	}

	finish := func(current *ticket.Ticket) {
		d.recordValidatedRun(ctx, simpleStageName, agentName, current.Pipeline, run)
		if current.Status == ticket.StatusDone {
			if !current.IsAgentEpic() {
				d.removeWorktreeAt(log, current, repoPath, wtPath)
			}
		}
	}
	run.Review = d.collectLegacyReview(cfg, t2, wtPath, run, simpleStageName, runIndex, errors.Join(hookErr, completionErr))
	// A history row already emits the stage completion event.
	if !run.recordsHistory(t2, simpleStageName) {
		taskCtx = withSimpleStageExit(taskCtx, t, run, runIndex, hookErr)
	}
	saved, err := d.patchAgentExit(taskCtx, cfg, t2, filePath, &run, func(current *ticket.Ticket) error {
		if supervisor {
			if err := applySupervisorExit(current, &run, hookErr, plan); err != nil {
				return err
			}
		} else {
			applySimpleExit(current, run, hookErr, completionErr)
			if run.Outcome == "complete" && current.Status == ticket.StatusPaused {
				run.Outcome, run.OutcomeReason = "failed", current.LastError
			}
		}
		appendRunHistory(current, run, agentName, simpleStageName, runIndex)
		return nil
	}, finish)
	if err != nil {
		log.Error("write failed", "phase", "exit", "err", err)
		return
	}
	if run.Execution != nil {
		d.completeFinalization(run.Execution, saved)
	} else {
		finish(saved)
	}
	if supervisor {
		d.broadcastTicketUpdateLocking(ticketID)
	}
}

// An identity edit invalidates the exit result, not the local claim. Once the
// old execution has stopped, park the edited ticket rather than replaying it.
func (d *Daemon) pauseChangedExecution(root, task context.Context, id, path string) {
	claim := executionFrom(task)
	if claim == nil || root.Err() != nil || ordinaryReservationRetained(task) {
		return
	}
	if current, err := ticket.ParseFile(path); err != nil || !current.IsRunning() {
		return
	}
	var saved bool
	err := d.withTicketMutationScope(root, notify.OriginDaemon, func(repo app.MutationRepository) error {
		if d.executions[id] != claim || d.launchBlocksRecovery(id) {
			return nil
		}
		st, err := repo.Get(id)
		if errors.Is(err, app.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		t := st.Ticket
		actual, expected := executionOf(t), claim.expected
		// The workflow journal owns recovery for graph invocations.
		if t.GraphState != nil || expected.workflow != "" {
			return nil
		}
		if st.FilePath != path || t.HasOwnershipMetadata() || t.IsPassiveEpic() || actual == expected ||
			actual.status != expected.status || actual.runningStatus != expected.runningStatus ||
			actual.owner != d.instanceName || actual.started != expected.started || actual.invocation != expected.invocation {
			return nil
		}
		if err := t.SetField("status", string(ticket.StatusPaused)); err != nil {
			return err
		}
		if err := t.SetField("last_error", "ticket execution changed while running; inspect the edited ticket before retrying"); err != nil {
			return err
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		saved = true
		return nil
	})
	if err != nil && root.Err() == nil {
		d.ticketLog(id).Error("park changed execution", "err", err)
	}
	if saved {
		d.broadcastTicketUpdateLocking(id)
	}
}

func (d *Daemon) runInterrupted(root, task context.Context, p exitGuardParams) bool {
	if task.Err() == nil {
		return false
	}
	if root.Err() != nil {
		p.log.Warn("interrupted by shutdown")
		return true
	}
	d.mu.Lock()
	ts := d.tickets[p.ticketID]
	switch {
	case ts == nil:
		p.log.Info("interrupted by ticket removal")
	case ts.ticket.Status == ticket.StatusCancelled:
		p.log.Info("interrupted by ticket cancellation")
	case d.claimedElsewhere(ts.ticket):
		p.log.Info("interrupted by another instance", "claimed_by", ts.ticket.ClaimedBy)
	default:
		p.log.Info("ticket execution interrupted", "status", ts.ticket.Status)
	}
	d.mu.Unlock()
	return true
}

// exitGuardParams identifies the execution whose result the daemon wants to apply.
type exitGuardParams struct {
	log       *slog.Logger
	ticketID  string
	filePath  string
	execution *executionRecord
	claim     *executionClaim
	snapshot  *ticket.Ticket
}

// readTicketForExit re-reads the ticket after an agent has exited and reports
// whether this instance may still act on that exit. It is called again after
// the stage_end hooks, because those run for as long as their timeout allows:
// a user or another instance can move in that window, and a hook holding
// KONTORA_TICKET_FILE can rewrite the file the daemon is about to write back.
func (d *Daemon) readTicketForExit(p exitGuardParams) (*ticket.Ticket, bool) {
	t2, err := readTicketWithID(p.filePath, p.ticketID)
	if err != nil {
		p.log.Error("re-read failed after agent exit", "err", err)
		return nil, false
	}

	if p.execution != nil && t2.InvocationID != p.execution.Invocation.ID {
		p.log.Info("discarding exit result: invocation replaced")
		return nil, false
	}
	// If user changed status while running, respect that.
	if !t2.IsRunning() && d.isUserOverride(t2.Status) {
		p.log.Info("user override during execution", "status", t2.Status)
		// Leave the cached status for the watcher. It needs the old status to
		// tell an external terminal transition from an edit to a closed ticket.
		return nil, false
	}

	// If another instance claimed the ticket while we ran (its claim arrived
	// through sync), discard our result: write nothing and keep the worktree,
	// which may hold unpushed commits.
	if d.claimedElsewhere(t2) {
		p.log.Info("discarding exit result: claimed by another instance", "claimed_by", t2.ClaimedBy)
		d.mu.Lock()
		d.installTicketLocked(p.ticketID, newTicketState(t2, p.filePath))
		d.mu.Unlock()
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if t2.HasOwnershipMetadata() || !t2.IsRunning() {
		return nil, false
	}
	if p.claim != nil {
		if d.executions[p.ticketID] != p.claim || executionOf(t2) != p.claim.expected {
			return nil, false
		}
	} else if p.snapshot != nil && executionOf(t2) != executionOf(p.snapshot) {
		return nil, false
	}
	if p.execution != nil && !executionMatches(t2, p.execution) {
		p.log.Info("discarding exit result: invocation or lifecycle changed")
		return nil, false
	}
	return t2, true
}

type handleExitParams struct {
	// cfg is the caller's config snapshot and agentName the agent it resolved
	// from it, both handed on to the final summary pass.
	cfg          *config.Config
	agentName    string
	log          *slog.Logger
	ticketID     string
	filePath     string
	stageName    string
	run          int
	result       process.Result
	runData      agentRun
	finalMessage string
	// model and effort are what the run passed the agent, and sessionKind and
	// sessionRef locate the session JSONL it wrote. All four are recorded on
	// its history entry.
	model        string
	effort       string
	sessionKind  string
	sessionRef   string
	pipelineCfg  config.Pipeline
	finalOutcome bool
	repoPath     string
	wtPath       string
	branch       string
}

func (d *Daemon) handleAgentExit(ctx, taskCtx context.Context, p handleExitParams) {
	defer d.recordStoppedInvocation(ctx, taskCtx, p.filePath, p.agentName, p.stageName, p.run, p.runData)
	guard := exitGuardParams{
		log: p.log.With("stage", p.stageName), ticketID: p.ticketID, filePath: p.filePath,
		execution: p.runData.Execution, claim: executionFrom(taskCtx),
	}
	// An interrupted run is not a pipeline failure.
	if d.runInterrupted(ctx, taskCtx, guard) {
		return
	}

	// Checked before the hooks for what it rules out, not for the ticket it
	// returns: an exit the guards discard is not this stage's outcome to act on,
	// and hooks that write the worktree must not run for it.
	if _, ok := d.readTicketForExit(guard); !ok {
		return
	}

	if err := d.beginFinalization(p.cfg, p.runData.Execution, p.runData); err != nil {
		p.log.Error("persist finalization marker", "err", err)
		return
	}
	// stage_end runs before the exit is evaluated, so a hook still sees the
	// worktree as the agent left it. It runs after the guards above, because an
	// exit those discard is not this stage's outcome to act on. Its failure
	// cannot change what the pipeline decides; it is applied after the action.
	hookErr := d.runHooks(taskCtx, p.cfg, p.log, hook.Context{
		Event:      config.HookStageEnd,
		TicketID:   p.ticketID,
		TicketFile: p.filePath,
		Worktree:   p.wtPath,
		RepoPath:   p.repoPath,
		Branch:     p.branch,
		Stage:      p.stageName,
		Agent:      p.agentName,
		ExitCode:   &p.result.ExitCode,
		RunOutcome: p.runData.Outcome,
	})
	if taskCtx.Err() != nil {
		p.log.Info("interrupted during stage_end hooks", "stage", p.stageName)
		return
	}

	// The hooks can take as long as their timeout allows, and one of them can
	// write the ticket itself through KONTORA_TICKET_FILE, so the read the
	// pipeline evaluates is taken after them.
	t2, guardOK := d.readTicketForExit(guard)
	if !guardOK {
		return
	}

	p.runData.Review = d.collectLegacyReview(p.cfg, t2, p.wtPath, p.runData, p.stageName, p.run, hookErr)
	var exitAction pipeline.Action
	hookPaused := hookErr != nil
	finish := func(current *ticket.Ticket) {
		d.metrics.Transition(ctx, p.stageName, exitAction.Kind.String())
		d.recordValidatedRun(ctx, p.stageName, p.agentName, current.Pipeline, p.runData)
		d.finishAgentExit(ctx, current, p, exitAction.Kind, hookPaused)
	}
	saved, err := d.patchAgentExit(taskCtx, p.cfg, t2, p.filePath, &p.runData, func(current *ticket.Ticket) error {
		var err error
		exitAction, err = evaluateAgentExit(current, &p, hookErr)
		if err != nil {
			return fmt.Errorf("evaluate exit failed: %w", err)
		}

		summary := runSummary(current.Summary, p.finalMessage)
		if exitAction.History != nil {
			// The agent that actually ran, together with the settings resolved for
			// it. The engine names the pipeline step's agent, which the ticket's own
			// agent field overrides at spawn. Reading the name back off the ticket
			// here instead would let a stage_end hook that rewrites that field leave
			// a row naming one agent beside another's model and effort.
			if p.agentName != "" {
				exitAction.History.Agent = p.agentName
			}
			exitAction.History.Summary = summary
			exitAction.History.Run = p.run
			exitAction.History.Model = p.model
			exitAction.History.Effort = p.effort
			exitAction.History.SessionKind = p.sessionKind
			exitAction.History.SessionRef = p.sessionRef
			exitAction.History.RawLogID = p.runData.RawLogID
			exitAction.History.Review = p.runData.Review
		}

		nextStage := fieldValue(exitAction.Fields, "stage")
		switch exitAction.Kind {
		case pipeline.ActionAdvance:
			p.log.Info("advancing", "from", p.stageName, "to", nextStage)
		case pipeline.ActionComplete:
			p.log.Info("completed", "branch", current.Branch)
		case pipeline.ActionRetry:
			p.log.Info("retrying", "stage", p.stageName, "attempt", fieldValue(exitAction.Fields, "attempt"))
		case pipeline.ActionBack:
			p.log.Info("going back", "from", p.stageName, "to", nextStage)
		case pipeline.ActionPause:
			p.log.Warn("paused", "stage", p.stageName, "exit_code", p.result.ExitCode)
		case pipeline.ActionPark:
			p.log.Info("parked", "stage", p.stageName, "status", fieldValue(exitAction.Fields, "status"), "exit_code", p.result.ExitCode)
		case pipeline.ActionSpawn:
			p.log.Warn("unexpected spawn action after exit", "stage", p.stageName)
		}

		if err := d.applyAction(current, exitAction); err != nil {
			return fmt.Errorf("apply action failed: %w", err)
		}
		setAgentExitError(current, p, exitAction, hookPaused)
		_ = current.SetField("summary", summary)
		if hookPaused {
			recordStageEndHookFailure(current, hookErr)
		} else if p.finalOutcome && legacyTerminalSuccess(exitAction.Kind, p.runData) {
			return writeFinalOutcome(current, summary, p.runData)
		}
		return nil
	}, finish)
	if err != nil {
		p.log.Error("write failed", "phase", "exit", "err", err)
		return
	}
	if p.runData.Execution != nil {
		d.completeFinalization(p.runData.Execution, saved)
	} else {
		finish(saved)
	}
}

// recordStageEndHookFailure stops a ticket whose stage_end hook failed under a
// pause policy. What the pipeline decided is left alone: the action's fields
// are already applied, and last_error keeps the pipeline's own reason, taking
// the hook's message only when the pipeline recorded none.
//
// completed_at is the exception. A completing action stamps it, and a paused
// ticket carrying the time it finished is a state no other path can produce —
// the run is not over, and no final summary was written for it either.
func recordStageEndHookFailure(t *ticket.Ticket, hookErr error) {
	_ = t.SetField("status", string(ticket.StatusPaused))
	if t.CompletedAt != nil {
		_ = t.SetField("completed_at", nil)
	}
	appendSystemNote(t, hookErr.Error())
	if t.LastError == "" {
		_ = t.SetField("last_error", hookErr.Error())
	}
}

// finishAgentExit runs everything that follows the exit write: worktree
// cleanup, the cached state, re-queueing, and the final
// summary pass. hookPaused suppresses the steps that would carry onwards a
// ticket a stage_end hook stopped — a re-enqueued advance would undo the pause
// on the next tick.
func (d *Daemon) finishAgentExit(ctx context.Context, t *ticket.Ticket, p handleExitParams, kind pipeline.ActionKind, hookPaused bool) {
	// Clean up worktree on terminal states.
	if kind == pipeline.ActionComplete && !hookPaused {
		d.removeWorktreeAt(p.log, t, p.repoPath, p.wtPath)
	}

	d.mu.Lock()
	current, err := readTicketWithID(p.filePath, p.ticketID)
	if err != nil {
		d.mu.Unlock()
		return
	}
	if current.Status != t.Status || current.Stage != t.Stage || current.Attempt != t.Attempt ||
		current.Pipeline != t.Pipeline || current.ClaimedBy != t.ClaimedBy ||
		current.Branch != t.Branch || current.Path != t.Path ||
		!reflect.DeepEqual(current.History, t.History) || current.HasOwnershipMetadata() {
		d.mu.Unlock()
		return
	}
	// Notes and summaries do not change the completed execution's identity.
	t = current
	d.setTicketState(p.ticketID, t, p.filePath)

	// Re-enqueue if advance/retry/back.
	if !hookPaused {
		switch kind { //nolint:exhaustive
		case pipeline.ActionAdvance, pipeline.ActionRetry, pipeline.ActionBack:
			d.enqueue(t)
		}
	}
	d.broadcastTicketUpdate(p.ticketID)
	d.mu.Unlock()

	if !hookPaused && legacyTerminalSuccess(kind, p.runData) {
		d.startFinalSummary(ctx, t, p)
	}
}

// startFinalSummary runs after a successful terminal exit. It uses the daemon's
// context so it holds neither the ticket's concurrency slot nor its running entry.
func (d *Daemon) startFinalSummary(ctx context.Context, t *ticket.Ticket, p handleExitParams) {
	if t.FinalSummary != "" ||
		t.HasOwnershipMetadata() || ticket.CheckBoardControl(expandTilde(d.config().TicketsDir)) != nil {
		return
	}
	params := finalSummaryParams{
		log:       p.log,
		cfg:       p.cfg,
		ticketID:  p.ticketID,
		filePath:  p.filePath,
		agentName: p.agentName,
		dir:       p.repoPath,
		tkt:       finalSummaryTicket{Title: t.Title(), Body: t.Body},
		runs:      eligibleFinalSummaryRuns(t),
		status:    t.Status,
		expected:  t.Clone(),
	}
	done := d.telegramReviews.summaryStarted(p.ticketID)
	d.background.Go(func() {
		defer done()
		d.runFinalSummary(ctx, params)
	})
}

type prepareWorktreeParams struct {
	// cfg is the caller's config snapshot, so the worktree_created hooks a
	// pickup runs come from the same config version as its stage and agent.
	cfg       *config.Config
	log       *slog.Logger
	t         *ticket.Ticket
	filePath  string
	ticketID  string
	stageName string
	// agentName is the agent the caller resolved for this stage. It only
	// reaches the hook environment; the worktree itself does not depend on it.
	agentName string
	// branch is passed in rather than recomputed: runTicket already reserved it
	// in runningBranches, and branch_prefix reloads live, so a second
	// ticketBranch call could return a different name from the one under guard.
	branch       string
	isPipeline   bool
	existingOnly bool
}

func (d *Daemon) prepareLaunchWorktree(taskCtx context.Context, p prepareWorktreeParams) (repoPath, wtPath string, ok bool) {
	if !d.executionCurrent(taskCtx, p.t, p.filePath) {
		return "", "", false
	}
	if err := d.verifyTicketFiles(p.cfg, p.t); err != nil {
		p.log.Error("attached file check failed", "err", err)
		d.pauseExecution(taskCtx, p.t, p.filePath, "attached file check failed: "+err.Error())
		return "", "", false
	}
	if err := recheckPullRequestReferences(taskCtx, p.cfg, p.t); err != nil {
		p.log.Error("pull request reference check failed", "err", err)
		d.pauseExecution(taskCtx, p.t, p.filePath, err.Error())
		return "", "", false
	}
	repoPath, wtPath, created, taken, err := d.createLaunchWorktree(taskCtx, p.cfg, p.t, p.branch, p.existingOnly)
	if err != nil {
		p.log.Error("create worktree failed", "path", repoPath, "err", err)
		d.pauseExecution(taskCtx, p.t, p.filePath, "create worktree failed: "+err.Error())
		return "", "", false
	}
	switch {
	case taken != nil:
		p.log.Info("worktree taken over", "path", wtPath, "branch", p.branch, "from_ticket", taken.source, "from", taken.from)
		d.noteCheckoutHandover(taskCtx, p, taken, wtPath)
	case !created:
		p.log.Info("reusing existing worktree for branch", "path", wtPath, "branch", p.branch)
	default:
		p.log.Info("worktree created", "path", wtPath, "branch", p.branch)
	}
	if p.t.HasCheckoutInput() && !d.executionCurrent(taskCtx, p.t, p.filePath) {
		return "", "", false
	}
	if !d.runWorktreeCreatedHooks(taskCtx, p.cfg, p.log, p.t, p.filePath, hook.Context{
		TicketID:   p.ticketID,
		TicketFile: p.filePath,
		Worktree:   wtPath,
		RepoPath:   repoPath,
		Branch:     p.branch,
		Stage:      p.stageName,
		Agent:      p.agentName,
	}, created) {
		return "", "", false
	}
	return repoPath, wtPath, true
}

func (d *Daemon) prepareWorktreeForAgent(taskCtx context.Context, p prepareWorktreeParams) (repoPath, wtPath string, ok bool) {
	repoPath, wtPath, ok = d.prepareLaunchWorktree(taskCtx, p)
	if !ok {
		return "", "", false
	}

	// Creating the worktree and running its hooks take long enough for a pause
	// or a cancel to land, and p.t is the node read at pickup: writing it back
	// now would put in_progress over the status the user just set, and notify
	// them of a transition nobody made.
	if err := taskCtx.Err(); err != nil {
		p.log.Info("cancelled before the spawn fields were written")
		return "", "", false
	}
	saved, err := d.patchExecution(taskCtx, p.t, p.filePath, func(fresh *ticket.Ticket) error {
		logPath := d.stageLogPath(p.ticketID, p.stageName)
		if fresh.GraphState != nil {
			logPath = graphLogPath(p.cfg, fresh)
		}
		_ = fresh.SetField("last_log", logPath)
		clearExecutionSummaries(fresh, p.t, p.isPipeline)
		return nil
	})
	if err != nil {
		p.log.Error("write failed", "phase", "spawn_fields", "err", err)
		return "", "", false
	}
	*p.t = *saved
	return repoPath, wtPath, true
}

type spawnAgentParams struct {
	// cfg is the caller's config snapshot. It is threaded through rather than
	// re-read so the environment and log paths a stage runs with come from the
	// same config version as its agent and stage definitions.
	cfg *config.Config
	// ctx is the daemon's context, not the ticket's. A live ctx when the runner
	// returns means the daemon is still up, so the run ended for a reason of its
	// own and its resume record must go.
	ctx      context.Context
	log      *slog.Logger
	ticketID string
	filePath string
	// agentName is the configured name of agentCfg, and pipelineName the one on
	// the ticket. The agent config alone does not carry either: the resolved
	// agent name lives at the call site. Together they label this run's metrics,
	// and the stage's model is keyed by the agent name, so a map can name one
	// agent among several of the same kind.
	agentName    string
	pipelineName string
	stageName    string
	// run keys this run's structured activity sidecar. It must match the Run
	// stamped on the history entry the same run produces.
	run    int
	wtPath string
	// repoPath and branch describe the worktree wtPath was cut for. They reach
	// the stage hooks only, and an annotation run, which runs no stage hooks,
	// leaves them empty.
	repoPath     string
	branch       string
	rendered     string
	agentCfg     config.Agent
	stageCfg     config.Stage
	isPipeline   bool
	finalOutcome bool
	// annotation marks the run a submitted set of Plannotator annotations
	// schedules. Such a run continues the session the stage's last run left behind
	// rather than a crash-recovery record.
	annotation          bool
	supervisionID       string
	supervisionResolved bool
	// supervisorTurn is set for an activated epic's turn; the prompt builder fills it.
	supervisorTurn   *supervisorTurn
	graphState       *ticket.GraphState
	inputFingerprint string
	boundExecution   *executionRecord
}

// sessionStage keys the agent session storage this run uses. An annotation run
// that opens a new conversation stores it apart from the stage's, so that a stage
// recovering from a daemon death cannot resolve to the ticket-rewriting session:
// a pi session file is picked by mtime within the directory. One that continues
// the stage's session appends to the stage's own file, so it reads its log from
// where that file is.
// It takes the record rather than a bool because both wrong answers fail
// silently: a fresh run pointed at the stage's directory is the collision this
// split exists to prevent, and a resumed run pointed at its own leaves the live
// activity view empty.
func (p spawnAgentParams) sessionStage(rec *resumeRecord) string {
	if p.graphState != nil {
		return fmt.Sprintf("%s-%s-visit-%d", p.stageName, p.graphState.ExecutionID, p.graphState.Visit)
	}
	if p.annotation && rec == nil {
		return p.stageName + "-annotation"
	}
	return p.stageName
}

// agentRun is the outcome of one agent invocation: the process result and the
// agent's final assistant message from its session JSONL ("" when no session
// file was written).
type agentRun struct {
	Result       process.Result
	FinalMessage string
	ReviewStage  string // Optional submission path owned by this launch, not persisted.
	Review       *ticket.ReviewEvidence
	reviewOwner  string // Primary board and ticket generation at physical launch.
	// Resumed reports that the invocation continued a recorded session instead
	// of opening a new conversation.
	Resumed bool
	// Model and Effort are what the invocation passed the agent, after the
	// agent's own defaults. Empty means no flag was passed.
	Model  string
	Effort string
	// SessionKind and SessionRef locate the session JSONL this invocation
	// wrote, in the form ticket history stores. Both are empty for an agent
	// that writes no session Kontora can point at.
	SessionKind     string
	SessionRef      string
	RawLogID        string
	Execution       *executionRecord
	Outcome         string
	OutcomeReason   string
	ResultSummary   string
	Outputs         *runoutput.Outputs
	Captures        []runoutput.Capture
	Reported        bool
	ReportedFailure bool
	ForcePause      bool
	Verdict         string
	ActionPort      string
	ActionData      json.RawMessage
	AcceptedResult  *ticket.PluginResult
	WaitRequest     *session.WaitRequest
	WaitState       *ticket.WorkflowWait
	PendingQuestion *waitingState
	NextStep        string
	// Supervisor is the validated version-4 report of an epic supervisor turn.
	Supervisor *session.Result
}

// agentAttempt is the outcome of one runAgentOnce call.
type agentAttempt struct {
	run agentRun
	// ok reports that the run produced a result the caller can act on.
	ok bool
	// started reports that the agent may have done work. False alone is not
	// evidence that the runner never started or has stopped the process.
	started bool
	// pauseReason, when set, is why the ticket must be paused. The caller
	// pauses, so a refused resume can fall back before the ticket is touched.
	pauseReason string
}

// spawnAgentRun runs the stage's agent and returns its outcome. When a record
// names a session the run may continue, it continues in that session. A resume
// refusal or startup failure with a confirmed stop can try once in a new
// session rather than pausing the ticket. On a spawn or runner failure the
// ticket is paused and ok=false is returned so the caller can return
// immediately.
func (d *Daemon) spawnAgentRun(taskCtx context.Context, t *ticket.Ticket, p spawnAgentParams) (agentRun, bool) {
	p.inputFingerprint = resumeInputFingerprint(t)
	if !d.executionCurrent(taskCtx, t, p.filePath) {
		return agentRun{}, false
	}
	epicID, scopeErr := d.invocationScope(t, p)
	if scopeErr != nil {
		d.pauseExecution(taskCtx, t, p.filePath, scopeErr.Error())
		return agentRun{}, false
	}
	p.supervisionID, p.supervisionResolved = epicID, true
	// One measurement per stage run, taken here rather than inside
	// runAgentOnce: a resume that fails during startup can invoke it twice,
	// and a hook there would report two runs for one.
	started := time.Now()
	var attempt agentAttempt
	defer func() {
		if attempt.run.Execution == nil {
			d.recordStageRun(taskCtx, p, attempt, time.Since(started))
		}
		if attempt.run.Execution == nil && t.IsAgentEpic() && !p.annotation && (attempt.started || !attempt.run.Result.StartedAt.IsZero() || attempt.run.SessionRef != "") && !ordinaryReservationRetained(taskCtx) && p.ctx.Err() == nil {
			d.recordEpicRun(taskCtx, t, p, attempt.run)
		}
	}()

	binaryPath, err := d.agentLookup(p.agentCfg.Binary)
	if err != nil {
		p.log.Error("agent binary lookup failed", "binary", p.agentCfg.Binary, "err", err)
		attempt.pauseReason = fmt.Sprintf("agent binary unavailable: %s", err)
		d.pauseExecution(taskCtx, t, p.filePath, attempt.pauseReason)
		return agentRun{}, false
	}

	// An annotation run goes through here but is not a stage: it rewrites the
	// ticket and does none of the stage's work.
	if !p.annotation {
		hookErr := d.runHooks(taskCtx, p.cfg, p.log, hook.Context{
			Event:      config.HookStageStart,
			TicketID:   p.ticketID,
			TicketFile: p.filePath,
			Worktree:   p.wtPath,
			RepoPath:   p.repoPath,
			Branch:     p.branch,
			Stage:      p.stageName,
			Agent:      p.agentName,
		})
		if hookErr != nil {
			if taskCtx.Err() == nil {
				attempt.pauseReason = hookErr.Error()
				d.pauseExecution(taskCtx, t, p.filePath, attempt.pauseReason)
			}
			return agentRun{}, false
		}
	}

	if rec := d.resumableRecord(p); rec != nil {
		attempt = d.runAgentOnce(taskCtx, t, p, binaryPath, rec)
		if !resumeCanStartFresh(taskCtx, attempt) {
			return d.finishAttempt(taskCtx, t, p, attempt)
		}
		// A confirmed startup refusal can fall back to a fresh launch. Being
		// quick does not by itself establish that the previous launch stopped.
		p.log.Warn("resume failed during startup; retrying with a fresh conversation", "stage", p.stageName)
		// An annotation run borrows the stage's completed record and must not
		// retire it.
		if !p.annotation {
			d.removeResumeRecord(p.cfg, p.ticketID, p.stageName)
		}
	}

	attempt = d.runAgentOnce(taskCtx, t, p, binaryPath, nil)
	return d.finishAttempt(taskCtx, t, p, attempt)
}

func resumeCanStartFresh(ctx context.Context, attempt agentAttempt) bool {
	return ctx.Err() == nil && !attempt.started && !attempt.run.Reported && !ordinaryReservationRetained(ctx) &&
		attempt.run.Result.Interruption == nil && launchStopConfirmed(attempt.run.Result.Termination)
}

// recordStageRun reports one finished stage run. An explicit failure remains
// a failure if shutdown cancels the context while the transition is saved.
//
// An annotation run comes through here under the stage's own name, so it is
// marked as one: the pipeline never evaluated that stage and it did none of the
// stage's work, and counting it as a run would mix a ticket rewrite into the
// stage's counts and durations.
func (d *Daemon) recordStageRun(taskCtx context.Context, p spawnAgentParams, attempt agentAttempt, elapsed time.Duration) {
	outcome := metrics.OutcomeFailure
	switch {
	case attempt.pauseReason != "" || attempt.run.Outcome == "failed":
	case taskCtx.Err() != nil:
		outcome = metrics.OutcomeCancelled
	case attempt.ok && attempt.run.Result.ExitCode == 0:
		outcome = metrics.OutcomeSuccess
	}
	d.metrics.StageRun(taskCtx, metrics.StageAttrs{
		Stage:      p.stageName,
		Agent:      p.agentName,
		Pipeline:   p.pipelineName,
		Outcome:    outcome,
		ExitCode:   attempt.run.Result.ExitCode,
		Annotation: p.annotation,
	}, elapsed)
}

// finishAttempt applies what an attempt decided. An attempt the caller cannot
// act on ends the stage here rather than at handleAgentExit, so it fires the
// stage_end hooks itself: the stage_start hooks have already run, and a pair
// left unmatched is exactly the case a teardown hook exists for.
func (d *Daemon) finishAttempt(taskCtx context.Context, t *ticket.Ticket, p spawnAgentParams, attempt agentAttempt) (agentRun, bool) {
	if ordinaryReservationRetained(taskCtx) {
		return attempt.run, false
	}
	if !attempt.ok {
		d.runStageEndHooksAfterFailure(taskCtx, p, attempt)
	}
	if attempt.pauseReason != "" {
		d.pauseExecution(taskCtx, t, p.filePath, attempt.pauseReason)
	}
	return attempt.run, attempt.ok
}

func resumePromptFailure(p spawnAgentParams, err error) agentAttempt {
	p.log.Error("render resume prompt failed", "stage", p.stageName, "err", err)
	attempt := agentAttempt{run: agentRun{Result: process.Result{Termination: process.TerminationNotStarted}}}
	if p.graphState != nil && (len(p.graphState.TicketFields) != 0 || errors.Is(err, prompt.ErrTicketField)) {
		attempt.pauseReason = "render resume prompt: " + err.Error()
	}
	return attempt
}

// runAgentOnce builds agent args, invokes the runner, materializes session logs,
// and logs exit info. A non-nil rec continues that record's session. The resume
// prompt replaces the stage prompt, except for an annotation run, whose
// annotations are the only instruction it has.
func (d *Daemon) runAgentOnce(taskCtx context.Context, t *ticket.Ticket, p spawnAgentParams, binaryPath string, rec *resumeRecord) agentAttempt {
	if !d.executionCurrent(taskCtx, t, p.filePath) {
		return agentAttempt{}
	}
	rendered := p.rendered
	if rec != nil {
		if !p.annotation {
			resumePrompt, err := d.buildResumePrompt(t, p)
			if err != nil {
				return resumePromptFailure(p, err)
			}
			rendered = resumePrompt
		}
		p.log.Info("resuming agent session", "stage", p.stageName, "agent", rec.Agent,
			"session_id", rec.SessionID, "annotation", p.annotation)
	}
	brief := stageBrief(p.cfg.SystemPrompt, p.ticketID, p.stageName)
	var piAppendPrompt string
	if p.boundExecution != nil {
		_, project, _ := p.cfg.ProjectFor(t.Path)
		rendered, brief, piAppendPrompt = graphAgentPrompts(p.agentCfg, rendered, brief, p.boundExecution.Invocation, project.ReviewEvidence)
	}
	rendered = withFinalOutcomeInstructions(rendered, p.finalOutcome)

	epicID, scopeErr := d.invocationScope(t, p)
	if scopeErr != nil {
		return agentAttempt{pauseReason: scopeErr.Error()}
	}
	rendered += supervisedInstructions(epicID, p.supervisorTurn != nil)
	rendered, promptErr := d.epicInvocationPrompt(t, p, rendered, rec != nil)
	if promptErr != nil {
		return agentAttempt{pauseReason: promptErr.Error()}
	}
	rendered += agentResultPrompt(p, epicID)

	model := p.stageCfg.Model.For(p.agentName, p.agentCfg)
	effort := p.stageCfg.Effort.For(p.agentName, p.agentCfg)
	// What the run is recorded as having used. The stage-resolved pair is what
	// buildAgentArgs takes; the effective pair is what actually reaches the CLI
	// once the agent's own defaults apply.
	effModel, effEffort := p.agentCfg.Effective(model, effort)
	// Only a Claude stage run is driven through phase boundaries: pi does its own
	// compaction from the extension, and an annotation run rewrites the ticket
	// rather than working through its phases.
	var ckpt checkpointSetup
	if !p.annotation && checkpointKind(p.agentCfg) == config.AgentKindClaude {
		ckpt = checkpointSetup{
			sidecar:   checkpointsPath(p.cfg, p.ticketID, p.stageName, p.run),
			threshold: p.agentCfg.CheckpointCompactionTokens,
			log:       p.log,
		}
	}
	channels := newClaudeHookChannels(p.agentCfg, ckpt.enabled())
	// Only a pi run publishes the marker, and only into the path this run's
	// poller watches. Every other agent passes an empty one and behaves as before.
	var waitFile string
	if p.agentCfg.IsPi() {
		waitFile = stageWaitPath(p.cfg, p.ticketID, p.stageName)
	}
	args, settingsFile, sessionID, err := buildAgentArgs(p.agentCfg, rendered, brief, channels.idle, channels.compact, model, effort, waitFile, rec, !p.annotation, piAppendPrompt)
	if err != nil {
		p.log.Error("build agent args failed", "err", err)
		return agentAttempt{pauseReason: "build agent args failed: " + err.Error()}
	}
	if settingsFile != "" {
		defer os.Remove(settingsFile)
	}

	defer d.watchAgentQuestion(p.ticketID, waitFile)()

	params := d.buildRunnerParams(p.cfg, p.agentCfg, p.stageCfg, binaryPath, args, p.wtPath, p.ticketID, p.agentName, p.stageName, p.sessionStage(rec), sessionID, channels, ckpt)
	// An annotation borrows the stage's completed record without overwriting
	// the conversation that an interrupted stage might still need to resume.
	wroteResume := false
	if kind := resumeAgentKind(p.agentCfg); kind != "" && !p.annotation {
		if d.journalRunner {
			params.OnWindowCreated = func(id tmux.WindowIdentity) error {
				wroteResume = d.recordLaunchedResume(p, kind, sessionID, id)
				return nil
			}
		} else {
			wroteResume = d.writeResumeRecord(p, kind, sessionID, "")
		}
	}
	execution, bindErr := d.bindAgentExecution(t, p, &params, epicID)
	if bindErr != nil {
		return agentAttempt{run: agentRun{Execution: execution}, pauseReason: "persist invocation: " + bindErr.Error()}
	}
	owner, reviewStage := prepareLaunchReview(p, t, params.Env)
	// A refused resume must release its directory before the fresh launch.
	defer func() { cleanupReviewStage(p.log, reviewStage) }()
	reportObserved := watchRunnerReport(&params)
	ckpt.attach(&params)
	scope := newRunScope(params, rec, p.annotation)
	capture, rawID := captureRunnerParams(p.log, p.cfg.LogsDir, p.ticketID, p.stageName, params, p.boundExecution != nil)
	// Confirmed stops clear live-run state even after errors or cancellation.
	// Uncertain termination retains the execution record.
	d.setLiveRun(p.ticketID, liveRun{stage: p.stageName, agent: p.agentName, run: p.run, params: capture,
		startedAt: scope.startedAt, rawPath: capture.LogFile})
	defer func() {
		if !ordinaryReservationRetained(taskCtx) {
			d.clearLiveRun(p.ticketID)
		}
	}()
	logStart := fileSize(capture.LogFile)
	eventsFile := stageEventsPath(p.cfg, p.ticketID, p.stageName, p.run)
	result, runnerErr := d.runAgentLaunch(taskCtx, t, p, capture, execution)
	if workflowLaunchScopeRefused(result, runnerErr) {
		d.finishResumeRecord(p, wroteResume)
		return agentAttempt{run: agentRun{Result: result, Execution: execution}, pauseReason: runnerErr.Error()}
	}
	recordRunnerResult(execution, &result, runnerErr)
	pendingQuestion := d.finalPendingQuestion(p.ticketID, waitFile)
	if workflowTerminationUncertain(p, result, runnerErr) {
		d.retainUncertainExecution(taskCtx, t, execution)
		p.log.Error("runner termination unconfirmed; execution state retained", "err", runnerErr)
		return agentAttempt{run: agentRun{Result: result, Execution: execution, PendingQuestion: pendingQuestion}, started: true}
	}
	resumeOnShutdown := d.finishResumeRecord(p, wroteResume)
	if runnerErr != nil && taskCtx.Err() == nil {
		usage, complete := d.materializeAgentLogs(p.log, params, eventsFile, scope)
		d.recordTokens(taskCtx, p.stageName, p.agentName, usage, complete && !resumeOnShutdown)
		errAttrs := []any{"stage", p.stageName, "err", runnerErr}
		if tail := tailFile(params.LogFile); tail != "" {
			errAttrs = append(errAttrs, "output", tail)
		}
		p.log.Error("runner failed", errAttrs...)
		// A runner can fail after a complete turn, and that turn wrote a
		// session, so the reference is recorded on this path too.
		failKind, failRef := runSessionRef(p.cfg, p.ticketID, params, scope.startedAt)
		failedRun := agentRun{Result: result, Resumed: rec != nil, Model: effModel, Effort: effEffort,
			SessionKind: failKind, SessionRef: failRef, RawLogID: rawID, PendingQuestion: pendingQuestion}
		classifyExecution(execution, &failedRun, runnerFailureReason(runnerErr, pendingQuestion))
		preserveReportObservation(&failedRun, reportObserved())
		if execution != nil {
			failedRun.ForcePause = true
			return agentAttempt{run: failedRun, ok: true, started: pastResumeStartup(result)}
		}
		return agentAttempt{
			run:     failedRun,
			started: pastResumeStartup(result),
			// Built here rather than by the caller, which runs after the
			// deferred cleanup has dropped the question.
			pauseReason: runnerFailureReason(runnerErr, pendingQuestion),
		}
	}

	usage, usageComplete := d.materializeAgentLogs(p.log, params, eventsFile, scope)
	// The retained session will be counted on recovery, not on both sides
	// of a graceful restart. Still materialize its logs for inspection.
	d.recordTokens(taskCtx, p.stageName, p.agentName, usage, usageComplete && !resumeOnShutdown)

	sessionKind, sessionRef := runSessionRef(p.cfg, p.ticketID, params, scope.startedAt)
	run := agentRun{
		Result:          result,
		FinalMessage:    finalAssistantMessage(p.log, params, scope.startedAt),
		Resumed:         rec != nil,
		Model:           effModel,
		Effort:          effEffort,
		SessionKind:     sessionKind,
		SessionRef:      sessionRef,
		RawLogID:        rawID,
		PendingQuestion: pendingQuestion,
	}

	classifyExecution(execution, &run, "")
	preserveReportObservation(&run, reportObserved())
	classifyGraphLaunch(p, &run)
	dur := result.ExitedAt.Sub(result.StartedAt).Truncate(time.Second)
	attrs := []any{"stage", p.stageName, "exit_code", result.ExitCode, "duration", dur}
	if result.ExitCode != 0 {
		if tail := tailFile(params.LogFile); tail != "" {
			attrs = append(attrs, "output", tail)
		}
	}
	if runnerErr != nil {
		attrs = append(attrs, "err", runnerErr)
	}
	p.log.Info("agent exited", attrs...)

	attempt := d.validateAgentAttempt(taskCtx, p, logDetectionParams(params, capture), logStart, scope.startedAt, run)
	applyLiveAgentCompletion(taskCtx, runnerErr, &attempt)
	attempt.run.reviewOwner = owner
	attempt.takeReviewStage(&reviewStage)
	return attempt
}

// finishResumeRecord reports whether recovery will own the accounting for this session.
func (d *Daemon) finishResumeRecord(p spawnAgentParams, wroteResume bool) bool {
	if !wroteResume {
		return false
	}
	if p.ctx.Err() != nil {
		return true
	}
	// Failed stages can still have a session that a later annotation needs.
	d.promoteResumeRecord(p)
	return false
}

func (d *Daemon) validateAgentAttempt(taskCtx context.Context, p spawnAgentParams, params RunnerParams, logStart int64, startedAt time.Time, run agentRun) agentAttempt {
	attempt := agentAttempt{run: run, ok: true, started: true}
	pipelineStage := p.isPipeline && !p.annotation && p.supervisorTurn == nil
	pipelineClaude := pipelineStage && p.agentCfg.IsClaude()
	if taskCtx.Err() != nil || run.Result.ExitCode < 0 || (run.Result.ExitCode != 0 && !pipelineClaude) {
		return attempt
	}
	reason, kind, disposition := d.detectAgentError(p.agentCfg, params, logStart, startedAt, run.Result, pipelineStage)
	if disposition == agentErrorNone || (run.Result.ExitCode != 0 && kind != metrics.ErrorKindSessionAPI) {
		return attempt
	}
	p.log.Warn("agent error detected", "stage", p.stageName, "reason", reason, "kind", kind)
	d.metrics.AgentError(taskCtx, p.stageName, p.agentName, kind)
	failure := "agent error: " + reason
	if disposition == agentErrorStageFailure && (pipelineClaude || pipelineStage && p.agentCfg.IsPi()) && canRouteProviderFailure(run) {
		closed := true
		if run.Execution != nil {
			var err error
			closed, err = session.CloseAbsentResult(run.Execution.Invocation.ResultPath)
			if err != nil {
				failure += "; result protocol: close result: " + err.Error()
			} else if !closed {
				attempt.run.Reported = true
				failure += "; result protocol: report appeared before finalization"
			}
		}
		if closed {
			attempt.run.Outcome, attempt.run.OutcomeReason = "failed", failure
			return attempt
		}
	}
	if run.Execution == nil {
		attempt.ok, attempt.pauseReason = false, failure
		return attempt
	}
	if run.OutcomeReason != "" && (run.Outcome == "blocked" || run.ForcePause || run.Outcome == "protocol_error" && run.Reported) {
		failure += "; " + run.OutcomeReason
	}
	if run.PendingQuestion != nil {
		failure += pendingQuestionSuffix(*run.PendingQuestion)
	}
	attempt.run.Outcome, attempt.run.OutcomeReason, attempt.run.ForcePause = "failed", failure, true
	return attempt
}

func canRouteProviderFailure(run agentRun) bool {
	if run.Reported || run.PendingQuestion != nil || run.ForcePause || run.Result.Interruption != nil {
		return false
	}
	if run.Result.Termination != process.TerminationProcessGroupGone && run.Result.Termination != process.TerminationWindowGone {
		return false
	}
	return run.Execution == nil || !run.Execution.Invocation.ExitCodeCompletion || run.Result.NormalExit
}

func launchStopConfirmed(evidence process.TerminationEvidence) bool {
	return evidence == process.TerminationNotStarted || evidence == process.TerminationProcessGroupGone || evidence == process.TerminationWindowGone
}

// pastResumeStartup applies the time cutoff for a fresh conversation after a
// resume failure. The cutoff does not tell us whether the agent did any work.
func pastResumeStartup(result process.Result) bool {
	if result.StartedAt.IsZero() {
		return false
	}
	return result.ExitedAt.Sub(result.StartedAt) >= tmux.MinInteractiveDuration
}

// buildResumePrompt renders the configured or built-in resume prompt with the
// same operational appendix a stage prompt gets.
func (d *Daemon) buildResumePrompt(t *ticket.Ticket, p spawnAgentParams) (string, error) {
	tmpl := p.cfg.ResumePrompt
	if tmpl == "" {
		tmpl = defaultResumePrompt
	}
	rendered, err := d.renderTicketPrompt(p.cfg, tmpl, t, p.filePath, p.wtPath)
	if err != nil {
		return "", err
	}
	if rendered != "" {
		rendered += buildOperationalAppendix(t.ID, p.filePath, p.wtPath, p.isPipeline, resumeCheckpointKind(p))
	}
	return rendered, nil
}

// runSummary returns the summary for a finished run: the text the agent wrote
// on the ticket during the run, else the agent's final assistant message,
// capped for frontmatter.
func runSummary(agentWritten, finalMessage string) string {
	if strings.TrimSpace(agentWritten) == "" {
		agentWritten = finalMessage
	}
	if strings.TrimSpace(agentWritten) == "" {
		return ""
	}
	return truncateSummary(agentWritten)
}

// summaryMaxLen caps a stored stage summary so a long final assistant message
// does not bloat ticket frontmatter.
const summaryMaxLen = 4000

// truncateSummary caps s at summaryMaxLen bytes, cutting on a rune boundary
// and marking the cut.
func truncateSummary(s string) string {
	return truncate(s, summaryMaxLen, "\n[truncated]")
}

// truncate caps s at limit bytes, cutting on a rune boundary so the result stays
// valid UTF-8, and appends marker when it cut.
func truncate(s string, limit int, marker string) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + marker
}

// buildOperationalAppendix returns a context block appended to every rendered prompt.
// It gives agents the ticket ID, file paths, and CLI commands they need so they
// don't have to search $HOME for context.
func buildOperationalAppendix(taskID, filePath, wtPath string, isPipeline bool, checkpointKind string) string {
	var b strings.Builder
	b.WriteString("\n\n## Operational Context\n")
	fmt.Fprintf(&b, "- Ticket ID: %s\n", taskID)
	fmt.Fprintf(&b, "- Ticket file: %s\n", filePath)
	fmt.Fprintf(&b, "- Worktree: %s\n", wtPath)
	fmt.Fprintf(&b, "- `kontora view %s` — prints ticket contents to stdout\n", taskID)
	fmt.Fprintf(&b, "- `kontora view --last 5 %s` prints recent notes and any later sections\n", taskID)
	fmt.Fprintf(&b, "- `kontora view --notes %s` prints all notes and any later sections\n", taskID)
	b.WriteString("- Do not search $HOME for tickets or config; use the paths above.\n")
	b.WriteString("\n## Handoff instructions\n")
	b.WriteString("Prefer `kontora_note` and `kontora_summary` when available. These tools are bound to the current ticket; pass the text in their `text` field.\n")
	b.WriteString("If native tools are unavailable, write the note and summary with your file-writing tool.\n")
	b.WriteString("Use unique scratch paths outside the repository.\n")
	b.WriteString("Replace the example paths below with those absolute paths, then submit each file through stdin:\n")
	fmt.Fprintf(&b, "  kontora note %s < /absolute/path/note.md\n", taskID)
	fmt.Fprintf(&b, "  kontora summary %s < /absolute/path/summary.txt\n", taskID)
	b.WriteString("Do not put payload text in shell arguments. Do not create these files with `echo`, `printf`, or other payload-bearing shell commands.\n")
	fmt.Fprintf(&b, "If submission fails or lacks acknowledgement, run `kontora view --json %s`.\nCheck `id`, then look for the note in `body` or compare the saved `summary` with your submission.\n", taskID)
	b.WriteString("Do not retry blindly or switch transports automatically.\n")
	b.WriteString("If the save remains unresolved, report the failure and stop dependent work.\n")
	b.WriteString("\n## User clarifications\n")
	fmt.Fprintf(&b, "Before asking clarification questions, read the current ticket with `kontora view %s`.\n", taskID)
	b.WriteString("Reuse applicable recorded answers. Ask only about missing, conflicting, or changed requirements, or approval, access, or evidence you need to continue.\n")
	b.WriteString("Immediately after receiving a user answer, save each question and its user answer together on the current ticket.\n")
	b.WriteString("Preserve selected options and free-text details. Distinguish user answers from agent assumptions; do not substitute assumptions for answers.\n")
	b.WriteString("Submit the answer note using the shared handoff instructions above before continuing work or asking another question round.\n")
	b.WriteString("Do not defer answer notes until a phase boundary or completion. Continue only after confirming the answer note was saved.\n")
	b.WriteString("\nIMPORTANT: When you finish your work, write your results as a note on the ticket.\n")
	b.WriteString("Use the method above. Write what a reader needs to continue the work: the outcome, decisions and their reasons, open problems, and test status in one or two lines.")
	if isPipeline {
		b.WriteString(" The next stage of the pipeline will read this note to continue the work.")
	}
	b.WriteString("\nDo not restate the ticket or earlier notes. Do not list commands, timings, or temporary log paths.\n")
	if isPipeline {
		b.WriteString("Limits in the stage instructions, such as not committing, apply to this stage only. Do not record them as user instructions.\n")
	}
	b.WriteString("Also record a few-line summary of what this run did using the same method.\n")
	if checkpointKind != "" {
		b.WriteString("\n\n## Phase checkpoints\n")
		b.WriteString("At each boundary between top-level ticket phases:\n")
		b.WriteString("1. Run the tests for the completed phase.\n")
		b.WriteString("2. Prepare a note listing changed files, decisions, test results, unresolved issues, and the next phase.\n")
		b.WriteString("3. Submit a durable `phase-N:` note using the shared handoff instructions above.\n")
		if checkpointKind == config.AgentKindClaude {
			fmt.Fprintf(&b, "4. Only after the note succeeds, run `kontora phase-complete %s --completed \"<the phase that just finished>\" --next \"<the phase to begin next>\"`, then end your turn. Do not start the next phase yourself: kontora compacts the context if it needs to and then prompts you to continue.\n", taskID)
			b.WriteString("Do not run the command after the final phase.\n")
		} else {
			b.WriteString("4. Only after the note succeeds, call `kontora_phase_complete` with `completed_phase` and `next_phase`.\n")
			b.WriteString("Do not call the tool after the final phase.\n")
		}
	}
	return b.String()
}

// buildAgentArgs constructs the argument list for an agent invocation.
// For Claude agents, --settings configures Stop and Notification (idle_prompt)
// to signal this launch's idle channel. PostCompact uses the separate optional
// compactChannel. --session-id names the session JSONL log.
// For pi agents it injects -e with the Kontora extension that handles clean
// shutdown on agent_settled and, when checkpointEligible is true and the agent
// carries a positive CheckpointCompactionTokens, registers the
// kontora_phase_complete tool for phase-boundary compaction. A non-empty
// waitFile also has it publish the marker the daemon polls while the agent is
// blocked on a question tool.
// A non-nil rec attaches the run to the session that record names instead of
// opening a new one.
// A non-empty model or effort replaces the one in the agent's own arguments,
// which keeps it ahead of the prompt this function appends last. A pair the
// agent cannot run is rejected here as well as in config validation, because a
// ticket's own agent field is only known at spawn time.
// A non-empty brief is appended to the agent's own system prompt. Only claude
// and pi take a flag for it, so every other agent is given nothing. Pi accepts
// separate flags for any extra prompts.
// Returns the args, the path to the temporary settings/extension file (empty
// for other agents), the session ID (empty for non-Claude agents), and any error.
func buildAgentArgs(agentCfg config.Agent, rendered, brief, idleChannel, compactChannel, model, effort, waitFile string, rec *resumeRecord, checkpointEligible bool, piAppendPrompts ...string) ([]string, string, string, error) {
	if err := agentCfg.CheckEffort(model, effort); err != nil {
		return nil, "", "", err
	}
	args := agentCfg.ArgsWith(model, effort)
	var settingsFile string
	var sessionID string
	switch {
	case agentCfg.IsClaude():
		var err error
		settingsFile, err = writeHooksSettings(idleChannel, compactChannel)
		if err != nil {
			return nil, "", "", fmt.Errorf("writing hooks settings: %w", err)
		}
		args = append(args, "--settings", settingsFile)
		if rec != nil {
			// --resume appends to the recorded session's JSONL, so the ID stays
			// the one log materialization and error detection already read.
			sessionID = rec.SessionID
			args = append(args, "--resume", sessionID)
		} else {
			sessionID = newSessionID()
			args = append(args, "--session-id", sessionID)
		}
		if brief != "" {
			args = append(args, "--append-system-prompt", brief)
		}
	case agentCfg.IsPi():
		threshold := agentCfg.CheckpointCompactionTokens
		var err error
		settingsFile, err = writePiExtension(threshold, checkpointEligible && threshold > 0, waitFile)
		if err != nil {
			return nil, "", "", fmt.Errorf("writing pi extension: %w", err)
		}
		args = append(args, "-e", settingsFile)
		if rec != nil {
			args = append(args, "--session", rec.SessionPath)
		}
		for _, prompt := range slices.Concat([]string{brief}, piAppendPrompts) {
			if prompt != "" {
				args = append(args, "--append-system-prompt", prompt)
			}
		}
	default:
		if model != "" {
			return nil, "", "", fmt.Errorf("model %q: agent %s takes no --model", model, agentCfg.Binary)
		}
		if effort != "" {
			return nil, "", "", fmt.Errorf("effort %q: agent %s takes no reasoning effort flag", effort, agentCfg.Binary)
		}
	}
	if rendered != "" {
		args = append(args, rendered)
	}
	return args, settingsFile, sessionID, nil
}

// resumeCheckpointKind is checkpointKind for a resumed run: an annotation run
// rewrites the ticket rather than working through its phases, so it gets no
// checkpoint protocol even when its agent carries a threshold.
func resumeCheckpointKind(p spawnAgentParams) string {
	if p.annotation {
		return ""
	}
	return checkpointKind(p.agentCfg)
}

// checkpointKind reports which agent's phase-checkpoint protocol a run follows:
// pi drives it from an extension, claude from the `kontora phase-complete`
// command and the daemon's idle decision point. It returns "" when the agent
// has no positive threshold, or is one that carries no protocol at all.
func checkpointKind(agentCfg config.Agent) string {
	if agentCfg.CheckpointCompactionTokens <= 0 {
		return ""
	}
	return agentCfg.Kind()
}

// sessionStage keys the agent's own session storage, which is the stage name for
// every run but a fresh annotation one (see spawnAgentParams.sessionStage).
func (d *Daemon) buildRunnerParams(cfg *config.Config, agentCfg config.Agent, stageCfg config.Stage, binaryPath string, args []string, dir, ticketID, agentName, stageName, sessionStage, sessionID string, channels claudeHookChannels, ckpt checkpointSetup) RunnerParams {
	var sessionDir string
	if agentCfg.IsPi() {
		sessionDir = piSessionDir(cfg, ticketID, sessionStage)
		args = append(args, "--session-dir", sessionDir)
	}

	env := agentEnv(cfg, agentCfg, d.configPath, agentName, stageName, ticketID)
	if ckpt.enabled() {
		env[cli.CheckpointFileEnvVar] = ckpt.sidecar
	}

	return RunnerParams{
		Binary:          binaryPath,
		Args:            args,
		Dir:             dir,
		Timeout:         stageCfg.Timeout.Duration,
		TicketID:        ticketID,
		SessionName:     d.tmuxSession,
		LogFile:         stageLogPath(cfg, ticketID, stageName),
		FailurePatterns: append([]string(nil), agentCfg.FailurePatterns...),
		Interactive:     agentCfg.IsClaude(),
		SessionID:       sessionID,
		SessionDir:      sessionDir,
		Env:             env,
		IdleChannel:     channels.idle,
		CompactChannel:  channels.compact,
		OnReady: func() {
			d.broadcastTerminalReady(ticketID)
		},
	}
}

// agentEnv merges the agent's environment over the top-level one. An agent entry
// with an empty value unsets the variable rather than setting it to "".
//
// configPath is exported as KONTORA_CONFIG first, so the `kontora note` and
// `kontora summary` calls the prompt asks for reach the same config the daemon
// runs on. Without it they re-derive a path from the worktree and $HOME, which
// is the wrong file whenever the daemon was started with --config. A user who
// sets the variable in their own environment config still wins.
//
// The resolved tickets dir is exported for the same reason one step further on:
// the config file alone does not say which store the daemon settled on once
// KONTORA_TICKETS_DIR or --tickets-dir has had its say, so an agent that only
// read the file would write into the wrong one.
//
// agentName, stageName and ticketID are exported for the same reason again: an
// agent's own `kontora note` has no other way to learn which name it is running
// as, and a note it signs with that name is what tells a reader an agent wrote
// it. The ticket ID additionally lets the CLI refuse a lifecycle command aimed
// at the ticket the calling process is a stage of, which the daemon would read
// as a human override and act on by throwing the step's outcome away. The
// variables are the ones the hooks already receive.
func agentEnv(cfg *config.Config, agentCfg config.Agent, configPath, agentName, stageName, ticketID string) map[string]string {
	env := make(map[string]string, len(cfg.Environment)+len(agentCfg.Environment)+5)
	if configPath != "" {
		env[config.PathEnvVar] = configPath
	}
	if cfg.TicketsDir != "" {
		env[config.TicketsDirEnvVar] = config.ExpandTilde(cfg.TicketsDir)
	}
	if agentName != "" {
		env[config.AgentEnvVar] = agentName
	}
	if stageName != "" {
		env[config.StageEnvVar] = stageName
	}
	if ticketID != "" {
		env[config.TicketEnvVar] = ticketID
	}
	maps.Copy(env, cfg.Environment)
	for k, v := range agentCfg.Environment {
		if v == "" {
			delete(env, k)
		} else {
			env[k] = v
		}
	}
	for _, key := range []string{pluginToolsEnv, pluginToolURLEnv, pluginToolTokenEnv, session.ReviewStagingFileEnvVar} {
		if env[key] != "" || os.Getenv(key) != "" {
			env[key] = ""
		}
	}
	return env
}

func (d *Daemon) applyAction(t *ticket.Ticket, action pipeline.Action) error {
	for _, f := range action.Fields {
		if err := t.SetField(f.Key, f.Value); err != nil {
			return fmt.Errorf("set %s: %w", f.Key, err)
		}
	}
	if action.History != nil {
		history := t.History
		history = append(history, *action.History)
		if err := t.SetField("history", history); err != nil {
			return fmt.Errorf("set history: %w", err)
		}
	}
	return nil
}

func (d *Daemon) resolvePath(t *ticket.Ticket) (repoName, repoPath string, err error) {
	if t.Path == "" {
		return "", "", fmt.Errorf("ticket %s has no path set", t.ID)
	}
	repoPath = expandTilde(t.Path)
	repoName = filepath.Base(repoPath)
	return repoName, repoPath, nil
}

func (d *Daemon) writeTicket(t *ticket.Ticket, path string, origin notify.Origin) error {
	modTime, err := d.writeTicketFile(t, path, origin, ticketWrite{})
	if err != nil {
		return err
	}
	// Refresh the cached modtime so UpdatedAt reflects this write. Paths that
	// reuse the ticketState in place (pickup, spawn) rely on this; reconstruct
	// paths reuse the refreshed modtime via setTicketState to avoid a second
	// stat. Caller must not hold d.mu.
	d.mu.Lock()
	d.refreshTicketModTimeLocked(t.ID, modTime)
	if ts := d.tickets[t.ID]; ts != nil {
		d.installTicketLocked(t.ID, ts)
	}
	d.mu.Unlock()
	return nil
}

// writeTicketLocked is writeTicket for callers that already hold d.mu.
func (d *Daemon) writeTicketLocked(t *ticket.Ticket, path string, origin notify.Origin) error {
	var write ticketWrite
	if prior := d.tickets[t.ID]; prior != nil && (origin == notify.OriginDaemon || origin == notify.OriginObserved) {
		write.triggerChain = prior.triggerChain
	}
	return d.writeAttributedTicketLocked(t, path, origin, write)
}

func (d *Daemon) writeAttributedTicketLocked(t *ticket.Ticket, path string, origin notify.Origin, write ticketWrite) error {
	// Recovery can update the cached ticket in place, so comparing its status
	// with the new status would miss the transition back to todo.
	if origin == notify.OriginDaemon || origin == notify.OriginObserved {
		if err := setTicketRunTrigger(t, write.triggerChain); err != nil {
			return err
		}
	}
	modTime, err := d.writeTicketFile(t, path, origin, write)
	if err != nil {
		return err
	}
	d.refreshTicketModTimeLocked(t.ID, modTime)
	return nil
}

func (d *Daemon) writeTicketFile(t *ticket.Ticket, path string, origin notify.Origin, write ticketWrite) (time.Time, error) {
	var modTime time.Time
	err := ticket.WithOrdinaryRouting(expandTilde(d.config().TicketsDir), func() error {
		var err error
		modTime, err = d.writeOrdinaryTicketFile(t, path, origin, write)
		return err
	})
	return modTime, err
}

func (d *Daemon) writeOrdinaryTicketFile(t *ticket.Ticket, path string, origin notify.Origin, write ticketWrite) (time.Time, error) {
	if err := d.checkPendingTransfer(t.ID); err != nil {
		return time.Time{}, err
	}
	if t.HasOwnershipMetadata() {
		return time.Time{}, ticket.ErrManaged
	}
	if err := ticket.CheckBoardControl(expandTilde(d.config().TicketsDir)); err != nil {
		return time.Time{}, err
	}
	data, err := t.Marshal()
	if err != nil {
		return time.Time{}, err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return time.Time{}, err
	}
	if !st.Mode().IsRegular() {
		return time.Time{}, fmt.Errorf("unsafe nonregular ticket file %s", path)
	}
	perm := st.Mode().Perm()
	// Rename alone would replace a read-only ticket in a writable directory.
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return time.Time{}, err
	}
	if err := f.Close(); err != nil {
		return time.Time{}, err
	}
	deltas, err := d.replacePluginTicket(t, path, data, false, write, func() error {
		d.recordSelfWrite(path, data)
		err := atomicWriteFile(path, data, perm)
		if err != nil {
			d.forgetSelfWrite(path)
		}
		return err
	})
	if err != nil {
		return time.Time{}, err
	}
	// Every daemon write funnels through here, which is what makes this the one
	// place a status change can be seen. Observe does no I/O and never blocks,
	// because several callers hold d.mu.
	d.observeTicket(t, origin, write, deltas)
	if st, err := os.Stat(path); err == nil {
		return st.ModTime(), nil
	}
	return time.Time{}, nil
}

func (d *Daemon) refreshTicketModTimeLocked(ticketID string, modTime time.Time) {
	if modTime.IsZero() {
		return
	}
	if ts, ok := d.tickets[ticketID]; ok {
		ts.modTime = modTime
	}
	if entry, ok := d.ticketIndexes.nonarchived[ticketID]; ok {
		d.pluginViews.changingBoard()
		entry.updatedAt = new(modTime)
		d.ticketIndexes.nonarchived[ticketID] = entry
	}
}

// setTicketState replaces the cached state for id after a writeTicket call,
// carrying over the modtime writeTicket just refreshed so the swap doesn't
// stat the file a second time, and reconciles the queue against the new state.
// Every write that can close a ticket, or change what it waits on, goes through
// here, so putting the reconciliation in one place is what keeps the paths that
// close a ticket without the pipeline exit handler from stranding its
// dependents. Must be called with d.mu held, on a path that just wrote the file
// (so the cached modtime is current).
func (d *Daemon) setTicketState(id string, t *ticket.Ticket, path string) {
	defer d.signalWorkflowWait()
	defer d.signalSupervisors()
	var modTime time.Time
	if ts, ok := d.tickets[id]; ok {
		modTime = ts.modTime
	}
	d.replaceTicketStateLocked(id, &ticketState{ticket: t, filePath: path, modTime: modTime})
	d.reconcileDependenciesLocked(id)
	// Every daemon write path funnels through here, which makes it the one
	// place a child's new status can reach the epic that derives from it.
	d.rederiveParentEpicLocked(t, epicPluginChange{})
}

// A restart can leave the ticket paused at a wait or todo before the first pickup.
func startsWorkflowExecution(before, after *ticket.Ticket) bool {
	return after.GraphState != nil && (before.GraphState == nil || before.GraphState.ExecutionID != after.GraphState.ExecutionID)
}

// replaceTicketStateLocked reports when an existing row leaves Archive. Its
// membership is based on stored status, not archive metadata or board visibility.
func (d *Daemon) replaceTicketStateLocked(id string, next *ticketState) *ticketState {
	prev := d.tickets[id]
	if prev != nil && len(next.triggerChain) == 0 && prev.ticket.Status == next.ticket.Status &&
		continuesTicketRun(next.ticket) && !startsWorkflowExecution(prev.ticket, next.ticket) {
		next.triggerChain = prev.triggerChain
	}
	d.installTicketLocked(id, next)
	if prev != nil && prev.ticket.Status == ticket.StatusArchived && next.ticket.Status != ticket.StatusArchived {
		d.broadcastTicketRestored(id)
	}
	return prev
}

func (d *Daemon) stageLogPath(ticketID, stageName string) string {
	return stageLogPath(d.config(), ticketID, stageName)
}

func stageLogPath(cfg *config.Config, ticketID, stageName string) string {
	return session.LogPath(expandTilde(cfg.LogsDir), ticketID, stageName)
}

// stageEventsPath is the structured activity sidecar for one run of a stage.
// It sits beside <stage>.log; the .json suffix keeps it out of every existing
// log-directory scanner, all of which filter on .log.
func stageEventsPath(cfg *config.Config, ticketID, stageName string, run int) string {
	return session.EventsPath(expandTilde(cfg.LogsDir), ticketID, stageName, run)
}

// stageWaitPath is the marker the injected pi extension writes while the agent
// is blocked on a question tool. Like the events sidecar it sits beside
// <stage>.log and must not end in .log, because every log-directory scanner
// filters on that suffix and would take it for stage output. It carries no run
// index: one run of a ticket is in flight at a time, and the daemon deletes a
// stale marker before it starts the next one.
func stageWaitPath(cfg *config.Config, ticketID, stageName string) string {
	return session.WaitPath(expandTilde(cfg.LogsDir), ticketID, stageName)
}

// stageRunIndex returns the zero-based key for the next run of stageName,
// counting the runs of that stage already recorded in history. It is not
// derived from t.Attempt, which ActionBack resets to 0.
func stageRunIndex(t *ticket.Ticket, stageName string) int {
	n := 0
	for _, h := range t.History {
		if h.Stage == stageName {
			n++
		}
	}
	return n
}

// appendSystemNote writes one of the daemon's own notes, signed kontora. A note
// that cannot be written is dropped: it accompanies a status change that has
// already been decided, and refusing that change over a note would be worse.
func appendSystemNote(t *ticket.Ticket, text string) {
	_, _ = t.AddNote(ticket.AddNoteOptions{Text: text, Author: ticket.SystemAuthor})
}

func (d *Daemon) pauseTicket(t *ticket.Ticket, path, reason string) {
	log := d.ticketLog(t.ID)
	log.Warn("pausing", "reason", reason)
	err := d.withTicketMutationOrigin(notify.OriginDaemon, func(repo app.MutationRepository) error {
		st, err := repo.Get(t.ID)
		if err != nil {
			return err
		}
		if st.FilePath != path || st.Ticket.Status != t.Status || executionOf(st.Ticket) != executionOf(t) {
			return errExecutionChanged
		}
		if _, running := d.running[t.ID]; running {
			return errExecutionChanged
		}
		if reason != "" {
			appendSystemNote(st.Ticket, reason)
		}
		_ = st.Ticket.SetField("last_error", reason)
		_ = st.Ticket.SetField("status", string(ticket.StatusPaused))
		return repo.Save(st)
	})
	if err != nil {
		log.Info("pause refused", "err", err)
		return
	}
	d.broadcastTicketUpdateLocking(t.ID)
}

// recordSelfWrite remembers the exact bytes the daemon is writing to path.
// Watcher events whose content matches them are its own and are ignored.
func (d *Daemon) recordSelfWrite(path string, data []byte) {
	d.selfWritesMu.Lock()
	defer d.selfWritesMu.Unlock()
	d.selfWrites[path] = sha256.Sum256(data)
}

func (d *Daemon) forgetSelfWrite(path string) {
	d.selfWritesMu.Lock()
	defer d.selfWritesMu.Unlock()
	delete(d.selfWrites, path)
}

// Check the bytes the watcher parsed. A second read could see a different
// version of the ticket. Keep matches for coalesced or duplicate events.
func (d *Daemon) isObservedSelfWrite(path string, data []byte) bool {
	d.selfWritesMu.Lock()
	defer d.selfWritesMu.Unlock()
	rec, ok := d.selfWrites[path]
	if !ok {
		return false
	}
	if sha256.Sum256(data) == rec {
		return true
	}
	delete(d.selfWrites, path)
	return false
}

func (d *Daemon) killAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, cancel := range d.running {
		// Retained executions have no live runner to cancel. Startup must reconcile their journals.
		if _, retained := d.recoveredReservations[id]; retained {
			continue
		}
		d.ticketLog(id).Info("killing agent", "reason", "shutdown")
		cancel()
	}
	for id, cancel := range d.plannotator {
		d.ticketLog(id).Info("killing plannotator", "reason", "shutdown")
		cancel()
	}
}

// Ticket queue implementation (FIFO by creation time).

type queueItem struct {
	ticketID string
	explicit bool // user request or pipeline continuation; bypasses auto_pick_up
	// created orders the queue: the oldest ticket runs first. It is the ticket's
	// own creation date, so it says nothing about how long this item has waited.
	created time.Time
	// enqueuedAt is when the item joined the queue: the wait the queue-wait
	// histogram and the Stats page report.
	enqueuedAt time.Time
}

type priorityQueue []*queueItem

func (pq priorityQueue) Len() int { return len(pq) }

// Less orders by creation time, oldest first. Ticket ID breaks a tie, so two
// tickets created in the same second always run in the same order.
func (pq priorityQueue) Less(i, j int) bool {
	if !pq[i].created.Equal(pq[j].created) {
		return pq[i].created.Before(pq[j].created)
	}
	return pq[i].ticketID < pq[j].ticketID
}

func (pq priorityQueue) Swap(i, j int) { pq[i], pq[j] = pq[j], pq[i] }

func (pq *priorityQueue) Push(x any) {
	*pq = append(*pq, x.(*queueItem))
}

func (pq *priorityQueue) Pop() any {
	old := *pq
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	*pq = old[:n-1]
	return item
}

// claudeSessionFiles globs the Claude config dir for the JSONL files of the
// given session.
func claudeSessionFiles(env map[string]string, sessionID string) (matches []string, pattern string, err error) {
	return session.ClaudeFiles(expandTilde(session.ClaudeConfigDir(env)), sessionID)
}

// sessionFile locates the session JSONL of a run: the Claude session file
// matching params.SessionID, or the newest file in the pi params.SessionDir
// that pi touched at or after since. A retried stage reuses its session
// directory, and pi only creates a file once the model has replied, so a run
// that died before its first reply leaves the directory holding the previous
// attempt's file alone. Without the floor that file would be read as this
// run's: its transcript, its final message and its tokens, all reported twice.
// Pass the zero time to ask what the directory held before the run started.
// Returns "" when the run has no session or no file was written.
func sessionFile(params RunnerParams, since time.Time) (path string, isPi bool) {
	switch {
	case params.SessionID != "":
		if matches, _, err := claudeSessionFiles(params.Env, params.SessionID); err == nil && len(matches) > 0 {
			return matches[0], false
		}
		return "", false
	case params.SessionDir != "":
		return newestSessionFileSince(params.SessionDir, since), true
	}
	return "", false
}

// liveSessionFile picks the JSONL the in-flight run is appending to, and
// reports whether it is a pi session. It is not sessionFile: pi reuses one
// session directory per stage, so until pi creates this attempt's file the
// newest one there belongs to the previous attempt. An agent with neither
// locator, such as one driven by DirectRunner, has no session file at all.
func liveSessionFile(lr liveRun) (path string, isPi bool) {
	switch {
	case lr.params.SessionID != "":
		if matches, _, err := claudeSessionFiles(lr.params.Env, lr.params.SessionID); err == nil && len(matches) > 0 {
			return matches[0], false
		}
		return "", false
	case lr.params.SessionDir != "":
		// The directory the run was given, not the one its stage name implies: an
		// annotation run that opened a new session writes outside the stage's.
		return newestSessionFileSince(lr.params.SessionDir, lr.startedAt), true
	}
	return "", false
}

// sessionTape parses the session JSONL at path into a tape.
func sessionTape(path string, isPi bool) (logfmt.Tape, error) {
	src, err := os.Open(path)
	if err != nil {
		return logfmt.Tape{}, fmt.Errorf("open session file: %w", err)
	}
	defer src.Close()

	var tape logfmt.Tape
	if isPi {
		tape, err = logfmt.EventsPi(src)
	} else {
		subagents, listErr := session.ClaudeSubagentFiles(path)
		if listErr != nil {
			return logfmt.Tape{}, fmt.Errorf("list subagent transcripts: %w", listErr)
		}
		tape, err = session.ReadClaudeTape(src, subagents)
	}
	if err != nil {
		return logfmt.Tape{}, fmt.Errorf("parse session JSONL: %w", err)
	}
	return tape, nil
}

// runScope separates one agent invocation from the session file it can share
// with earlier ones. startedAt discards a file written before this run, and
// prior is what the file already held when it started, which a run resuming
// that session must not report as its own spend.
type runScope struct {
	startedAt     time.Time
	piSessionPath string // exact file passed to --session on resume
	prior         logfmt.Usage
	priorModels   map[string]logfmt.Usage
}

// materializeAgentLogs materializes session logs for agents that write
// structured JSONL (Claude via SessionID, pi via SessionDir). It also writes
// the structured activity sidecar for the same session file to eventsFile.
//
// It returns the invocation's token totals, and whether they can be trusted. A
// tape that declares its usage partial counts only the records it could read,
// which is not what the run spent, so the caller must record nothing for it.
//
// A sidecar failure only warns: the plaintext log is the contract every
// existing reader depends on and must never be lost because the sidecar
// could not be written.
func newRunScope(params RunnerParams, rec *resumeRecord, annotation bool) runScope {
	scope := runScope{startedAt: time.Now()}
	if rec != nil {
		// A different pi session can be newer than the file we resumed.
		scope.piSessionPath = rec.SessionPath
		if annotation {
			// The stage already reported its spend. Recovery, unlike annotation,
			// reports uncounted spend from before the interruption too.
			scope.prior, scope.priorModels = sessionUsageTotals(params, scope.piSessionPath)
		}
	}
	return scope
}

func (d *Daemon) materializeAgentLogs(log *slog.Logger, params RunnerParams, eventsFile string, scope runScope) (logfmt.Usage, bool) {
	if params.SessionID == "" && params.SessionDir == "" {
		return logfmt.Usage{}, false
	}
	path, isPi := scope.piSessionPath, true
	if path == "" {
		path, isPi = sessionFile(params, scope.startedAt)
	}
	if path == "" {
		log.Warn("session JSONL not found", "session_id", params.SessionID, "session_dir", params.SessionDir)
		return logfmt.Usage{}, false
	}
	if err := materializeSessionLog(path, isPi, params.LogFile); err != nil {
		log.Warn("session log materialization failed", "session_file", path, "err", err)
		return logfmt.Usage{}, false
	}
	log.Info("session log materialized", "session_file", path, "log_file", params.LogFile)

	if eventsFile == "" {
		return logfmt.Usage{}, false
	}
	tape, err := d.materializeSessionEvents(path, isPi, eventsFile, scope.prior, scope.priorModels)
	if err != nil {
		log.Warn("session events materialization failed", "session_file", path, "events_file", eventsFile, "err", err)
		return logfmt.Usage{}, false
	}
	log.Info("session events materialized", "session_file", path, "events_file", eventsFile)

	if slices.Contains(tape.Partial, logfmt.PartialUsage) {
		// One unreadable record is enough, so the hole in the dashboard belongs
		// to a run that was mostly counted. Say so here rather than leave the
		// figure to be explained from the Stats page.
		log.Warn("session usage incomplete, tokens not recorded", "session_file", path, "partial", tape.Partial)
		return tape.Totals, false
	}
	return tape.Totals, true
}

// sessionUsageTotals returns the token totals already in the session file a run
// is about to continue. It reads the directory as it stands now, with no time
// floor, because the file it is asking about is by definition the earlier run's.
// An unreadable or missing session gives zero, which is the same answer a fresh
// session gives.
func sessionUsageTotals(params RunnerParams, piPath string) (logfmt.Usage, map[string]logfmt.Usage) {
	path, isPi := piPath, true
	if path == "" {
		path, isPi = sessionFile(params, time.Time{})
	}
	if path == "" {
		return logfmt.Usage{}, nil
	}
	tape, err := sessionTape(path, isPi)
	if err != nil {
		return logfmt.Usage{}, nil
	}
	return tape.Totals, tape.ModelUsage
}

// usageSince subtracts what a resumed session already held from the totals read
// after the run, leaving what this invocation spent. Clamped at zero: the
// counter it feeds is monotonic, and a session file replaced rather than
// appended to would otherwise report a negative spend.
func usageSince(prior, total logfmt.Usage) logfmt.Usage {
	sub := func(a, b int) int {
		if a <= b {
			return 0
		}
		return a - b
	}
	return logfmt.Usage{
		Input:       sub(total.Input, prior.Input),
		Output:      sub(total.Output, prior.Output),
		CacheCreate: sub(total.CacheCreate, prior.CacheCreate),
		CacheRead:   sub(total.CacheRead, prior.CacheRead),
	}
}

// recordTokens reports one agent invocation's token spend. Per invocation, not
// per stage run: every invocation is a real spend of its own. A resumed
// session can carry several invocations' usage in the same JSONL; pass only
// spend that has not already been reported.
func (d *Daemon) recordTokens(ctx context.Context, stage, agent string, usage logfmt.Usage, complete bool) {
	if !complete {
		return
	}
	d.metrics.Tokens(ctx, stage, agent, metrics.TokenUsage{
		Input:       int64(usage.Input),
		Output:      int64(usage.Output),
		CacheCreate: int64(usage.CacheCreate),
		CacheRead:   int64(usage.CacheRead),
	})
}

// materializeSessionLog formats the session JSONL at path with logfmt and
// writes the result to logFile.
func materializeSessionLog(path string, isPi bool, logFile string) error {
	src, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open session file: %w", err)
	}
	defer src.Close()

	if err := os.MkdirAll(filepath.Dir(logFile), 0o755); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}

	// Replace the stage log so formatting a resumed session cannot overwrite
	// the invocation's raw capture, which can share the original inode.
	dst, err := os.CreateTemp(filepath.Dir(logFile), ".session-log-*")
	if err != nil {
		return fmt.Errorf("create log file: %w", err)
	}
	defer os.Remove(dst.Name())

	if isPi {
		err = logfmt.FmtPi(src, dst)
	} else {
		err = formatClaudeSessionLog(path, src, dst)
	}
	if err := errors.Join(err, dst.Close()); err != nil {
		return fmt.Errorf("format session JSONL: %w", err)
	}
	return os.Rename(dst.Name(), logFile)
}

func formatClaudeSessionLog(path string, src io.Reader, dst io.Writer) error {
	if err := logfmt.Fmt(src, dst); err != nil {
		return err
	}
	subagents, err := session.ClaudeSubagentFiles(path)
	if err != nil {
		return err
	}
	for _, child := range subagents {
		f, err := os.Open(child)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(dst, "\n[Subagent %s]\n", session.ClaudeSubagentName(child))
		if err == nil {
			err = logfmt.Fmt(f, dst)
		}
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}

// materializeSessionEvents parses the session JSONL at path into a structured
// tape, writes it to eventsFile, and returns it. The write is atomic (temp file
// plus rename) so a concurrent reader never sees half a document.
//
// The tape's totals are cut down to what this invocation added, because a
// sidecar is keyed per invocation while the session file it comes from holds
// every invocation that ever appended to it. Stats sums one sidecar per history
// row, so a resumed session written whole would count the earlier run twice.
// The events stay whole: the transcript is the conversation, and half of one
// would read as a run that started mid-sentence.
func (d *Daemon) materializeSessionEvents(path string, isPi bool, eventsFile string, prior logfmt.Usage, priorModels ...map[string]logfmt.Usage) (logfmt.Tape, error) {
	tape, err := sessionTape(path, isPi)
	if err != nil {
		return logfmt.Tape{}, err
	}
	tape.Totals = usageSince(prior, tape.Totals)
	if len(priorModels) != 0 && len(priorModels[0]) != 0 && tape.ModelUsage != nil {
		// Clamping by model keeps a correction to an older model's usage
		// from hiding new spend by another model.
		tape.Totals = logfmt.Usage{}
		for model, total := range tape.ModelUsage {
			delta := usageSince(priorModels[0][model], total)
			if delta == (logfmt.Usage{}) {
				delete(tape.ModelUsage, model)
				continue
			}
			tape.ModelUsage[model] = delta
			tape.Totals.Input += delta.Input
			tape.Totals.Output += delta.Output
			tape.Totals.CacheCreate += delta.CacheCreate
			tape.Totals.CacheRead += delta.CacheRead
		}
	} else if prior != (logfmt.Usage{}) {
		tape.ModelUsage = nil
	}

	index := &activityIndex{}
	data, err := index.marshal(tape)
	if err != nil {
		return logfmt.Tape{}, fmt.Errorf("encode tape: %w", err)
	}

	dir := filepath.Dir(eventsFile)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return logfmt.Tape{}, fmt.Errorf("create log directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(eventsFile)+".*")
	if err != nil {
		return logfmt.Tape{}, fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return logfmt.Tape{}, fmt.Errorf("write tape: %w", err)
	}
	written, _ := tmp.Stat()
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return logfmt.Tape{}, fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, eventsFile); err != nil {
		os.Remove(tmpName)
		return logfmt.Tape{}, fmt.Errorf("rename tape: %w", err)
	}
	d.activityIndexes.published(eventsFile, written, index, tape)
	return tape, nil
}

// finalAssistantMessage returns the last assistant text from the run's session
// JSONL, or "" when no session file exists.
func finalAssistantMessage(log *slog.Logger, params RunnerParams, startedAt time.Time) string {
	path, isPi := sessionFile(params, startedAt)
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	var text string
	if isPi {
		text, err = logfmt.LastAssistantTextPi(f)
	} else {
		text, err = logfmt.LastAssistantTextSince(f, startedAt)
	}
	if err != nil {
		log.Warn("final assistant message extraction failed", "session_file", path, "err", err)
	}
	return text
}

// detectAgentError inspects a finished agent run for failures that leave a
// clean exit code: quota/usage limits and API errors. Claude and pi runs are
// checked structurally from session JSONL. Failure patterns match assistant
// text in sessions and raw output for agents without sessions.
func (d *Daemon) detectAgentError(agentCfg config.Agent, params RunnerParams, logStart int64, startedAt time.Time, result process.Result, pipelineStage bool) (reason, kind string, disposition agentErrorDisposition) {
	if params.SessionID != "" || params.SessionDir != "" {
		path, isPi := sessionFile(params, startedAt)
		if path == "" {
			return "", "", agentErrorNone
		}
		if isPi {
			reason, disposition = scanPiSessionError(path, startedAt)
			if disposition == agentErrorStageFailure && (!pipelineStage || result.ExitCode != 0) {
				disposition = agentErrorNone
			}
		} else {
			reason, disposition = scanClaudeSessionError(path, startedAt)
		}
		if disposition == agentErrorPause {
			return reason, metrics.ErrorKindSessionAPI, disposition
		}
		patternReason, matched := matchSessionFailurePatterns(path, isPi, startedAt, agentCfg.FailurePatterns)
		if matched {
			if !isPi && disposition == agentErrorStageFailure {
				return reason, metrics.ErrorKindSessionAPI, agentErrorPause
			}
			return patternReason, metrics.ErrorKindFailurePattern, agentErrorPause
		}
		if disposition == agentErrorStageFailure {
			return reason, metrics.ErrorKindSessionAPI, disposition
		}
		return "", "", agentErrorNone
	}

	if result.FailurePattern != nil {
		return fmt.Sprintf("output matched failure pattern %q", *result.FailurePattern), metrics.ErrorKindFailurePattern, agentErrorPause
	}
	if len(agentCfg.FailurePatterns) > 0 && params.LogFile != "" {
		if content, err := currentRunLog(params.LogFile, logStart); err == nil && content != "" {
			if reason, ok := matchFailurePatterns(content, agentCfg.FailurePatterns); ok {
				return reason, metrics.ErrorKindFailurePattern, agentErrorPause
			}
		}
	}
	return "", "", agentErrorNone
}

func matchSessionFailurePatterns(path string, isPi bool, startedAt time.Time, patterns []string) (string, bool) {
	var remaining []*regexp.Regexp
	for _, pattern := range patterns {
		if re, err := regexp.Compile(pattern); err == nil {
			remaining = append(remaining, re)
		}
	}
	if len(remaining) == 0 {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()

	// Keep the first configured matching pattern, not the earliest match in
	// the session. A later text run can only improve on the current match.
	// Even on a read error, matches in the already visited prefix are valid.
	var matched *regexp.Regexp
	_ = logfmt.ScanAssistantText(f, isPi, startedAt, func(text string) bool {
		for i, re := range remaining {
			if re.MatchString(text) {
				matched = re
				remaining = remaining[:i]
				break
			}
		}
		return len(remaining) > 0
	})
	if matched == nil {
		return "", false
	}
	return fmt.Sprintf("output matched failure pattern %q", matched.String()), true
}

// currentRunLog excludes output appended by earlier attempts.
func currentRunLog(path string, start int64) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if start > 0 {
		if start >= int64(len(data)) {
			return "", nil
		}
		return string(data[start:]), nil
	}
	return string(data), nil
}

// fileSize returns the size of path, or 0 if it does not exist or cannot be
// stat'd (e.g. the log file has not been created yet).
func fileSize(path string) int64 {
	if path == "" {
		return 0
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// newestFile returns the path with the latest modification time, breaking ties
// on the name. Paths that cannot be stat'd are treated as oldest.
func newestFile(paths []string) string {
	var best string
	var bestTime time.Time
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		mt := fi.ModTime()
		if best == "" || mt.After(bestTime) || (mt.Equal(bestTime) && p > best) {
			best, bestTime = p, mt
		}
	}
	if best == "" && len(paths) > 0 {
		return paths[len(paths)-1]
	}
	return best
}

// newSessionID generates a UUID v4 string for Claude session identification.
func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func defaultLockPath() string {
	return filepath.Join(filepath.Dir(config.DefaultConfigPath()), "lock")
}

func expandTilde(path string) string {
	return config.ExpandTilde(path)
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func fieldValue(fields []pipeline.FieldUpdate, key string) any {
	for _, f := range fields {
		if f.Key == key {
			return f.Value
		}
	}
	return nil
}

// tailLogBytes is the maximum number of bytes read from the end of an agent
// log file when capturing diagnostic output.
const tailLogBytes = 4096

// tailFile reads up to tailLogBytes from the end of a file and returns it as a
// trimmed string. Returns empty string on any error.
func tailFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return ""
	}

	offset := max(info.Size()-tailLogBytes, 0)
	if _, err := f.Seek(offset, 0); err != nil {
		return ""
	}

	buf := make([]byte, info.Size()-offset)
	n, _ := f.Read(buf)
	return strings.TrimSpace(string(buf[:n]))
}
