package daemon

import (
	"context"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// OpenTicketCapture returns a file Kontora captured for one of the ticket's
// runs. Only a capture that a local history entry of the ticket on disk
// lists is served, and only while its bytes still match. Imported history,
// reported paths and URLs are never read.
func (d *Daemon) OpenTicketCapture(_ context.Context, ticketID, invocationID, captureID string) (string, runoutput.Capture, error) {
	cfg := d.config()
	if !ticket.IsSafeID(ticketID) || !session.SafeInvocationID(invocationID) || !session.ValidCaptureID(captureID) {
		return "", runoutput.Capture{}, web.ErrTicketNotFound
	}
	st, err := store.NewDiskRepo(expandTilde(cfg.TicketsDir)).GetRegular(ticketID)
	if err != nil {
		return "", runoutput.Capture{}, web.ErrTicketNotFound
	}
	t := st.Ticket
	for i, h := range t.History {
		if h.InvocationID != invocationID || t.IsImportedHistory(i) || h.RunOutcome != ticket.RunOutcomeComplete {
			continue
		}
		for _, c := range h.Captures {
			if c.ID != captureID {
				continue
			}
			resultPath := filepath.Join(expandTilde(cfg.LogsDir), t.ID, "results", invocationID+".json")
			if h.Kind == ticket.KindAction {
				if h.Action == nil || !actionIDPattern.MatchString(h.Action.ID) {
					return "", runoutput.Capture{}, web.ErrTicketNotFound
				}
				resultPath = actionPathsFor(cfg, t.ID, h.Action.ID).result
			}
			path, err := session.CapturePath(resultPath, c)
			if err != nil {
				return "", runoutput.Capture{}, web.ErrTicketNotFound
			}
			return path, c, nil
		}
	}
	return "", runoutput.Capture{}, web.ErrTicketNotFound
}
