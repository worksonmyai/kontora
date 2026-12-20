package daemon

import (
	"context"
	"slices"

	"github.com/worksonmyai/kontora/internal/ticket"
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
