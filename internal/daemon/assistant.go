package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

//go:embed assistant_extension.js
var assistantExtensionJS string

// The embedded source holds two independent Pi entry points. Load only one
// in a process: bot tools never run through the ordinary chat hook.
const assistantBotExtensionMarker = "\n// --- bot adapter ---\n"

// assistantMaxConcurrent bounds assistant turns across every thread. It is
// deliberately not max_concurrent_agents: a turn answers a person waiting at
// the pane, and it must neither wait behind the pipeline nor take a worker slot
// away from it.
const assistantMaxConcurrent = 2

// assistantStopWait bounds how long deleting a thread waits for its in-flight
// turn to end. A timeout leaves the directory intact and returns busy.
const assistantStopWait = 5 * time.Second

// assistantGateTimeout is how long a parked write waits for a person before it
// is refused. Past it the agent is told the change was skipped, which is a
// state it can report, rather than being left blocked for the whole turn.
const assistantGateTimeout = 5 * time.Minute

// assistantHookTimeout is what the claude PreToolUse hook is given, in seconds.
// It has to outlast a parked write, or claude kills the hook before the person
// has answered and the answer lands on a call that is already gone.
const assistantHookTimeout = 360

// Environment variables one turn's agent is given so its own tool calls reach
// this daemon rather than editing ticket files behind its back, and so the gate
// can tell its calls from an unrelated local process's.
const (
	assistantURLEnv    = "KONTORA_URL"
	assistantTokenEnv  = "KONTORA_TOKEN"
	assistantThreadEnv = "KONTORA_ASSISTANT_THREAD"
	assistantNonceEnv  = "KONTORA_ASSISTANT_NONCE"
)

// TurnSpawner runs one assistant turn and returns the agent's stdout. It is a
// seam of its own, modelled on FinalSummarySpawner, for the same reason: a turn
// is a headless subprocess with no tmux window, no stage log and no live run,
// and tests drive it without a real agent binary.
type TurnSpawner func(ctx context.Context, p TurnParams) (string, error)

// TurnParams carries the inputs for one turn.
type TurnParams struct {
	Binary  string
	Args    []string
	Dir     string
	Env     map[string]string
	Timeout time.Duration
	// LogFile captures stdout, so a turn that produced nothing useful can still
	// be looked at afterwards.
	LogFile string
	// ThreadID and Kind let a test spawner write a canned session file where
	// the reader will look for it. Kind also names the wire format stdout
	// carries.
	ThreadID string
	Kind     string
	// Stream receives the message the agent is writing. A callback seam rather
	// than an io.Writer, so a test spawner needs no stdout JSON of its own.
	Stream assistant.StreamHandler
}

// WithTurnSpawner overrides the default assistant turn runner.
func WithTurnSpawner(fn TurnSpawner) Option {
	return func(d *Daemon) { d.turnSpawner = fn }
}

// assistantState is the daemon's assistant bookkeeping. One turn runs per
// thread at a time, because the agent session it resumes cannot take two.
type assistantState struct {
	// lifecycle serializes preparation/admission, deletion and shutdown. Never
	// acquire it while holding d.mu or mu. Turn completion must not acquire it:
	// deletion holds it while joining the turn.
	lifecycle sync.Mutex
	mu        sync.Mutex
	closed    bool
	// running maps a thread id to the cancel of its in-flight turn.
	running map[string]context.CancelFunc
	// nonces maps a thread id to the secret this turn's agent was given.
	nonces map[string]string
	// done maps a thread id to a channel closed when its turn goroutine has let
	// go of the thread directory.
	done map[string]chan struct{}
	gate *assistant.Gate
	sem  chan struct{}
	// gateLog collects what the gate answered for the turn in flight, per
	// thread, so the turn record carries the audit trail.
	gateLog map[string][]assistant.GateRecord
	// live holds the text each thread's agent is typing right now.
	live         *assistant.LiveText
	activity     map[string]assistantActivityStamp
	nextActivity uint64
	readKey      [32]byte
}

type assistantActivityStamp struct {
	revision    uint64
	running     bool
	ready       bool
	sessionSeen bool
	boundary    *assistantTranscriptBoundary
}

type assistantTranscriptBoundary struct {
	path       string
	file       os.FileInfo
	events     int
	prefix     string
	preSession bool
}

func (a *assistantState) sampleActivity(id string) (assistantActivityStamp, assistant.Partial) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activity[id], a.live.Snapshot(id)
}

func (a *assistantState) activityMatchesLocked(id string, stamp assistantActivityStamp, partial assistant.Partial) bool {
	return a.activity[id].revision == stamp.revision && a.live.Snapshot(id).Turn == partial.Turn
}

func newAssistantState() *assistantState {
	a := &assistantState{
		running:  make(map[string]context.CancelFunc),
		nonces:   make(map[string]string),
		done:     make(map[string]chan struct{}),
		gate:     assistant.NewGate(assistantGateTimeout),
		sem:      make(chan struct{}, assistantMaxConcurrent),
		gateLog:  make(map[string][]assistant.GateRecord),
		live:     assistant.NewLiveText(),
		activity: make(map[string]assistantActivityStamp),
	}
	_, _ = rand.Read(a.readKey[:])
	return a
}

// claim takes both the thread's slot and one of the global ones. The two
// refusals are told apart: a thread already running a turn and a daemon at its
// global cap are different things to say to someone who just pressed send.
func (a *assistantState) claim(threadID, nonce string, cancel context.CancelFunc) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return fmt.Errorf("%w: assistant admission is closed", web.ErrAssistantBusy)
	}
	if _, busy := a.running[threadID]; busy {
		return web.ErrAssistantBusy
	}
	select {
	case a.sem <- struct{}{}:
	default:
		return web.ErrAssistantAtCapacity
	}
	a.nextActivity++
	stamp := a.activity[threadID]
	stamp.revision, stamp.running, stamp.ready = a.nextActivity, true, false
	a.activity[threadID] = stamp
	a.running[threadID] = cancel
	a.nonces[threadID] = nonce
	a.done[threadID] = make(chan struct{})
	delete(a.gateLog, threadID)
	return nil
}

func (a *assistantState) release(threadID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, held := a.running[threadID]
	if !held {
		return
	}
	// Cleanup is part of ownership, not something an old turn can do after
	// exposing its slot to a new turn (or signaling deletion to proceed).
	a.gate.Clear(threadID)
	a.live.End(threadID)
	a.nextActivity++
	stamp := a.activity[threadID]
	stamp.revision, stamp.running, stamp.ready = a.nextActivity, false, true
	a.activity[threadID] = stamp
	done := a.done[threadID]
	delete(a.running, threadID)
	delete(a.nonces, threadID)
	delete(a.done, threadID)
	// Whatever the turn record did not take is from a gate call that outlived
	// the turn, and belongs to nothing.
	delete(a.gateLog, threadID)
	<-a.sem
	if done != nil {
		close(done)
	}
}

func (a *assistantState) isRunning(threadID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.running[threadID]
	return ok
}

// stop cancels a thread's in-flight turn. The goroutine running it releases the
// slot on its way out.
func (a *assistantState) stop(threadID string) bool {
	a.mu.Lock()
	cancel, ok := a.running[threadID]
	a.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

// stopAndWait cancels a thread's turn and waits for the goroutine running it to
// let go, so a caller that is about to remove the thread directory does not race
// the turn writing its log back into it. The wait is bounded: a spawner that
// ignores its context must not hold the request open.
func (a *assistantState) stopAndWait(threadID string, timeout time.Duration) bool {
	a.mu.Lock()
	cancel, ok := a.running[threadID]
	done := a.done[threadID]
	a.mu.Unlock()
	if !ok {
		return true
	}
	cancel()
	if done == nil {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// stopAll cancels every in-flight turn. A turn runs on a context of its own
// rather than the daemon's, so that a config reload cannot kill one mid-answer;
// shutdown therefore has to end them explicitly, or the wait for background
// work would sit out the whole assistant timeout.
func (a *assistantState) stopAll() {
	a.lifecycle.Lock()
	a.mu.Lock()
	a.closed = true
	cancels := make([]context.CancelFunc, 0, len(a.running))
	for _, cancel := range a.running {
		cancels = append(cancels, cancel)
	}
	a.mu.Unlock()
	a.lifecycle.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// nonceMatches reports whether a gate call carries the secret this thread's
// current turn was started with. It identifies gate questions, not human approvals.
func (a *assistantState) nonceMatches(threadID, nonce string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	want, ok := a.nonces[threadID]
	return ok && want != "" && want == nonce
}

// assistantStore returns the thread store for the config in effect. It is built
// per call rather than held, so a reload that moves logs_dir is followed.
func (d *Daemon) assistantStore(cfg *config.Config) *assistant.Store {
	return assistant.NewStore(filepath.Join(expandTilde(cfg.LogsDir), "assistant"))
}

// assistantThreadStore is the sole resolver for thread artifacts, sessions,
// evidence and hook lookups.
func (d *Daemon) assistantThreadStore(cfg *config.Config, id string) *assistant.Store {
	if assistant.IsBotID(id) {
		return d.botChatStore(cfg)
	}
	if strings.HasPrefix(id, "k") {
		root := filepath.Join(d.companionRoot(cfg.LogsDir), "assistant")
		// Agents run in the thread cwd, not necessarily the daemon cwd. Both
		// runtimes must receive an absolute session location for relative logs_dir.
		if absolute, err := filepath.Abs(root); err == nil {
			root = absolute
		}
		return assistant.NewStore(root)
	}
	return d.assistantStore(cfg)
}

// assistantAgent resolves the configured assistant agent, or reports that the
// section names none.
func assistantAgent(cfg *config.Config) (config.Agent, error) {
	if !cfg.Assistant.Enabled() {
		return config.Agent{}, web.ErrAssistantDisabled
	}
	agentCfg, ok := cfg.Agents[cfg.Assistant.Agent]
	if !ok {
		return config.Agent{}, fmt.Errorf("%w: agent %q is not defined", web.ErrAssistantDisabled, cfg.Assistant.Agent)
	}
	if agentCfg.Kind() == "" {
		return config.Agent{}, fmt.Errorf("%w: agent %q runs %s, and the assistant only supports claude and pi", web.ErrAssistantDisabled, cfg.Assistant.Agent, agentCfg.Binary)
	}
	return agentCfg, nil
}

// assistantThreadAgent resolves the agent one thread runs on. A thread is one
// agent session, so it keeps running on the agent it was created with: pointing
// assistant.agent somewhere else must not resume a claude session with pi, which
// would start a fresh session while the pane still read the old transcript.
func assistantThreadAgent(cfg *config.Config, thread assistant.Thread) (config.Agent, error) {
	if !cfg.Assistant.Enabled() {
		return config.Agent{}, web.ErrAssistantDisabled
	}
	agentCfg, ok := cfg.Agents[thread.Agent]
	if !ok {
		return config.Agent{}, fmt.Errorf("%w: this chat runs on agent %q, which is no longer defined; start a new chat", web.ErrAssistantStale, thread.Agent)
	}
	if agentCfg.Kind() != thread.Kind {
		return config.Agent{}, fmt.Errorf("%w: this chat runs on %s, and agent %q now runs %s; start a new chat", web.ErrAssistantStale, thread.Kind, thread.Agent, agentCfg.Binary)
	}
	return agentCfg, nil
}

// AssistantConfig reports whether the assistant can start turns.
func (d *Daemon) AssistantConfig() web.AssistantConfigInfo {
	cfg := d.config()
	agentCfg, err := assistantAgent(cfg)
	if err != nil {
		// A config that names an agent and still fails says why; one that names
		// none says what to set, because there is nothing wrong to report.
		hint := "Set assistant.agent to one of your claude or pi agents to use the assistant."
		if cfg.Assistant.Enabled() {
			hint = err.Error()
		}
		return web.AssistantConfigInfo{Enabled: false, Hint: hint}
	}
	if err := d.checkAssistantConnection(); err != nil {
		return web.AssistantConfigInfo{Hint: err.Error()}
	}
	return web.AssistantConfigInfo{
		Enabled:  true,
		Agent:    cfg.Assistant.Agent,
		Kind:     agentCfg.Kind(),
		Model:    cfg.Assistant.Model,
		Autonomy: cfg.Assistant.Autonomy,
		Workdir:  expandTilde(cfg.Assistant.Workdir),
	}
}

// ListAssistantThreads returns the chat history, most recently used first.
func (d *Daemon) ListAssistantThreads() ([]web.AssistantThreadInfo, error) {
	cfg := d.config()
	threads, err := d.assistantStore(cfg).List()
	if err != nil {
		return nil, err
	}
	companions, err := d.assistantThreadStore(cfg, "k").List()
	if err != nil {
		d.log.Warn("listing companion chats failed", "err", err)
	}
	threads = append(threads, companions...)
	slices.SortFunc(threads, func(a, b assistant.Thread) int {
		if cmp := b.UpdatedAt.Compare(a.UpdatedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	out := make([]web.AssistantThreadInfo, 0, len(threads))
	for _, t := range threads {
		if t.Purpose != assistant.PurposeBot {
			row := d.assistantThreadInfo(t, nil)
			row.Unread = d.chatUnreadSummary(cfg, t, nil)
			out = append(out, row)
		}
	}
	return out, nil
}

// CreateAssistantThread opens a chat. Its agent, model and working directory
// are fixed here: a thread is one agent session, and claude keys its session
// files by working directory, so neither can move between turns.
func (d *Daemon) CreateAssistantThread(req web.CreateAssistantThreadRequest) (web.AssistantThreadInfo, error) {
	return d.createAssistantThread(req, false)
}

// createCompanionThread is server-only: clients cannot choose a thread purpose.
func (d *Daemon) createCompanionThread() (web.AssistantThreadInfo, error) {
	return d.createAssistantThread(web.CreateAssistantThreadRequest{Autonomy: config.AutonomyRead}, true)
}

func (d *Daemon) createAssistantThread(req web.CreateAssistantThreadRequest, companionRequest bool) (web.AssistantThreadInfo, error) {
	d.assistant.lifecycle.Lock()
	defer d.assistant.lifecycle.Unlock()
	return d.createAssistantThreadLocked(req, companionRequest)
}

func (d *Daemon) createAssistantThreadLocked(req web.CreateAssistantThreadRequest, companionRequest bool) (web.AssistantThreadInfo, error) {
	d.assistant.mu.Lock()
	closed := d.assistant.closed
	d.assistant.mu.Unlock()
	if closed {
		return web.AssistantThreadInfo{}, web.ErrAssistantBusy
	}
	cfg := d.config()
	agentCfg, err := assistantAgent(cfg)
	if err != nil {
		return web.AssistantThreadInfo{}, err
	}
	autonomy := req.Autonomy
	if !slices.Contains(config.Autonomies, autonomy) {
		autonomy = cfg.Assistant.Autonomy
	}
	now := time.Now().UTC()
	thread := assistant.Thread{
		ID:        assistant.NewID(),
		Title:     "New chat",
		CreatedAt: now,
		UpdatedAt: now,
		Agent:     cfg.Assistant.Agent,
		Kind:      agentCfg.Kind(),
		Model:     cfg.Assistant.Model,
		Effort:    cfg.Assistant.Effort,
		Cwd:       expandTilde(cfg.Assistant.Workdir),
		Autonomy:  autonomy,
	}
	if companionRequest {
		thread.ID = assistant.NewCompanionID()
		thread.Purpose = assistant.PurposeCompanion
		thread.Autonomy = config.AutonomyRead
	}
	if err := d.assistantThreadStore(cfg, thread.ID).Save(thread); err != nil {
		return web.AssistantThreadInfo{}, err
	}
	return d.assistantThreadInfo(thread, []web.AssistantMessage{}), nil
}

// GetAssistantThread returns one thread with the messages posted to it.
func (d *Daemon) GetAssistantThread(id string) (web.AssistantThreadInfo, error) {
	if assistant.IsBotID(id) {
		return web.AssistantThreadInfo{}, web.ErrAssistantNotFound
	}
	cfg := d.config()
	store := d.assistantThreadStore(cfg, id)
	thread, err := store.Load(id)
	if err != nil {
		return web.AssistantThreadInfo{}, assistantErr(err)
	}
	info := d.assistantThreadInfo(thread, assistantMessages(store, thread))
	info.Evidence = d.companionEvidenceInfo(id)
	return info, nil
}

// DeleteAssistantThread drops a thread and its transcript.
func (d *Daemon) DeleteAssistantThread(id string) error {
	return d.deleteAssistantThread(id, assistantStopWait)
}

func (d *Daemon) deleteAssistantThread(id string, timeout time.Duration) error {
	if assistant.IsBotID(id) {
		return web.ErrAssistantNotFound
	}
	d.assistant.lifecycle.Lock()
	defer d.assistant.lifecycle.Unlock()
	if !d.assistant.stopAndWait(id, timeout) {
		return web.ErrAssistantBusy
	}
	d.assistant.mu.Lock()
	d.assistant.live.Clear(id)
	d.assistant.nextActivity++
	d.assistant.activity[id] = assistantActivityStamp{revision: d.assistant.nextActivity}
	d.assistant.mu.Unlock()
	if err := d.assistantThreadStore(d.config(), id).Delete(id); err != nil {
		return assistantErr(err)
	}
	d.broadcastChatUpdated()
	return nil
}

// StopAssistantTurn cancels the turn a thread is running.
func (d *Daemon) StopAssistantTurn(id string) error {
	if _, err := d.assistantThreadStore(d.config(), id).Load(id); err != nil {
		return assistantErr(err)
	}
	d.assistant.stop(id)
	return nil
}

// AssistantActivity returns the thread's transcript as the same tape a ticket
// run's activity tab reads, sliced at the caller's cursor and never past the
// point the agent may still rewrite. Any write waiting on the person rides the
// same response, so one poll drives the tool rows and the proposal card.
func (d *Daemon) AssistantActivity(q web.AssistantActivityQuery) (web.AssistantActivityInfo, error) {
	stamp, partial := d.assistant.sampleActivity(q.ID)
	if stamp.running && !stamp.ready {
		return web.AssistantActivityInfo{}, web.ErrAssistantActivityUnavailable
	}
	cfg := d.config()
	store := d.assistantThreadStore(cfg, q.ID)
	thread, err := store.Load(q.ID)
	if err != nil {
		if errors.Is(err, assistant.ErrThreadNotFound) {
			return web.AssistantActivityInfo{}, assistantErr(err)
		}
		return web.AssistantActivityInfo{}, fmt.Errorf("%w: %v", web.ErrAssistantActivityUnavailable, err)
	}

	info := web.AssistantActivityInfo{Running: stamp.running}
	if pending, ok := d.assistant.gate.Pending(q.ID); ok {
		info.Gate = &pending
	}
	if q.BadgeOnly {
		d.assistant.mu.Lock()
		current := d.assistant.activityMatchesLocked(q.ID, stamp, partial)
		d.assistant.mu.Unlock()
		if !current {
			return web.AssistantActivityInfo{}, web.ErrAssistantActivityUnavailable
		}
		data, _ := json.Marshal(info)
		info.ETag = web.ContentETag(data, "-badge")
		info.NotModified = info.ETag == q.IfNoneMatch
		return info, nil
	}
	info.Evidence = d.companionEvidenceInfo(q.ID)
	info.Autonomy = thread.Autonomy
	info.Messages = assistantMessages(store, thread)
	info.Submissions = botSubmissionTurns(thread)
	info.Partial = partial.Text
	info.PartialGen = partial.Gen
	info.PartialTool = partial.Tool

	tape, path, version, err := d.readCurrentChatTape(cfg, thread, stamp)
	if err != nil {
		return web.AssistantActivityInfo{}, err
	}
	landed := false
	if info.Partial != "" && version != "" && stamp.boundary != nil {
		if suffix, ok := stamp.boundary.suffix(path, tape); ok {
			landed = assistantPartialLanded(suffix, info.Partial, partial.Sealed, partial.Truncated)
		}
	}
	version, err = d.prependBotHistory(cfg, thread, &tape, version)
	if err != nil {
		return web.AssistantActivityInfo{}, fmt.Errorf("%w: %v", web.ErrAssistantActivityUnavailable, err)
	}
	d.enrichChatActivity(store, thread, tape, &info)
	// Turn admission and suppression share this lock. No disk reads run under it.
	d.assistant.mu.Lock()
	if !d.assistant.activityMatchesLocked(q.ID, stamp, partial) {
		d.assistant.mu.Unlock()
		return web.AssistantActivityInfo{}, web.ErrAssistantActivityUnavailable
	}
	if path != "" && !stamp.sessionSeen {
		d.assistant.nextActivity++
		stamp.revision, stamp.sessionSeen = d.assistant.nextActivity, true
		d.assistant.activity[q.ID] = stamp
	}
	if landed {
		if partial.Sealed {
			d.assistant.live.Suppress(q.ID, partial.Turn, partial.Gen)
		}
		info.Partial = ""
		info.PartialTool = ""
	}
	d.assistant.mu.Unlock()
	info.ETag = assistantETag(version, thread.Turns, info)
	if info.ETag != "" && info.ETag == q.IfNoneMatch {
		return web.AssistantActivityInfo{NotModified: true, ETag: info.ETag}, nil
	}
	info.Tape = &tape
	info.Offset = tape.SliceAt(transcriptAfter(q.After, q.IfNoneMatch, version))
	return info, nil
}

func (d *Daemon) readCurrentChatTape(cfg *config.Config, thread assistant.Thread, stamp assistantActivityStamp) (tape logfmt.Tape, path, version string, err error) {
	preSession := !stamp.sessionSeen && ((thread.Turns == 0 && thread.SessionID == "") ||
		(stamp.boundary != nil && stamp.boundary.preSession) || thread.Purpose == assistant.PurposeBot)
	path, err = d.assistantSessionPathStrict(cfg, thread)
	// A new thread can precede its agent's session directory.
	if err != nil && (!preSession || !assistantMissingSessionDir(err, thread)) {
		return tape, "", "", fmt.Errorf("%w: %v", web.ErrAssistantActivityUnavailable, err)
	}
	isPi := thread.Kind == config.AgentKindPi
	if path == "" {
		if !preSession {
			return tape, "", "", web.ErrAssistantActivityUnavailable
		}
		return emptyTape(isPi), "", "empty", nil
	}
	tape, version, err = d.transcripts.read(path, isPi)
	if err != nil {
		return tape, "", "", fmt.Errorf("%w: %v", web.ErrAssistantActivityUnavailable, err)
	}
	return tape, path, version, nil
}

// assistantPartialLanded reads the tape, so it assumes nothing about the order
// claude writes its stdout lines in. A sealed block also matches a tape entry
// that merely starts with it, covering whitespace the API strips and a cut-off
// at PartialMax; a live one is matched exactly, or a message repeating the last
// one's opening characters would blank for its first frames.
func assistantPartialLanded(tape logfmt.Tape, partial string, sealed, truncated bool) bool {
	if partial == "" {
		return false
	}
	for _, ev := range slices.Backward(tape.Events) {
		if ev.Kind != "text" {
			continue
		}
		text := ev.Text
		if text == partial {
			return true
		}
		if !sealed || !strings.HasPrefix(text, partial) {
			return false
		}
		// The tail decides. Padding or a cut-off at PartialMax is the same
		// message; anything else is an earlier one that happens to open the
		// same way, and suppressing on it would lose the reply for good.
		return truncated || strings.TrimSpace(text[len(partial):]) == ""
	}
	return false
}

// AssistantPartial answers from memory while the thread has anything to report:
// the stream reads it ten times a second, and a thread.json read at that rate is
// what the stream exists to avoid. Only a thread with no buffer is looked up on
// disk, to tell one that has said nothing from one that does not exist.
func (d *Daemon) AssistantPartial(id string) (web.AssistantPartialInfo, error) {
	p := d.assistant.live.Snapshot(id)
	if !p.Present {
		if _, err := d.assistantThreadStore(d.config(), id).Load(id); err != nil {
			return web.AssistantPartialInfo{}, assistantErr(err)
		}
	}
	return web.AssistantPartialInfo{
		Running: d.assistant.isRunning(id),
		Gen:     p.Gen,
		Text:    p.Text,
		Tool:    p.Tool,
		Sealed:  p.Sealed,
	}, nil
}

func assistantETag(base string, turns int, info web.AssistantActivityInfo) string {
	if base == "" {
		return ""
	}
	info.Tape = nil
	info.Offset = 0
	info.ETag = ""
	info.NotModified = false
	data, _ := json.Marshal(info)
	return web.ContentETag(fmt.Appendf(data, "|%s|turns=%d", base, turns), transcriptSuffix(base))
}

// assistantSessionPath locates the JSONL this thread's agent writes to. A
// claude thread's lives in claude's own config directory, which the agent
// environment names; a pi thread's lives under the thread directory.
func (d *Daemon) assistantSessionPath(cfg *config.Config, thread assistant.Thread) string {
	path, _ := d.assistantSessionPathLookup(cfg, thread, false)
	return path
}

func (d *Daemon) assistantSessionPathStrict(cfg *config.Config, thread assistant.Thread) (string, error) {
	return d.assistantSessionPathLookup(cfg, thread, true)
}

func (d *Daemon) assistantSessionPathLookup(cfg *config.Config, thread assistant.Thread, strict bool) (string, error) {
	if thread.SessionID == "" && (thread.Kind == config.AgentKindClaude || thread.Purpose == assistant.PurposeBot) {
		return "", nil
	}
	var claudeConfigDir string
	if agentCfg, ok := cfg.Agents[thread.Agent]; ok {
		claudeConfigDir = session.ClaudeConfigDir(agentEnv(cfg, agentCfg, d.configPath, thread.Agent, "", ""))
	} else {
		claudeConfigDir = session.ClaudeConfigDir(nil)
	}
	if thread.Kind == config.AgentKindClaude {
		switch thread.Purpose {
		case assistant.PurposeCompanion:
			claudeConfigDir = d.companionClaudeDir(cfg, thread.ID)
		case assistant.PurposeBot:
			claudeConfigDir = d.botClaudeDir(cfg, thread.ID)
		}
	}
	piDir, err := assistantPiSessionDir(d.assistantThreadStore(cfg, thread.ID), thread)
	if err != nil {
		return "", err
	}
	if strict {
		return assistant.SessionPathStrict(thread.Kind, thread.SessionID, claudeConfigDir, piDir)
	}
	return assistant.SessionPath(thread.Kind, thread.SessionID, claudeConfigDir, piDir), nil
}

func assistantMissingSessionDir(err error, thread assistant.Thread) bool {
	var pe *os.PathError
	if !errors.As(err, &pe) || !errors.Is(err, os.ErrNotExist) || pe.Op != "open" {
		return false
	}
	base := filepath.Base(pe.Path)
	isBotPiDir := thread.Purpose == assistant.PurposeBot && thread.Kind == config.AgentKindPi && base == thread.SessionID
	if base != "projects" && base != "pi-sessions" && !isBotPiDir {
		return false
	}
	// A broken directory symlink is unavailable, even before the first session.
	_, statErr := os.Lstat(pe.Path)
	return errors.Is(statErr, os.ErrNotExist)
}

func assistantTranscriptPrefix(events []logfmt.Event) string {
	data, _ := json.Marshal(events)
	return web.ContentETag(data, "")
}

func (b *assistantTranscriptBoundary) suffix(path string, tape logfmt.Tape) (logfmt.Tape, bool) {
	if b.path == "" {
		return tape, b.preSession
	}
	st, err := os.Stat(path)
	if err != nil || path != b.path || !os.SameFile(b.file, st) || len(tape.Events) < b.events {
		return logfmt.Tape{}, false
	}
	if assistantTranscriptPrefix(tape.Events[:b.events]) != b.prefix {
		return logfmt.Tape{}, false
	}
	tape.Events = tape.Events[b.events:]
	return tape, true
}

// The boundary excludes earlier replies, including replies with identical text.
// If discovery or parsing fails, the turn keeps its live text without suppression.
func (d *Daemon) assistantTurnBoundary(cfg *config.Config, thread assistant.Thread) *assistantTranscriptBoundary {
	previous, _ := d.assistant.sampleActivity(thread.ID)
	preSession := !previous.sessionSeen && ((thread.Turns == 0 && thread.SessionID == "") ||
		(previous.boundary != nil && previous.boundary.preSession) || thread.Purpose == assistant.PurposeBot)
	path, err := d.assistantSessionPathStrict(cfg, thread)
	if path == "" && (err == nil || (preSession && assistantMissingSessionDir(err, thread))) {
		if preSession {
			return &assistantTranscriptBoundary{preSession: true}
		}
		return nil
	}
	if err != nil {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	tape, version, err := d.transcripts.read(path, thread.Kind == config.AgentKindPi)
	if err != nil || version == "" {
		return nil
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(st, after) || st.Size() != after.Size() || !st.ModTime().Equal(after.ModTime()) {
		return nil
	}
	return &assistantTranscriptBoundary{path: path, file: st, events: len(tape.Events), prefix: assistantTranscriptPrefix(tape.Events)}
}

// PostAssistantMessage starts a turn. It returns as soon as the subprocess is
// under way: the reply arrives through the activity poll, not this response.
func (d *Daemon) PostAssistantMessage(id string, req web.AssistantMessageRequest) error {
	if req.Source != "" && req.Source != "primary" {
		return fmt.Errorf("%w: secondary ticket context is not supported by the assistant", web.ErrInvalidState)
	}
	return d.postAssistantMessage(id, req, false)
}

func (d *Daemon) postAssistantMessage(id string, req web.AssistantMessageRequest, companionRequest bool) error {
	return d.postAssistantMessagePrepared(id, req, companionRequest, nil)
}

// postAssistantMessagePrepared lets the server persist captured evidence after
// claiming the thread but before metadata save/spawn. Preparation must not take
// lifecycle again. Failure releases ownership without admitting a model turn.
func (d *Daemon) postAssistantMessagePrepared(id string, req web.AssistantMessageRequest, companionRequest bool, prepare func(*assistant.Store, assistant.Thread, *web.AssistantMessageRequest) error) error {
	d.assistant.lifecycle.Lock()
	defer d.assistant.lifecycle.Unlock()
	return d.postAssistantMessagePreparedLocked(id, req, companionRequest, prepare)
}

func (d *Daemon) postAssistantMessagePreparedLocked(id string, req web.AssistantMessageRequest, companionRequest bool, prepare func(*assistant.Store, assistant.Thread, *web.AssistantMessageRequest) error) error {
	return d.postChatMessageLocked(d.config(), id, req, companionRequest, nil, "", prepare)
}

func (d *Daemon) postChatMessageLocked(cfg *config.Config, id string, req web.AssistantMessageRequest, companionRequest bool, botReq *web.BotMessageRequest, submissionDigest string, prepare func(*assistant.Store, assistant.Thread, *web.AssistantMessageRequest) error) error {
	bot := botReq != nil
	if !bot && assistant.IsBotID(id) {
		return web.ErrAssistantNotFound
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return fmt.Errorf("%w: the message is empty", web.ErrInvalidConfig)
	}
	store := d.assistantThreadStore(cfg, id)
	if err := d.checkAssistantConnection(); err != nil {
		return err
	}
	nonce, err := assistantNonce()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.assistant.claim(id, nonce, cancel); err != nil {
		cancel()
		return err
	}
	admitted := false
	defer func() {
		if !admitted {
			cancel()
			d.assistant.release(id)
		}
	}()
	// Claim before loading counters: a losing post never reads stale metadata
	// and cannot overwrite the winning turn's session, title or turn count.
	thread, err := store.Load(id)
	if err != nil {
		return assistantErr(err)
	}
	if (thread.Purpose == assistant.PurposeCompanion) != companionRequest {
		return fmt.Errorf("%w: companion messages require server-built evidence", web.ErrAssistantGateDenied)
	}
	if companionRequest && req.Autonomy != "" && req.Autonomy != config.AutonomyRead {
		return fmt.Errorf("%w: companion autonomy cannot be escalated", web.ErrAssistantGateDenied)
	}
	var agentCfg config.Agent
	var privateBotContext string
	var runContext *assistant.RunContext
	var rotate bool
	if bot {
		agentCfg, privateBotContext, rotate, err = d.configureBotChatTurn(cfg, &thread)
		if err == nil {
			req.Context, runContext, err = d.prepareBotRunContext(thread.BotID, *botReq)
		}
	} else {
		agentCfg, err = assistantThreadAgent(cfg, thread)
	}
	if err != nil {
		return err
	}
	if prepare != nil {
		if err := prepare(store, thread, &req); err != nil {
			return err
		}
	}
	if slices.Contains(config.Autonomies, req.Autonomy) {
		thread.Autonomy = req.Autonomy
	}
	var boundary *assistantTranscriptBoundary
	if rotate {
		boundary = &assistantTranscriptBoundary{preSession: true}
	} else {
		boundary = d.assistantTurnBoundary(cfg, thread)
	}
	if thread.SessionID == "" {
		thread.SessionID = newSessionID()
	}
	// The session file on disk decides, not the turn counter. A turn that dies
	// before the agent writes one leaves nothing to resume, and claude answers
	// -r on a session it never created with "No conversation found", which
	// would fail every later message in the thread.
	resume := !rotate && thread.Turns > 0 && d.assistantSessionPath(cfg, thread) != ""
	thread.Turns++
	if thread.Turns == 1 {
		thread.Title = assistant.Title(text)
	}
	thread.UpdatedAt = time.Now().UTC()

	scopedBotEnv, err := d.recordBotSubmission(ctx, cfg, &thread, botReq, nonce, submissionDigest, runContext)
	if err != nil {
		return err
	}
	// The admission receipt, context marker and session update share one durable write.
	if rotate {
		err = store.RotateBotSession(thread)
	} else {
		err = store.Save(thread)
	}
	if err != nil {
		return err
	}
	// Failed validation/preparation must not erase the previous streamed answer.
	d.assistant.mu.Lock()
	d.assistant.live.Start(id)
	d.assistant.nextActivity++
	stamp := d.assistant.activity[id]
	if rotate {
		stamp.sessionSeen = false
	}
	stamp.revision, stamp.ready, stamp.boundary = d.assistant.nextActivity, true, boundary
	d.assistant.activity[id] = stamp
	d.assistant.mu.Unlock()

	admitted = true
	d.broadcastChatUpdated()
	if bot {
		d.broadcastAutomationsUpdated()
	}
	d.background.Go(func() {
		defer cancel()
		d.runAssistantTurn(ctx, cfg, agentCfg, store, thread, text, req.Context, nonce, resume, privateBotContext, scopedBotEnv)
	})
	return nil
}

// assistantBoard describes the configured board as the lines the system brief
// renders. A section with nothing to state is left out rather than rendered
// empty: a board with no projects should not tell the agent it has none.
func assistantBoard(cfg *config.Config) []string {
	var lines []string

	if len(cfg.Pipelines) > 0 {
		names := slices.Sorted(maps.Keys(cfg.Pipelines))
		parts := make([]string, 0, len(names))
		for _, name := range names {
			if graph := cfg.Pipelines[name].Graph; graph != nil {
				parts = append(parts, fmt.Sprintf("%s (%s)", name, assistantGraph(graph)))
				continue
			}
			stages := make([]string, 0, len(cfg.Pipelines[name].Legacy))
			for _, step := range cfg.Pipelines[name].Legacy {
				stages = append(stages, step.Stage)
			}
			parts = append(parts, fmt.Sprintf("%s (%s)", name, strings.Join(stages, " -> ")))
		}
		lines = append(lines, "Pipelines: "+strings.Join(parts, ", "))
	}

	if len(cfg.Agents) > 0 {
		names := slices.Sorted(maps.Keys(cfg.Agents))
		parts := make([]string, 0, len(names))
		for _, name := range names {
			if name == cfg.DefaultAgent {
				name += " (default)"
			}
			parts = append(parts, name)
		}
		lines = append(lines, "Agents: "+strings.Join(parts, ", "))
	}

	if len(cfg.Statuses) > 0 {
		lines = append(lines, "Custom statuses: "+strings.Join(cfg.Statuses, ", "))
	}

	if len(cfg.Projects) > 0 {
		names := slices.Sorted(maps.Keys(cfg.Projects))
		parts := make([]string, 0, len(names))
		for _, name := range names {
			parts = append(parts, fmt.Sprintf("%s (%s)", name, cfg.Projects[name].Path))
		}
		lines = append(lines, "Projects: "+strings.Join(parts, ", "))
	}

	return lines
}

// Sorting keeps YAML reordering from changing the brief.
func assistantGraph(graph *config.WorkflowGraph) string {
	nodes := make([]string, 0, len(graph.Nodes))
	for _, node := range graph.Nodes {
		detail := node.Type
		switch node.Type {
		case "agent":
			detail += fmt.Sprintf(" stage=%s agent=%s", node.Stage, node.Agent)
			if len(node.Verdicts) > 0 {
				verdicts := slices.Clone(node.Verdicts)
				slices.Sort(verdicts)
				detail += fmt.Sprintf(" verdicts=%q", verdicts)
			}
			if node.Handoff == config.WorkflowHandoffPrevious {
				detail += " handoff=previous"
			}
			if node.Wake != nil {
				detail += fmt.Sprintf(" wake.max=%d", node.Wake.Max)
			}
		case "check":
			detail += fmt.Sprintf(" command=%q timeout=%s", node.Command, node.Timeout.Duration)
		case "action":
			detail += fmt.Sprintf(" mode=%s timeout=%s", node.Mode, node.Timeout.Duration)
		case "condition":
			if node.CommandCondition() {
				detail += fmt.Sprintf(" command=%q timeout=%s", node.Command, node.Timeout.Duration)
			} else if node.When != nil {
				operator, values := node.When.Comparison()
				if operator == "in" {
					operands := make([]string, 0, len(values))
					for _, value := range values {
						operands = append(operands, assistantConditionOperand(value))
					}
					detail += fmt.Sprintf(" %s in [%s]", node.When.Field, strings.Join(operands, ", "))
				} else if len(values) == 1 {
					detail += fmt.Sprintf(" %s %s %s", node.When.Field, operator, assistantConditionOperand(values[0]))
				}
			}
		case "wait":
			timeout := "none"
			if node.Timeout.Duration > 0 {
				timeout = node.Timeout.String()
			}
			detail += fmt.Sprintf(" mode=%s timeout=%s", node.Mode, timeout)
			if node.Mode == "deployment" {
				detail += fmt.Sprintf(" environment=%q", node.Environment)
			} else if ticket.IsPluginWaitKind(node.Mode) {
				poll := "default"
				if node.Poll != nil {
					poll = node.Poll.String()
				}
				detail += " poll=" + poll
			}
		case "loop":
			detail += fmt.Sprintf(" max=%d", node.Max)
		case "end":
			detail += " status=" + node.Status
		}
		nodes = append(nodes, fmt.Sprintf("%s [%s]", node.ID, detail))
	}
	slices.Sort(nodes)
	edges := make([]string, 0, len(graph.Edges))
	for _, edge := range graph.Edges {
		edges = append(edges, fmt.Sprintf("%s.%s -> %s", edge.From.Node, edge.From.Port, edge.To))
	}
	slices.Sort(edges)
	return fmt.Sprintf("graph v%d entry=%s; nodes (unordered): %s; edges: %s", graph.Version, graph.Entry,
		strings.Join(nodes, ", "), strings.Join(edges, ", "))
}

func assistantConditionOperand(value any) string {
	if verdict, ok := value.(string); ok {
		return fmt.Sprintf("%q", verdict)
	}
	return fmt.Sprint(value)
}

// assistantCounts counts the tickets the daemon holds in memory, per status, in
// board order, then any other status a ticket carries. A status with no tickets
// is left out, so the line says what is there rather than listing zeroes.
func (d *Daemon) assistantCounts(cfg *config.Config) []string {
	counts := map[string]int{}
	d.mu.Lock()
	for _, ts := range d.tickets {
		counts[string(ts.ticket.Status)]++
	}
	d.mu.Unlock()

	order := append(slices.Clone(config.BoardStatusOrder), cfg.Statuses...)
	var extra []string
	for status := range counts {
		if !slices.Contains(order, status) {
			extra = append(extra, status)
		}
	}
	slices.Sort(extra)
	order = append(order, extra...)

	var lines []string
	for _, status := range order {
		if n := counts[status]; n > 0 {
			lines = append(lines, fmt.Sprintf("%d %s", n, status))
		}
	}
	return lines
}

// assistantPageLines splits the posted page context into the lines the brief
// renders. Blank lines are dropped, so a client that pads its payload does not
// pad the prompt.
func assistantPageLines(raw string) []string {
	var lines []string
	for line := range strings.SplitSeq(raw, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// runAssistantTurn spawns one headless agent process and records what it did.
func (d *Daemon) runAssistantTurn(ctx context.Context, cfg *config.Config, agentCfg config.Agent, store *assistant.Store, thread assistant.Thread, text, pageContext, nonce string, resume bool, privateBotContext string, scopedBotEnv map[string]string) {
	bot := thread.Purpose == assistant.PurposeBot
	defer func() {
		d.assistant.release(thread.ID)
		d.broadcastChatUpdated()
		if bot {
			d.broadcastAutomationsUpdated()
		}
	}()

	log := d.log.With("assistant_thread", thread.ID, "turn", thread.Turns)
	turn := assistant.Turn{N: thread.Turns, Text: text, Context: pageContext, StartedAt: time.Now().UTC()}

	finish := func(err error) {
		d.assistant.mu.Lock()
		defer d.assistant.mu.Unlock()
		turn.EndedAt = time.Now().UTC()
		turn.Gates = d.assistant.gateLog[thread.ID]
		delete(d.assistant.gateLog, thread.ID)
		if err != nil {
			turn.Error = err.Error()
			turn.ExitCode = 1
			log.Warn("assistant turn failed", "err", err)
		}
		// Reloaded first: a thread deleted while its turn ran is gone, and
		// writing the turn record would leave the directory behind.
		latest, loadErr := store.Load(thread.ID)
		if loadErr != nil {
			return
		}
		if err := store.AppendTurn(thread.ID, turn); err != nil {
			log.Warn("recording the assistant turn failed", "err", err)
		}
		latest.UpdatedAt = time.Now().UTC()
		if err := store.Save(latest); err != nil {
			log.Warn("updating the assistant thread failed", "err", err)
		}
	}

	spec := assistant.TurnSpec{Prompt: text, SessionID: thread.SessionID, Resume: resume}
	var env map[string]string
	if bot {
		var err error
		env, err = d.prepareBotChatRuntime(cfg, agentCfg, thread, scopedBotEnv, botChatPromptContext(privateBotContext, pageContext), &spec)
		if err != nil {
			finish(err)
			return
		}
		defer os.Remove(spec.BotToolFile)
		defer os.Remove(spec.BotPromptFile)
	} else {
		env = d.assistantEnv(cfg, agentCfg, thread, nonce)
		if thread.Purpose == assistant.PurposeCompanion && thread.Kind == config.AgentKindClaude {
			if err := d.prepareCompanionClaude(cfg, thread, env); err != nil {
				finish(err)
				return
			}
		}
		gateFile, err := d.writeAssistantGateFile(agentCfg.Kind(), env, nonce)
		if err != nil {
			finish(fmt.Errorf("writing the tool gate: %w", err))
			return
		}
		defer os.Remove(gateFile)
		spec.GateFile = gateFile
		spec.SystemPrompt = assistant.SystemPrompt(cfg.Assistant.Prompt, assistant.PromptData{
			Purpose:      thread.Purpose,
			Autonomy:     thread.Autonomy,
			Cwd:          thread.Cwd,
			TicketsDir:   expandTilde(cfg.TicketsDir),
			LogsDir:      expandTilde(cfg.LogsDir),
			WorktreesDir: expandTilde(cfg.WorktreesDir),
			Board:        assistantBoard(cfg),
			Counts:       d.assistantCounts(cfg),
			PageContext:  assistantPageLines(turn.Context),
		})
		if agentCfg.IsClaude() {
			// The ordinary Claude assistant runs in the tickets dir and needs
			// explicit access to logs and worktrees.
			spec.AddDirs = []string{expandTilde(cfg.LogsDir), expandTilde(cfg.WorktreesDir)}
		}
	}
	if agentCfg.IsPi() {
		dir, err := assistantPiSessionDir(store, thread)
		if err != nil {
			finish(err)
			return
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			finish(err)
			return
		}
		spec.SessionDir = dir
	}
	var stream assistant.StreamHandler
	if cfg.Assistant.StreamEnabled() {
		spec.Stream = true
		live, id := d.assistant.live, thread.ID
		current := func(fn func()) {
			d.assistant.mu.Lock()
			defer d.assistant.mu.Unlock()
			if d.assistant.nonces[id] == nonce && nonce != "" {
				fn()
			}
		}
		stream = assistant.StreamHandler{
			Block: func() { current(func() { live.Block(id) }) },
			Text:  func(delta string) { current(func() { live.Append(id, delta) }) },
			Tool:  func(name string) { current(func() { live.Tool(id, name) }) },
			Seal:  func() { current(func() { live.Seal(id) }) },
		}
		log.Debug("assistant turn asks for partial messages", "kind", agentCfg.Kind())
	}

	args, err := assistant.BuildArgs(agentCfg, thread.Model, thread.Effort, spec)
	if err != nil {
		finish(err)
		return
	}
	binary, err := d.agentLookup(agentCfg.Binary)
	if err != nil {
		finish(fmt.Errorf("agent %q: %w", thread.Agent, err))
		return
	}

	var logFile string
	if !bot {
		logFile, err = store.TurnLogPath(thread.ID, thread.Turns)
		if err != nil {
			finish(err)
			return
		}
	}
	run := func(args []string, stream assistant.StreamHandler) error {
		_, err := d.turnSpawner(ctx, TurnParams{
			Binary:   binary,
			Args:     args,
			Dir:      thread.Cwd,
			Env:      env,
			Timeout:  cfg.Assistant.Timeout.Duration,
			LogFile:  logFile,
			ThreadID: thread.ID,
			Kind:     agentCfg.Kind(),
			Stream:   stream,
		})
		return err
	}

	err = run(args, stream)
	if bot {
		finish(botChatRuntimeError(ctx, thread.Kind, err))
		return
	}
	// An agent that predates the flag rejects it before it reads the prompt, so
	// every turn would fail until someone found assistant.stream. The turn is
	// worth more than the streaming, so it is run again without it.
	streamFlag := assistant.StreamFlagFor(agentCfg.Kind())
	if err != nil && spec.Stream && ctx.Err() == nil && streamFlag != "" && strings.Contains(err.Error(), streamFlag) {
		log.Warn("this agent does not know the partial-message flag; running the turn without it",
			"kind", agentCfg.Kind(), "flag", streamFlag, "hint", "set assistant.stream: false to stop asking")
		spec.Stream = false
		retryArgs, buildErr := assistant.BuildArgs(agentCfg, thread.Model, thread.Effort, spec)
		if buildErr == nil {
			err = run(retryArgs, assistant.StreamHandler{})
		}
	}
	finish(err)
}

// botChatRuntimeError keeps raw runtime output out of logs and operator turn
// metadata because it can echo the private request.
func botChatRuntimeError(ctx context.Context, kind string, err error) error {
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return fmt.Errorf("%s bot runtime failed; check the runtime version, provider credentials and action endpoint", kind)
}

func (d *Daemon) companionClaudeDir(cfg *config.Config, id string) string {
	dir, _ := d.assistantThreadStore(cfg, id).Dir(id)
	return filepath.Join(dir, "claude")
}

// prepareCompanionClaude separates session storage from credentials. Modern
// Claude supports a secure-storage home independent of CLAUDE_CONFIG_DIR; an
// explicit empty value selects the default (unhashed) macOS Keychain identity.
// Preserve the original spelling, since the Keychain hashes that exact value.
func (d *Daemon) prepareCompanionClaude(cfg *config.Config, thread assistant.Thread, env map[string]string) error {
	original := claudeConfigEnv(env)
	dir := d.companionClaudeDir(cfg, thread.ID)
	if err := preparePrivateClaudeDir(dir, env); err != nil {
		return err
	}
	// OAuth metadata and settings-based apiKeyHelper/provider configuration
	// are separate from secure credentials. Seed private copies, never link
	// writable configuration or transcripts back into the general profile.
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	sourceDir := expandTilde(original)
	if sourceDir == "" {
		sourceDir = filepath.Join(home, ".claude")
	}
	for _, name := range []string{".claude.json", "settings.json"} {
		target := filepath.Join(dir, name)
		if _, err := os.Stat(target); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		data, err := os.ReadFile(filepath.Join(sourceDir, name))
		if errors.Is(err, os.ErrNotExist) && original == "" && name == ".claude.json" {
			data, err = os.ReadFile(filepath.Join(home, ".claude.json"))
		}
		if err == nil {
			if err := os.WriteFile(target, data, 0o600); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func claudeConfigEnv(env map[string]string) string {
	original, ok := env["CLAUDE_CONFIG_DIR"]
	if !ok {
		original = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	return original
}

func preparePrivateClaudeDir(dir string, env map[string]string) error {
	if _, ok := env["CLAUDE_SECURESTORAGE_CONFIG_DIR"]; !ok {
		if inherited, ok := os.LookupEnv("CLAUDE_SECURESTORAGE_CONFIG_DIR"); ok {
			env["CLAUDE_SECURESTORAGE_CONFIG_DIR"] = inherited
		} else {
			env["CLAUDE_SECURESTORAGE_CONFIG_DIR"] = claudeConfigEnv(env)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	env["CLAUDE_CONFIG_DIR"] = dir
	return nil
}

func (d *Daemon) checkAssistantConnection() error {
	if d.pocketIDConfigPath == "" {
		return nil
	}
	// Assistant callbacks use the daemon bearer, never the browser session.
	host, _, err := net.SplitHostPort(d.assistantCallbackAddr())
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return fmt.Errorf("%w: Pocket ID requires a running loopback listener for assistant callbacks; check web.host or web.listen_hosts, web.port, and the daemon log", web.ErrAssistantDisabled)
	}
	return nil
}

func (d *Daemon) assistantCallbackAddr() string {
	if addr := d.webAddr.Load(); addr != nil {
		return assistantLoopbackAddr(*addr)
	}
	return ""
}

// assistantEnv is the agent environment plus what the turn needs on top: the
// daemon's own address and token, so the agent's `kontora` calls go through the
// API the pane is watching rather than editing ticket files behind it, and the
// thread ID. Only Claude's separate hook process needs the nonce in its environment.
func (d *Daemon) assistantEnv(cfg *config.Config, agentCfg config.Agent, thread assistant.Thread, nonce string) map[string]string {
	// No ticket ID: the assistant drives the whole board on the user's behalf, so
	// the lifecycle verbs the stage guard refuses are exactly its job.
	env := agentEnv(cfg, agentCfg, d.configPath, thread.Agent, "", "")
	// An unset listener or token must not fall back to inherited connection settings.
	env[assistantURLEnv] = ""
	if addr := d.assistantCallbackAddr(); addr != "" {
		env[assistantURLEnv] = "http://" + addr
	}
	env[assistantTokenEnv] = d.webListenerToken()
	env[assistantThreadEnv] = thread.ID
	if agentCfg.Kind() == config.AgentKindClaude {
		env[assistantNonceEnv] = nonce
	} else {
		delete(env, assistantNonceEnv)
	}
	// A turn is exec'd directly, with no login shell to rebuild PATH the way
	// the tmux wrapper of a ticket run gets one.
	return withCommonPath(env)
}

// assistantLoopbackAddr rewrites a wildcard bind to loopback. The agent reaches
// the daemon over its own listener, and a Host header of 0.0.0.0 is neither
// loopback nor an allowed host, so with `web.host: 0.0.0.0` every gate call and
// every `kontora` call the agent makes would answer 403.
func assistantLoopbackAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || !web.UnspecifiedHost(host) {
		return addr
	}
	if strings.Contains(host, ":") {
		return net.JoinHostPort("::1", port)
	}
	return net.JoinHostPort("127.0.0.1", port)
}

// writeAssistantGateFile writes the per-turn file that routes the agent's tool
// calls through the gate: a settings JSON with a PreToolUse hook for claude, an
// extension registering a tool_call handler for pi. The caller removes it.
func (d *Daemon) writeAssistantGateFile(kind string, env map[string]string, nonce string) (string, error) {
	switch kind {
	case config.AgentKindClaude:
		self, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("locating the kontora binary the hook runs: %w", err)
		}
		hook := map[string]any{
			"hooks": map[string]any{
				"PreToolUse": []any{map[string]any{
					"matcher": "",
					"hooks": []any{map[string]any{
						"type":    "command",
						"command": shellQuote(self) + " assistant-gate",
						// Longer than a parked write waits, or claude kills the
						// hook while the person is still deciding.
						"timeout": assistantHookTimeout,
					}},
				}},
			},
		}
		data, err := json.Marshal(hook)
		if err != nil {
			return "", err
		}
		return writeTempFile("kontora-assistant-settings-*.json", string(data))
	case config.AgentKindPi:
		return writeTempFile("kontora-assistant-ext-*.js", renderAssistantExtension(env, nonce))
	}
	return "", fmt.Errorf("agent kind %q has no tool gate", kind)
}

// renderAssistantExtension fills in what the pi gate needs to reach the daemon.
// The nonce is kept out of pi's process environment, not sandboxed from pi.
func renderAssistantExtension(env map[string]string, nonce string) string {
	gate, _, _ := strings.Cut(assistantExtensionJS, assistantBotExtensionMarker)
	return strings.NewReplacer(
		"__KONTORA_URL__", jsStringEscape(env[assistantURLEnv]),
		"__KONTORA_TOKEN__", jsStringEscape(env[assistantTokenEnv]),
		"__KONTORA_THREAD__", jsStringEscape(env[assistantThreadEnv]),
		"__KONTORA_NONCE__", jsStringEscape(nonce),
	).Replace(gate)
}

// jsStringEscape makes a value safe inside the double-quoted literals above. The
// four are a URL, a token, an id and a hex nonce, so this is belt and braces
// rather than a live injection path, but a token with a quote in it would
// otherwise produce an extension that does not parse.
func jsStringEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "<", `\x3c`)
	return r.Replace(s)
}

// shellQuote wraps a path in single quotes, because claude runs a hook command
// through a shell and an installation path with a space in it would otherwise
// be read as two words.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// writeTempFile writes content to a new temporary file and returns its path. A
// write or close error removes the partial file.
func writeTempFile(pattern, content string) (string, error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// AskAssistantGate answers one intercepted tool call. It is the agent side of
// the gate: the claude hook and the pi extension both reach it, and it blocks
// while a write waits for the person at the pane.
func (d *Daemon) AskAssistantGate(req web.AssistantGateAskRequest) (web.AssistantGateAskResponse, error) {
	// Take the config snapshot before mu: no callback may invert d.mu's lock
	// order. Validation, parking, records and write counters share turn ownership.
	store := d.assistantThreadStore(d.config(), req.Thread)
	a := d.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	current := func() bool { return req.Nonce != "" && a.nonces[req.Thread] == req.Nonce }
	if !current() {
		return web.AssistantGateAskResponse{}, web.ErrAssistantGateDenied
	}
	thread, err := store.Load(req.Thread)
	if err != nil {
		return web.AssistantGateAskResponse{}, assistantErr(err)
	}

	kind := assistant.Classify(req.Tool, req.Input)
	verdict := assistant.Resolve(thread.Autonomy, kind)
	// This precedes ALL allow/park paths, including reads and unknown tools.
	if thread.Purpose == assistant.PurposeBot {
		return web.AssistantGateAskResponse{}, web.ErrAssistantGateDenied
	}
	if thread.Purpose == assistant.PurposeCompanion {
		verdict = assistant.VerdictDeny
	}
	call := assistant.Call{ThreadID: req.Thread, Tool: req.Tool, Arg: assistantCallArg(req.Input), Kind: kind}
	approved := verdict == assistant.VerdictAllow
	if verdict == assistant.VerdictPark {
		_, done := a.gate.Park(call)
		a.mu.Unlock()
		approved = <-done
		a.mu.Lock()
		// Clear can wake an old hook after another turn has been admitted.
		if !current() {
			return web.AssistantGateAskResponse{}, web.ErrAssistantGateDenied
		}
	}
	a.gateLog[req.Thread] = append(a.gateLog[req.Thread], assistant.GateRecord{
		Tool: req.Tool, Arg: call.Arg, Kind: kind, Verdict: verdict, Approved: approved,
	})
	if approved {
		if kind != assistant.DecisionRead {
			d.recordAssistantWriteLocked(store, req.Thread)
		}
		return web.AssistantGateAskResponse{Allow: true}, nil
	}
	if thread.Purpose == assistant.PurposeCompanion {
		return web.AssistantGateAskResponse{Reason: "Kotik is observational: all tools are denied."}, nil
	}
	return web.AssistantGateAskResponse{Reason: assistant.DenyReason(kind, thread.Autonomy)}, nil
}

// ResolveAssistantGate is the person's answer to a parked write.
func (d *Daemon) ResolveAssistantGate(gateID string, approve bool) error {
	if !d.assistant.gate.Resolve(gateID, approve) {
		return web.ErrAssistantGateNotFound
	}
	return nil
}

// recordAssistantWriteLocked counts a current turn's write. The caller holds
// assistant.mu, serializing it against completion and nonce replacement.
func (d *Daemon) recordAssistantWriteLocked(store *assistant.Store, threadID string) {
	thread, err := store.Load(threadID)
	if err != nil {
		return
	}
	thread.Writes++
	thread.UpdatedAt = time.Now().UTC()
	if err := store.Save(thread); err != nil {
		d.log.Warn("recording an assistant write failed", "assistant_thread", threadID, "err", err)
	}
}

// assistantCallArg is the one-line form of a tool call the proposal card shows.
// Only the fields a call actually carries are read, so an unknown tool shows its
// name and nothing invented.
func assistantCallArg(input map[string]any) string {
	for _, key := range []string{"command", "file_path", "path", "pattern", "url"} {
		if v, ok := input[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func assistantMessages(store *assistant.Store, thread assistant.Thread) []web.AssistantMessage {
	turns, _ := store.Turns(thread.ID)
	if thread.Purpose == assistant.PurposeBot {
		turnErrors := make(map[int]string, len(turns))
		for _, turn := range turns {
			turnErrors[turn.N] = turn.Error
		}
		messages := make([]web.AssistantMessage, 0, len(thread.Submissions))
		for _, sub := range thread.Submissions {
			messages = append(messages, web.AssistantMessage{N: sub.Turn, Text: sub.Text, At: sub.At, Error: turnErrors[sub.Turn], Context: sub.Context})
		}
		slices.SortFunc(messages, func(a, b web.AssistantMessage) int { return a.N - b.N })
		return messages
	}
	out := make([]web.AssistantMessage, 0, len(turns))
	for _, t := range turns {
		out = append(out, web.AssistantMessage{N: t.N, Text: t.Text, At: t.StartedAt, Error: t.Error})
	}
	return out
}

func (d *Daemon) assistantThreadInfo(t assistant.Thread, messages []web.AssistantMessage) web.AssistantThreadInfo {
	return web.AssistantThreadInfo{
		Purpose:   t.Purpose,
		ID:        t.ID,
		Title:     t.Title,
		CreatedAt: t.CreatedAt,
		UpdatedAt: t.UpdatedAt,
		Agent:     t.Agent,
		Kind:      t.Kind,
		Model:     t.Model,
		Autonomy:  t.Autonomy,
		Turns:     t.Turns,
		Writes:    t.Writes,
		Running:   d.assistant.isRunning(t.ID),
		Messages:  messages,
	}
}

// assistantErr maps the store's own not-found onto the one the web layer turns
// into a 404.
func assistantErr(err error) error {
	if errors.Is(err, assistant.ErrThreadNotFound) {
		return web.ErrAssistantNotFound
	}
	return err
}

func assistantNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// defaultTurnSpawner runs the agent as a plain subprocess. Its stdout is both
// returned and written to the turn log: the transcript the pane reads comes
// from the agent's own session file, so stdout is only ever for debugging.
func defaultTurnSpawner(ctx context.Context, p TurnParams) (string, error) {
	if p.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.Timeout)
		defer cancel()
	}
	var stdout, stderr bytes.Buffer
	// The tee, not one arm of an io.MultiWriter: the same parse that finds the
	// deltas decides which lines the turn log keeps.
	var out io.Writer = &stdout
	var sw *assistant.StreamWriter
	if p.Stream.Live() {
		sw = assistant.NewStreamWriter(p.Kind, &stdout, p.Stream)
		out = sw
	}
	env := envPairs(p.Env)
	pi := p.Kind == config.AgentKindPi
	if pi {
		// Appending overrides to the inherited environment would restore the nonce.
		env = slices.DeleteFunc(append(os.Environ(), env...), func(e string) bool {
			return strings.HasPrefix(e, assistantNonceEnv+"=")
		})
	}
	result, err := process.Run(ctx, process.RunParams{
		Binary:     p.Binary,
		Args:       p.Args,
		Dir:        p.Dir,
		Stdout:     out,
		Stderr:     &stderr,
		Env:        env,
		ReplaceEnv: pi,
	})
	if sw != nil {
		// cmd.Wait joined the copy goroutine, so nothing is still writing.
		_ = sw.Close()
	}
	// The thread directory was made when the thread was, so the log is only
	// written when it is still there: a thread deleted mid-turn must not come
	// back as a directory holding one log and no thread.json.
	if p.LogFile != "" {
		if st, statErr := os.Stat(filepath.Dir(p.LogFile)); statErr == nil && st.IsDir() {
			_ = os.WriteFile(p.LogFile, stdout.Bytes(), 0o644)
		}
	}
	if err != nil {
		return stdout.String(), err
	}
	agent := filepath.Base(p.Binary)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return stdout.String(), fmt.Errorf("%s: %w", agent, ctxErr)
	}
	if result.ExitCode != 0 {
		return stdout.String(), fmt.Errorf("%s exited with code %d: %s", agent, result.ExitCode, truncateSummary(strings.TrimSpace(stderr.String())))
	}
	// pi's json mode exits 0 on a turn its own text mode would have failed, so
	// the only account of the failure is the one the decoder read off the wire.
	if sw != nil {
		if failure := sw.Failure(); failure != nil {
			return stdout.String(), fmt.Errorf("%s: %s", agent, truncateSummary(failure.Error()))
		}
	}
	return stdout.String(), nil
}
