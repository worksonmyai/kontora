package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// Each call performs one local step. The coordinator contacts the other board
// only after the mutation and routing locks have been released.
func (d *Daemon) PeerTransfer(ctx context.Context, client, action string, packet web.TransferPacket) (web.TransferResult, error) {
	var result web.TransferResult
	if !ticket.IsSafeID(packet.Request.ID) || client == "" {
		return result, errors.New("invalid transfer identity")
	}
	if action == "prepare" {
		return result, d.preparePeerTransfer(ctx, packet.Request)
	}
	cfg := d.config()
	board := store.PeerStore{Dir: expandTilde(cfg.TicketsDir), LogsDir: expandTilde(cfg.LogsDir), Client: client}
	err := ticket.WithBoardMutationContext(ctx, board.Dir, func() error {
		release, err := ticket.LockTransferSource(board.Dir)
		if err != nil {
			return err
		}
		defer release()
		unlock, err := d.lockTicketAdmission(ctx)
		if err != nil {
			return err
		}
		defer unlock()
		if cfg != d.config() {
			return errors.New("settings changed, review the transfer again")
		}
		result, err = d.peerTransferLocked(cfg, board, action, packet)
		return err
	})
	return result, err
}

// Recovery writes a new source revision. It needs explicit approval before preview.
func (d *Daemon) preparePeerTransfer(ctx context.Context, req web.TransferRequest) error {
	write := &workflowRunWrite{}
	ctx = context.WithValue(ctx, workflowRunWriteKey{}, write)
	return d.withTicketMutationContext(ctx, func(repo app.MutationRepository) error {
		st, err := repo.Get(req.ID)
		if err != nil {
			return err
		}
		t, cfg := st.Ticket, d.config()
		if !hasOpenWorkflowInvocation(cfg, t) || t.InvocationID != req.InvocationID {
			return fmt.Errorf("%w: the previous run changed, reopen the ticket and review the move again", web.ErrInvalidState)
		}
		if t.Kind == ticket.KindEpic || len(t.Inputs.Files()) != 0 || t.ScheduledAt != "" || t.AnnotationReturnStatus != "" || t.HasWorkflowWaitAuthority() || d.queued[t.ID] {
			return errors.New("only idle, unscheduled tickets without file inputs can move between servers")
		}
		if err := d.settleOpenWorkflowInvocationLocked(cfg, repo, st, write); err != nil {
			return err
		}
		d.broadcastTicketUpdate(t.ID)
		return nil
	})
}

func (d *Daemon) peerTransferLocked(cfg *config.Config, board store.PeerStore, action string, packet web.TransferPacket) (web.TransferResult, error) {
	var result web.TransferResult
	r := packet.Request
	binding, err := json.Marshal(r)
	if err != nil {
		return result, err
	}
	p := store.PeerPacket{ID: r.ID, Operation: r.Operation, Revision: r.Revision, Previous: packet.Previous,
		Binding: string(binding), Settings: r.Settings, Markdown: packet.Markdown, Reactions: packet.Reactions}
	out, state, err := board.Apply(action, p, func(t *ticket.Ticket) error {
		var validationErr error
		result.Reply, validationErr = d.validatePeerTransferLocked(cfg, action, t, packet)
		return validationErr
	})
	if err != nil {
		return web.TransferResult{}, err
	}
	result.Reply.State = state
	if action == "snapshot" {
		r.Revision = out.Revision
		result.Packet = &web.TransferPacket{Request: r, Previous: out.Previous, Markdown: out.Markdown, Reactions: out.Reactions}
	}
	if action == "status" && state != "unknown" && out.Binding != "" {
		var saved web.TransferRequest
		if err := json.Unmarshal([]byte(out.Binding), &saved); err != nil {
			return web.TransferResult{}, err
		}
		result.Packet = &web.TransferPacket{Request: saved}
	}
	if state == "withdrawn" && d.tickets[r.ID] != nil && ticket.CheckPeerTransfer(board.Dir, r.ID) != nil {
		d.handleFileRemovedLocked(d.tickets[r.ID])
	}
	if state == "completed" && (action == "publish" || action == "status") {
		result.Reply.Ticket = d.peerArrivalLocked(cfg, board.Dir, r.ID)
	}
	return result, nil
}

func (d *Daemon) validatePeerTransferLocked(cfg *config.Config, action string, t *ticket.Ticket, packet web.TransferPacket) (web.TransferReply, error) {
	if err := d.checkPeerIdleLocked(t); err != nil {
		return web.TransferReply{}, err
	}
	if action == "withdraw" || action == "snapshot" {
		if d.tickets[t.ID] == nil {
			return web.TransferReply{}, web.ErrTicketNotFound
		}
		return web.TransferReply{}, d.checkTransferAdmissionLocked(t.ID)
	}
	if d.tickets[t.ID] != nil {
		return web.TransferReply{}, fmt.Errorf("destination already has ticket %s", t.ID)
	}
	reply, err := d.peerPreviewLocked(cfg, t, packet)
	if err == nil && action == "stage" && packet.Request.Review != reply.Review {
		return web.TransferReply{}, errors.New("destination settings changed, review the transfer again")
	}
	return reply, err
}

func (d *Daemon) checkPeerIdleLocked(t *ticket.Ticket) error {
	if d.queued[t.ID] {
		return errors.New("unqueue the ticket or clear its schedule before moving it")
	}
	if d.transferBlocked[t.ID] || d.launchBlocksRecovery(t.ID) {
		return errors.New("a transfer or launch still owns this ticket")
	}
	return d.checkReviewExecutionLocked(t)
}

func (d *Daemon) peerPreviewLocked(cfg *config.Config, t *ticket.Ticket, packet web.TransferPacket) (web.TransferReply, error) {
	r := packet.Request
	if err := validateClaimSettings(cfg, t, r.Settings); err != nil {
		return web.TransferReply{}, err
	}
	path := filepath.Join(expandTilde(cfg.TicketsDir), t.ID+".md")
	info := d.peerTicketInfoLocked(cfg, newTicketState(t, path))
	info.ClaimWarnings = d.claimRelationshipWarningsLocked(t, nil)
	// The operation ID is chosen after review. Bind the preview to the
	// previous export so an identical document cannot reuse an old review.
	r.Operation, r.Review = "", ""
	data, err := json.Marshal([]any{r, packet.Previous, d.configRevision(cfg), info.RunPreview, info.Blockers, info.ClaimWarnings})
	if err != nil {
		return web.TransferReply{}, err
	}
	return web.TransferReply{Ticket: &info, Revision: r.Revision, Review: fmt.Sprintf("%x", sha256.Sum256(data))}, nil
}

func (d *Daemon) peerTicketInfoLocked(cfg *config.Config, ts *ticketState) web.TicketInfo {
	info := d.buildTicketDetailLocked(cfg, ts)
	info.EditRevision = ts.ticket.EditRevision()
	if t := runPreviewSnapshot(ts.ticket); t != nil && t.InvocationID == "" {
		info.RunPreview = d.buildRunPreview(cfg, t, ts.filePath)
		if repo := info.RunPreview.Repo; repo != "" && info.RunPreview.Error == "" {
			if st, err := os.Stat(repo); err != nil || !st.IsDir() {
				info.RunPreview.Error = "Choose an existing repository on the destination machine."
			}
		}
	}
	return info
}

func (d *Daemon) peerArrivalLocked(cfg *config.Config, dir, id string) *web.TicketInfo {
	// A delayed receipt must never recreate a deleted or re-exported ticket.
	if d.checkTransferAdmissionLocked(id) != nil {
		return nil
	}
	st, err := store.NewDiskRepo(dir).GetRegular(id)
	if err != nil {
		return nil
	}
	ts := newTicketState(st.Ticket, st.FilePath)
	if d.tickets[id] == nil && st.Ticket.Status == ticket.StatusOpen {
		d.installTicketLocked(id, ts)
		d.events.Seed(id, string(st.Ticket.Status))
		d.reconcileDependentsLocked(id)
		d.broadcastTicketUpdate(id)
	}
	info := d.peerTicketInfoLocked(cfg, ts)
	return &info
}
