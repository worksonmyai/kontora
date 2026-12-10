package app

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
)

type archiveScopeRuntime struct {
	NoopRuntime
	record func(string, string)
}

func (r archiveScopeRuntime) ReconcileDependencies(id string) { r.record("reconcile", id) }
func (r archiveScopeRuntime) BroadcastUpdated(id string)      { r.record("broadcast", id) }

func TestArchiveLifecycleUsesFreshMutationScope(t *testing.T) {
	const id = "closed-ticket"
	for _, tc := range []struct {
		name            string
		restore         bool
		outside, inside ticket.Status
		want            ticket.Status
	}{
		{name: "archive updates the fresh closed ticket", outside: ticket.StatusOpen, inside: ticket.StatusCancelled, want: ticket.StatusArchived},
		{name: "archive refuses after reopening", outside: ticket.StatusDone, inside: ticket.StatusOpen},
		{name: "restore uses the fresh archive stamp", restore: true, outside: ticket.StatusDone, inside: ticket.StatusArchived, want: ticket.StatusCancelled},
		{name: "restore refuses after another restore", restore: true, outside: ticket.StatusArchived, inside: ticket.StatusCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outside, inside := newMemRepo(), newMemRepo()
			outside.add(id, fmt.Sprintf("---\nid: %s\nstatus: %s\n---\n# Old body\n", id, tc.outside))
			inside.add(id, fmt.Sprintf("---\nid: %s\nstatus: %s\narchived_from: cancelled\n---\n# Fresh body\n", id, tc.inside))
			inScope := false
			var effects []string
			rt := archiveScopeRuntime{record: func(effect, ticketID string) {
				require.False(t, inScope, "%s must run after the mutation", effect)
				require.Equal(t, id, ticketID)
				require.Equal(t, []string{id}, inside.saved)
				effects = append(effects, effect)
			}}
			scopes := 0
			repo := transactionTestRepository{
				MutationRepository: outside,
				withMutation: func(fn func(MutationRepository) error) error {
					scopes++
					inScope = true
					defer func() { inScope = false }()
					return fn(inside)
				},
			}
			svc := New(Static(testCfg()), repo, rt)
			var result Result
			var err error
			if tc.restore {
				result, err = svc.RestoreTicket(id)
			} else {
				result, err = svc.ArchiveTicket(id, "", ArchivedByWeb)
			}
			require.Equal(t, 1, scopes)
			require.Empty(t, outside.saved)
			got := inside.tickets[id].Ticket
			if tc.want == "" {
				require.ErrorIs(t, err, ErrInvalidState)
				require.Empty(t, inside.saved)
				require.Empty(t, effects)
				require.Equal(t, tc.inside, got.Status)
				return
			}
			require.NoError(t, err)
			require.Equal(t, Result{ID: id, Status: string(tc.want)}, result)
			require.Equal(t, tc.want, got.Status)
			require.Equal(t, "Fresh body", got.Title())
			require.Equal(t, []string{"reconcile", "broadcast"}, effects)
		})
	}
}

func TestArchiveLifecycleDoesNotExpandPrefixes(t *testing.T) {
	for _, restore := range []bool{false, true} {
		t.Run(fmt.Sprintf("restore=%t", restore), func(t *testing.T) {
			const id = "closed-ticket"
			status := ticket.StatusDone
			if restore {
				status = ticket.StatusArchived
			}
			repo := newMemRepo()
			repo.add(id, fmt.Sprintf("---\nid: %s\nstatus: %s\n---\n# Ticket\n", id, status))
			svc := New(Static(testCfg()), repo, NoopRuntime{})
			var err error
			if restore {
				_, err = svc.RestoreTicket("closed")
			} else {
				_, err = svc.ArchiveTicket("closed", "", ArchivedByWeb)
			}
			require.ErrorIs(t, err, ErrNotFound)
			require.Empty(t, repo.saved)
			require.Equal(t, status, repo.tickets[id].Ticket.Status)
		})
	}
}
