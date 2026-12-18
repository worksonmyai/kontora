package app

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestActionReservationRefusesLifecycleChanges(t *testing.T) {
	const reserved = "---\nid: tst-act\nkontora: true\nstatus: %s\npipeline: default\nstage: code\nfinal_summary: Reviewed\naction_run:\n  id: act-00000000000000aa\n  state: running\n---\n# Action\n"
	for _, tc := range []struct {
		name, status string
		mutate       func(*Service) error
	}{
		{"move", "human_review", func(s *Service) error { _, err := s.SetStatus("tst-act", ticket.StatusDone); return err }},
		{"retry", "done", func(s *Service) error { _, err := s.Retry("tst-act"); return err }},
		{"review", "human_review", func(s *Service) error { _, err := s.CompleteReview("tst-act", "any", nil); return err }},
		{"archive", "done", func(s *Service) error { _, err := s.ArchiveTicket("tst-act", "", ArchivedByWeb); return err }},
		{"set stage", "done", func(s *Service) error { _, err := s.SetStage("tst-act", "review"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newMemRepo()
			repo.add("tst-act", fmt.Sprintf(reserved, tc.status))
			svc := New(Static(testCfg()), repo, &spyRuntime{})
			err := tc.mutate(svc)
			require.ErrorIs(t, err, ErrInvalidState)
			require.ErrorIs(t, err, ticket.ErrActionReserved)
			require.Empty(t, repo.saved)
		})
	}

	repo := newMemRepo()
	repo.add("tst-act", fmt.Sprintf(reserved, "human_review"))
	_, err := ReviewRevision(repo.tickets["tst-act"].Ticket)
	require.ErrorIs(t, err, ticket.ErrActionReserved, "an old review confirmation cannot complete a reserved ticket")
}
