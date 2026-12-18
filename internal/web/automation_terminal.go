package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty/v2"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/tmux"
)

type AutomationTerminalTarget struct {
	Session  string              `json:"session"`
	Window   string              `json:"window"`
	Identity tmux.WindowIdentity `json:"identity"`
}

type AutomationTerminalService interface {
	AutomationTerminal(id string, n uint64) (AutomationTerminalTarget, error)
}

func (s *Server) handleAutomationTerminal(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(AutomationTerminalService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "automation terminals unavailable")
		return
	}
	n, err := strconv.ParseUint(r.PathValue("n"), 10, 64)
	if err != nil || n == 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid run number")
		return
	}
	target, err := svc.AutomationTerminal(r.PathValue("id"), n)
	if err != nil {
		writeAutomationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, target)
}

// VerifiedAutomationTerminalService reports whether target is still the
// complete live terminal of the run. The check itself inspects tmux between
// its run and artifact checks, so the caller does not inspect again.
type VerifiedAutomationTerminalService interface {
	AutomationTerminalCurrent(id string, n uint64, target AutomationTerminalTarget) bool
}

func automationTerminalMatches(svc AutomationTerminalService, id string, n uint64, target AutomationTerminalTarget) bool {
	if verified, ok := svc.(VerifiedAutomationTerminalService); ok {
		return verified.AutomationTerminalCurrent(id, n, target)
	}
	// Other services can return a target without inspecting its window.
	current, err := svc.AutomationTerminal(id, n)
	if err != nil || current != target {
		return false
	}
	present, err := tmux.InspectWindowIdentity(target.Identity)
	return err == nil && present
}

func (s *Server) handleAutomationTerminalWS(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(AutomationTerminalService)
	if !ok {
		http.Error(w, "automation terminals unavailable", http.StatusServiceUnavailable)
		return
	}
	n, err := strconv.ParseUint(r.PathValue("n"), 10, 64)
	if err != nil || n == 0 {
		http.Error(w, "invalid run number", http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	target, err := svc.AutomationTerminal(id, n)
	if err != nil {
		writeAutomationError(w, err)
		return
	}
	present, err := tmux.InspectWindowIdentity(target.Identity)
	if err != nil {
		writeAutomationError(w, fmt.Errorf("%w: terminal identity cannot be verified", automation.ErrUnavailable))
		return
	}
	if !present {
		http.Error(w, "no terminal session", http.StatusNotFound)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: s.wsPatterns})
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	cols, rows := uint16(80), uint16(24)
	if value, err := strconv.Atoi(r.URL.Query().Get("cols")); err == nil && value > 0 {
		cols = clampDim(value)
	}
	if value, err := strconv.Atoi(r.URL.Query().Get("rows")); err == nil && value > 0 {
		rows = clampDim(value)
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if !automationTerminalMatches(svc, id, n, target) {
		conn.Close(websocket.StatusNormalClosure, "run ended")
		return
	}
	view, err := createRenderedViewer(ctx, target.Identity, "kontora-auto-view-", cols, rows)
	if err != nil {
		conn.Close(websocket.StatusInternalError, "cannot create viewer")
		return
	}
	defer view.Close()
	if !automationTerminalMatches(svc, id, n, target) {
		conn.Close(websocket.StatusNormalClosure, "run ended")
		return
	}
	rw := r.URL.Query().Get("rw") == "1"
	cmd := renderedAttachCommand(ctx, view, rw, true)
	watchDone := make(chan struct{})
	defer func() {
		cancel()
		<-watchDone
	}()
	go func() {
		defer close(watchDone)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !automationTerminalMatches(svc, id, n, target) {
					cancel()
					return
				}
			}
		}
	}()
	if err := s.streamRenderedPTY(ctx, cancel, conn, cmd, pty.Winsize{Rows: rows, Cols: cols}, id, rw, view.Refresh); err != nil {
		conn.Close(websocket.StatusInternalError, "cannot start terminal")
	}
}
