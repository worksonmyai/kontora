package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// Above either limit, the client uses the board's checked continuations.
// Never return a prefix that could look like the complete queue.
const (
	boardReviewMaxIDs   = 10_000
	boardReviewMaxBytes = 1 << 20 // IDs and distinct group keys before JSON encoding
)

func (d *Daemon) QueryBoardReviewIDs(ctx context.Context, q web.BoardQueryRequest) web.BoardReviewIDs {
	if q.Source != "" && q.Source != "primary" {
		return web.BoardReviewIDs{IDs: []string{}}
	}
	partitions := newBoardPartitions(&q)
	buckets := make(map[string][]*boardRow)
	n, ok := d.collectBoardReviews(ctx, &q, &partitions, buckets)
	if !ok {
		return web.BoardReviewIDs{Paged: true}
	}
	// Ordering uses only values captured under the ticket lock.
	result := web.BoardReviewIDs{IDs: make([]string, 0, n), Groups: partitions.orderedGroups()}
	appendGroup := func(rows []*boardRow) {
		slices.SortFunc(rows, func(a, b *boardRow) int { return boardColumnOrder(a, b, q.View == "desktop") })
		for _, row := range rows {
			result.IDs = append(result.IDs, row.id)
		}
	}
	if q.View == "desktop" {
		appendGroup(buckets[""])
	} else {
		for _, group := range result.Groups {
			appendGroup(buckets[group.Key])
		}
	}
	return result
}

func (d *Daemon) collectBoardReviews(ctx context.Context, q *web.BoardQueryRequest, partitions *boardPartitions, buckets map[string][]*boardRow) (int, bool) {
	cfg, name := d.config(), d.boardMachineName()
	d.mu.Lock()
	defer d.mu.Unlock()
	filter := newBoardRowFilter(q)
	count, size := 0, 0
	var c boardCandidate
	for _, ts := range d.tickets {
		if ctx.Err() != nil {
			return 0, false
		}
		if ts.ticket.Status != ticket.StatusHumanReview || !primaryBoardVisible(cfg, ts.ticket) || ts.ticket.ID == "" {
			continue
		}
		d.fillPrimaryBoardCandidate(&c, cfg, ts, name)
		c.column = string(ticket.StatusHumanReview)
		basename := c.setProject()
		if !filter.matchAndCountFacets(nil, &c, basename, boardNeedsInput(c.info), true) {
			continue
		}
		row := newBoardRow(&c)
		if q.View == "phone-column" {
			partitions.assignGroup(&c, &row)
			if len(buckets[row.group]) == 0 {
				size += len(row.group)
			}
		}
		count++
		size += len(row.id)
		if count > boardReviewMaxIDs || size > boardReviewMaxBytes {
			return 0, false
		}
		buckets[row.group] = append(buckets[row.group], &row)
	}
	return count, true
}

// GetBoardReviewOutcome reads the primary ticket from disk even if the watcher has not seen the latest edit.
func (d *Daemon) GetBoardReviewOutcome(ctx context.Context, id string) (web.BoardReviewOutcome, error) {
	var outcome web.BoardReviewOutcome
	if !ticket.IsSafeID(id) {
		return outcome, web.ErrTicketNotFound
	}
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return outcome, err
	}
	dir := expandTilde(d.config().TicketsDir)
	tracked := d.tickets[id]
	canonical := tracked != nil && filepath.Clean(tracked.filePath) == filepath.Join(dir, id+".md")
	d.mu.Unlock()
	if !canonical {
		return outcome, web.ErrTicketNotFound
	}

	// Parse and hash the full document without blocking board queries or ticket writes.
	stored, err := store.NewDiskRepo(dir).GetRegular(id)
	if errors.Is(err, os.ErrNotExist) {
		return outcome, web.ErrTicketNotFound
	}
	if err != nil {
		return outcome, err
	}
	t := stored.Ticket
	revision, revisionErr := app.ReviewRevision(t)
	eligible := revisionErr == nil && ticket.CheckBoardControl(dir) == nil
	outcome = web.BoardReviewOutcome{ID: id, Title: t.Title(), Status: string(t.Status), CanControl: !t.HasOwnershipMetadata()}
	if t.Status == ticket.StatusHumanReview {
		outcome.FinalSummary = t.FinalSummary
	}

	if err := lockWithContext(ctx, &d.mu); err != nil {
		return web.BoardReviewOutcome{}, err
	}
	defer d.mu.Unlock()
	if d.tickets[id] == nil {
		return web.BoardReviewOutcome{}, web.ErrTicketNotFound
	}
	if d.tickets[id] != tracked || expandTilde(d.config().TicketsDir) != dir {
		return web.BoardReviewOutcome{}, fmt.Errorf("%w: ticket changed while reading the outcome", web.ErrInvalidState)
	}
	if eligible && d.checkTransferAdmissionLocked(id) == nil && d.checkReviewExecutionLocked(t) == nil {
		outcome.ReviewRevision = revision
	}
	return outcome, nil
}
