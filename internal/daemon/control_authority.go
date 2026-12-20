package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"

	controlstore "github.com/worksonmyai/kontora/internal/orchestrator/store"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// Until authority and integration are installed, a registered board must not enter ordinary recovery.
func discoverControlAuthority(dir string) error {
	authority, err := controlstore.Discover(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("discover orchestrator authority: %w", err)
	}
	control, err := controlstore.OpenBoard(dir, authority)
	if err != nil {
		return fmt.Errorf("load orchestrator authority: %w", err)
	}
	if err := control.Close(); err != nil {
		return err
	}
	return fmt.Errorf("%w: board %s has durable orchestrator authority; managed execution remains disabled pending authority and integration support", ticket.ErrManaged, authority.BoardID)
}

// Keep routing admission through the post-save queue and notification work.
// Only use this preflight for requests that enter withTicketMutationScope
// before making any change. That scope checks all Markdown under mutation.lock.
func (d *Daemon) ordinaryMutationPreflight(ctx context.Context, id string) (func(), error) {
	return d.lockOrdinaryMutation(ctx, id, ticket.LockOrdinaryPreflight)
}

func (d *Daemon) lockOrdinaryMutation(ctx context.Context, id string, lock func(string) (func(), error)) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := lock(expandTilde(d.config().TicketsDir))
	if errors.Is(err, ticket.ErrManaged) {
		return nil, fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	}
	if err != nil {
		return nil, err
	}
	if err := d.ordinaryMutationAllowedContext(ctx, id); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (d *Daemon) ordinaryMutationAllowedContext(ctx context.Context, id string) error {
	if err := ticket.CheckBoardControl(expandTilde(d.config().TicketsDir)); err != nil {
		return fmt.Errorf("%w: %w", web.ErrInvalidState, err)
	}
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return err
	}
	defer d.mu.Unlock()
	if err := d.checkTransferAdmissionLocked(id); err != nil {
		return mapAppError(err)
	}
	if ts, ok := d.tickets[id]; ok && ts.ticket.HasOwnershipMetadata() {
		return fmt.Errorf("%w: %w", web.ErrInvalidState, ticket.ErrManaged)
	}
	return nil
}
