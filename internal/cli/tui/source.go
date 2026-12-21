package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// Source abstracts the data backend for the TUI. There are two
// implementations: apiSource (daemon verified for the requested directory)
// and fileSource (daemon unverified, reads ticket files directly from disk).
type Source interface {
	FetchTickets() ([]web.TicketInfo, int, error)
	FetchTask(id string) (web.TicketInfo, error)
	FetchLogs(id, stage string) (string, error)
	FetchConfig() (web.ConfigInfo, error)
	CreateTicket(req web.CreateTicketRequest) (web.TicketInfo, error)
	UpdateTicket(id string, req web.UpdateTicketRequest) error
	PauseTicket(id string) error
	RetryTicket(id string) error
	SkipStage(id string) error
	SetStage(id, stage string) error
	Subscribe(ctx context.Context) <-chan web.TicketEvent
	Connected() bool
	Diagnostic() string
	AttachmentAvailable() bool
}

func newSource(cfg *config.Config) Source {
	if dir, err := config.DirectoryIdentity(cfg.TicketsDir); err == nil {
		local := *cfg
		local.TicketsDir = dir
		cfg = &local
	}
	fallback := &fileSource{cfg: cfg, diagnostic: "daemon unavailable; actions and attachment disabled"}
	if cfg.Web.Enabled != nil && !*cfg.Web.Enabled {
		fallback.diagnostic = "web API disabled; actions and attachment disabled"
		return fallback
	}
	token, tokenErr := cli.LocalDaemonToken(cfg)
	client, err := remote.NewLocal(cfg.Web.LocalClientHost(), cfg.Web.Port, token)
	if err != nil {
		fallback.diagnostic = err.Error() + "; actions and attachment disabled"
		return fallback
	}
	client = client.GuardMutations(func(run func() error) error {
		return ticket.WithOrdinaryRouting(config.ExpandTilde(cfg.TicketsDir), run)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := remote.VerifyBoard(ctx, client, cfg.TicketsDir); err != nil {
		if tokenErr != nil && remote.IsUnauthorized(err) {
			err = tokenErr
		}
		fallback.diagnostic = err.Error() + "; actions and attachment disabled"
		return fallback
	}
	return &apiSource{client: client, localConfig: cfg, boardVerified: true}
}

// --- apiSource ---

// apiSource adapts a remote.Client to the TUI Source interface.
type apiSource struct {
	client        *remote.Client
	localConfig   *config.Config
	mu            sync.RWMutex
	configSeq     uint64
	boardVerified bool
	boardChanged  bool
}

func (s *apiSource) Connected() bool { return true }

func (s *apiSource) AttachmentAvailable() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.boardVerified && !s.boardChanged && s.localConfig != nil && s.localConfig.DaemonLockPath() != ""
}

func (s *apiSource) Diagnostic() string {
	if s.localConfig == nil {
		return pluginHost(s.client) + " · local attachment disabled"
	}
	s.mu.RLock()
	changed := s.boardChanged
	s.mu.RUnlock()
	if changed {
		return "daemon board identity changed; attachment disabled and plugin commands unavailable until the TUI restarts"
	}
	if s.AttachmentAvailable() {
		return ""
	}
	return "attachment disabled: a verified board and its local launch journal are required"
}

func pluginHost(client *remote.Client) string {
	if u, err := url.Parse(client.Base()); err == nil && u.Host != "" {
		return pluginText(u.Host)
	}
	return "remote board"
}

func (s *apiSource) runPlugin(req pluginwire.CommandRequest) (pluginwire.CommandResponse, error) {
	// The daemon at the local address can change while the confirmation is open.
	if s.localConfig != nil {
		if _, err := s.FetchConfig(); err != nil {
			return pluginwire.CommandResponse{}, fmt.Errorf("cannot verify the board: %w", err)
		}
	}
	return s.client.RunPlugin(req)
}

func (s *apiSource) FetchTickets() ([]web.TicketInfo, int, error) {
	return s.client.ListTickets()
}

func (s *apiSource) FetchTask(id string) (web.TicketInfo, error) {
	return s.client.GetTicket(id)
}

func (s *apiSource) FetchLogs(id, stage string) (string, error) {
	content, err := s.client.Logs(id, stage)
	if stage != "" && remote.IsNotFound(err) {
		return fmt.Sprintf("No log found for stage %q.", stage), nil
	}
	return content, err
}

func (s *apiSource) FetchRunLogs(id, stage string, run int) (string, error) {
	info, err := s.client.Activity(id, stage, run)
	if err != nil {
		return "", err
	}
	if info.Stale {
		return "No exact transcript for this attempt; the visit log was overwritten by a later continuation or retry.", nil
	}
	if info.Tape != nil {
		return renderRunTape(info.Tape), nil
	}
	return info.Content, nil
}

func (s *apiSource) RestartWorkflow(id string) error {
	return s.client.WorkflowRestart(id)
}

func (s *apiSource) FetchConfig() (web.ConfigInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if s.localConfig == nil {
		return s.client.ConfigContext(ctx)
	}
	s.mu.Lock()
	s.configSeq++
	seq := s.configSeq
	s.mu.Unlock()
	cfg, err := s.client.ConfigContext(ctx)
	changed := false
	if err == nil {
		if !filepath.IsAbs(cfg.TicketsDir) {
			err = fmt.Errorf("daemon directory identity missing")
		} else if matches, compareErr := config.SameDirectory(s.localConfig.TicketsDir, cfg.TicketsDir); compareErr != nil {
			err = fmt.Errorf("cannot compare daemon board identity: %w", compareErr)
		} else if !matches {
			changed = true
			err = fmt.Errorf("daemon board identity changed; restart the TUI to attach")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq == s.configSeq {
		s.boardVerified = err == nil
	}
	// The displayed tickets may already be from the other board. A later
	// matching config does not prove which board supplied those rows.
	s.boardChanged = s.boardChanged || changed
	return cfg, err
}

func (s *apiSource) CreateTicket(req web.CreateTicketRequest) (web.TicketInfo, error) {
	return s.client.CreateTicket(req)
}

func (s *apiSource) UpdateTicket(id string, req web.UpdateTicketRequest) error {
	return s.client.UpdateTicket(id, req)
}

func (s *apiSource) PauseTicket(id string) error { return s.client.Pause(id) }
func (s *apiSource) RetryTicket(id string) error { return s.client.Retry(id) }
func (s *apiSource) SkipStage(id string) error   { return s.client.Skip(id) }

func (s *apiSource) SetStage(id, stage string) error {
	return s.client.SetStage(id, stage)
}

func (s *apiSource) Subscribe(ctx context.Context) <-chan web.TicketEvent {
	return s.client.Subscribe(ctx)
}

// --- fileSource ---

type fileSource struct {
	cfg        *config.Config
	diagnostic string
}

func (s *fileSource) Connected() bool           { return false }
func (s *fileSource) Diagnostic() string        { return s.diagnostic }
func (s *fileSource) AttachmentAvailable() bool { return false }

func (s *fileSource) FetchTickets() ([]web.TicketInfo, int, error) {
	svc := s.newService()
	views, err := svc.List(app.ListOptions{})
	if err != nil {
		return nil, 0, err
	}

	var tickets []web.TicketInfo
	running := 0
	for _, v := range views {
		s.augmentStages(&v)
		info := web.TicketInfoFromView(v)
		if info.Kontora && info.Source == "" && info.IsRunning() {
			running++
		}
		tickets = append(tickets, info)
	}
	return tickets, running, nil
}

func (s *fileSource) FetchTask(id string) (web.TicketInfo, error) {
	svc := s.newService()
	v, err := svc.Get(id, app.GetOptions{IncludeBody: true})
	if err != nil {
		return web.TicketInfo{}, fmt.Errorf("ticket %q not found", id)
	}
	s.augmentStages(&v)
	return web.TicketInfoFromView(v), nil
}

func (s *fileSource) FetchLogs(id, stage string) (string, error) {
	resolved, err := cli.ResolveTicketID(s.cfg.TicketsDir, id)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := cli.LogsExactWithConfig(s.cfg, resolved, stage, &buf); err != nil {
		if stage != "" && errors.Is(err, os.ErrNotExist) {
			return fmt.Sprintf("No log found for stage %q.", stage), nil
		}
		return "", err
	}
	return buf.String(), nil
}

func (s *fileSource) FetchRunLogs(id, stage string, run int) (string, error) {
	if !ticket.IsSafeID(id) || !ticket.IsSafeID(stage) || run < 0 {
		return "", fmt.Errorf("invalid run identity")
	}
	tk, err := ticket.ParseFile(filepath.Join(config.ExpandTilde(s.cfg.TicketsDir), id+".md"))
	if err != nil {
		return "", err
	}
	tape, content, err := cli.StageActivity(s.cfg.TicketsDir, s.cfg.LogsDir, id, stage, run)
	if os.IsNotExist(err) {
		return "No structured record for this visit; the shared stage log may belong to another visit.", nil
	}
	if err != nil {
		return "", err
	}
	if tape != nil {
		return renderRunTape(tape), nil
	}
	_, stale, graph := cli.GraphRunLog(tk, config.ExpandTilde(s.cfg.LogsDir), stage, run)
	if !graph || stale {
		return "No exact transcript for this attempt; the visit log may belong to a later continuation or retry.", nil
	}
	return content, nil
}

func renderRunTape(tape *logfmt.Tape) string {
	var b strings.Builder
	for _, event := range tape.Events {
		if event.Text != "" {
			b.WriteString(event.Text + "\n")
		}
		if event.Tool != "" {
			fmt.Fprintf(&b, "> %s %s\n%s\n", event.Tool, event.Arg, event.Result)
		}
	}
	return b.String()
}

var errDaemonNotRunning = fmt.Errorf("daemon not verified; actions and attachment unavailable in file mode")
var errAttachmentFileMode = fmt.Errorf("attachment is disabled in file mode. Connect to the daemon serving this board, or use `kontora attach TICKET_ID` with the daemon's local config")
var errAttachmentUnavailable = fmt.Errorf("attachment requires a verified board and its local launch journal")

func attachmentError(s Source) error {
	if !s.Connected() {
		return errAttachmentFileMode
	}
	return errAttachmentUnavailable
}

func (s *fileSource) FetchConfig() (web.ConfigInfo, error) {
	return web.ConfigInfo{}, errDaemonNotRunning
}
func (s *fileSource) CreateTicket(web.CreateTicketRequest) (web.TicketInfo, error) {
	return web.TicketInfo{}, errDaemonNotRunning
}
func (s *fileSource) UpdateTicket(string, web.UpdateTicketRequest) error { return errDaemonNotRunning }
func (s *fileSource) PauseTicket(string) error                           { return errDaemonNotRunning }
func (s *fileSource) RetryTicket(string) error                           { return errDaemonNotRunning }
func (s *fileSource) SkipStage(string) error                             { return errDaemonNotRunning }
func (s *fileSource) SetStage(string, string) error                      { return errDaemonNotRunning }
func (s *fileSource) Subscribe(context.Context) <-chan web.TicketEvent   { return nil }

func (s *fileSource) newService() *app.Service {
	return app.New(app.Static(s.cfg), store.NewDiskRepo(s.cfg.TicketsDir), app.NoopRuntime{})
}

// augmentStages discovers log-file stages for simple kontora tickets.
func (s *fileSource) augmentStages(v *app.View) {
	if !v.Kontora || v.Pipeline != "" || len(v.Stages) == 0 {
		return
	}
	if v.Stages[0] != "default" {
		return
	}
	logsDir := config.ExpandTilde(s.cfg.LogsDir)
	logDir := filepath.Join(logsDir, v.ID)
	if entries, err := os.ReadDir(logDir); err == nil {
		var discovered []string
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".log") {
				discovered = append(discovered, strings.TrimSuffix(entry.Name(), ".log"))
			}
		}
		if len(discovered) > 0 {
			v.Stages = discovered
		}
	}
}
