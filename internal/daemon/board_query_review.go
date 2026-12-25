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
	if !q.Active() && q.Source != "" && q.Source != "primary" {
		return web.BoardReviewIDs{IDs: []string{}}
	}
	snapshot := d.captureBoard(ctx, &q, true)
	if msg, stale := snapshot.prepareFields(&q); msg != "" {
		return web.BoardReviewIDs{FieldError: msg, Stale: stale}
	}
	paged := web.BoardReviewIDs{Paged: true, SchemaRevision: snapshot.schemaRevision}
	if snapshot.reviewsPaged {
		return paged
	}
	partitions := newBoardPartitions(&q, snapshot.now)
	buckets := make(map[string][]*boardRow)
	n, ok := snapshot.collectReviews(ctx, &q, &partitions, buckets)
	if !ok {
		return paged
	}
	// Ordering uses only values captured under the ticket lock.
	result := web.BoardReviewIDs{IDs: make([]string, 0, n), Groups: partitions.orderedGroups(), SchemaRevision: snapshot.schemaRevision}
	appendGroup := func(rows []*boardRow) bool {
		if ctx.Err() != nil {
			return false
		}
		slices.SortFunc(rows, func(a, b *boardRow) int { return boardColumnOrder(a, b, q.View == "desktop", snapshot.fieldQuery) })
		for _, row := range rows {
			if ctx.Err() != nil {
				return false
			}
			result.IDs = append(result.IDs, row.id)
		}
		return true
	}
	if q.View == "desktop" {
		if !appendGroup(buckets[""]) {
			return paged
		}
	} else {
		for _, group := range result.Groups {
			if !appendGroup(buckets[group.Key]) {
				return paged
			}
		}
	}
	return result
}

func unfilteredBoardReviews(q *web.BoardQueryRequest) bool {
	return (q.Column == "" || q.Column == string(ticket.StatusHumanReview)) &&
		len(q.FieldFilters) == 0 && q.Text == "" && !q.NeedsInput && q.AgentPick == "" && q.ProjectPick == "" &&
		len(q.Activity) == 0 && len(q.Flags) == 0 && len(q.Project) == 0 && len(q.Agent) == 0 && len(q.Machine) == 0 && len(q.Epic) == 0
}

func (s *boardSnapshot) collectReviews(ctx context.Context, q *web.BoardQueryRequest, partitions *boardPartitions, buckets map[string][]*boardRow) (int, bool) {
	filter := newBoardRowFilter(q, s.now, s.fieldQuery)
	count, size := 0, 0
	for c := range s.candidates {
		if ctx.Err() != nil {
			return 0, false
		}
		c.column = string(ticket.StatusHumanReview)
		basename := c.setProject()
		if !filter.matchAndCountFacets(nil, c, basename, boardNeedsInput(c.info), true) {
			continue
		}
		row := newBoardRow(c)
		if q.View == "phone-column" {
			partitions.assignGroup(c, &row)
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
	return count, ctx.Err() == nil
}

// GetBoardReviewOutcome reads the primary ticket from disk even if the watcher has not seen the latest edit.
func (d *Daemon) GetBoardReviewOutcome(ctx context.Context, id string) (web.BoardReviewOutcome, error) {
	outcome, _, err := d.boardReviewOutcome(ctx, id)
	return outcome, err
}

// boardReviewOutcome also reports whether the outcome is settled: no execution
// owns the ticket and no summary pass can still write one.
func (d *Daemon) boardReviewOutcome(ctx context.Context, id string) (outcome web.BoardReviewOutcome, settled bool, err error) {
	if !ticket.IsSafeID(id) {
		return outcome, false, web.ErrTicketNotFound
	}
	if err := lockWithContext(ctx, &d.mu); err != nil {
		return outcome, false, err
	}
	dir := expandTilde(d.config().TicketsDir)
	tracked := d.tickets[id]
	canonical := tracked != nil && filepath.Clean(tracked.filePath) == filepath.Join(dir, id+".md")
	d.mu.Unlock()
	if !canonical {
		return outcome, false, web.ErrTicketNotFound
	}

	// Parse and hash the full document without blocking board queries or ticket writes.
	stored, err := store.NewDiskRepo(dir).GetRegular(id)
	if errors.Is(err, os.ErrNotExist) {
		return outcome, false, web.ErrTicketNotFound
	}
	if err != nil {
		return outcome, false, err
	}
	t := stored.Ticket
	revision, revisionErr := app.ReviewRevision(t)
	eligible := revisionErr == nil && ticket.CheckBoardControl(dir) == nil
	outcome = web.BoardReviewOutcome{ID: id, Title: t.Title(), Status: string(t.Status), CanControl: !t.HasOwnershipMetadata()}
	if t.Status == ticket.StatusHumanReview {
		outcome.FinalSummary = t.FinalSummary
	}

	if err := lockWithContext(ctx, &d.mu); err != nil {
		return web.BoardReviewOutcome{}, false, err
	}
	defer d.mu.Unlock()
	if d.tickets[id] == nil {
		return web.BoardReviewOutcome{}, false, web.ErrTicketNotFound
	}
	if d.tickets[id] != tracked || expandTilde(d.config().TicketsDir) != dir {
		return web.BoardReviewOutcome{}, false, fmt.Errorf("%w: ticket changed while reading the outcome", web.ErrInvalidState)
	}
	idle := d.checkTransferAdmissionLocked(id) == nil && d.checkReviewExecutionLocked(t) == nil
	if eligible && idle {
		outcome.ReviewRevision = revision
	}
	return outcome, idle && t.InvocationID == "" && !d.telegramReviews.summaryActive(id), nil
}
