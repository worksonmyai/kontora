package cli

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
)

func ticketLaunchJournal(cfg *config.Config) (*launchjournal.Journal, error) {
	return launchjournal.Open(cfg.LogsDir, cfg.TicketsDir, cfg.DaemonLockPath())
}

// Hold the daemon lock across offline mutations. If the daemon already has it,
// the caller still needs the board mutation lock before checking admission.
func withTicketLaunchLock(cfg *config.Config, mutate func(daemonActive bool) error) error {
	return withDaemonLock(cfg.DaemonLockPath(), mutate)
}

func withDaemonLock(lockPath string, mutate func(daemonActive bool) error) error {
	if lockPath == "" {
		return mutate(false)
	}
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("open daemon lock: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return mutate(true)
		}
		return fmt.Errorf("acquire daemon lock: %w", err)
	}
	return mutate(false)
}

// withOfflineTicketWrite refuses the write if the selected config's daemon
// holds the lock. Otherwise it keeps the lock through the disk transaction.
func withOfflineTicketWrite(cfg *config.Config, action string, write func() error) error {
	return withTicketLaunchLock(cfg, func(daemonActive bool) error {
		if daemonActive {
			return fmt.Errorf("%w: cannot %s from disk while daemon lock %q is held; stop the daemon before trying again", app.ErrInvalidState, action, cfg.DaemonLockPath())
		}
		return write()
	})
}

type liveTicketMutation struct{ id string }

func (e *liveTicketMutation) Error() string {
	return fmt.Sprintf("cannot safely change ticket %s locally while the daemon lock is held; stop the daemon or use its API", e.id)
}

type graphStageMutation struct{ id string }

func (e *graphStageMutation) Error() string {
	return fmt.Sprintf("changing workflow nodes for %s requires the owning daemon", e.id)
}

// Check under the board mutation lock, which also serializes scheduler claims
// with the disk write. A prior claim may still have daemon-only reservations
// (hooks, reviews or recovery), even when there is no live terminal record.
func guardTicketLaunch(cfg *config.Config, t *ticket.Ticket, daemonActive, deleting bool) error {
	// The reservation is in the ticket file, so it holds without the daemon.
	verb := "change"
	if deleting {
		verb = "delete"
	}
	if err := ticket.RefuseActionRun(t, verb); err != nil {
		return fmt.Errorf("%w: %w", app.ErrInvalidState, err)
	}
	if cfg.DaemonLockPath() == "" {
		return nil
	}
	j, err := ticketLaunchJournal(cfg)
	if err != nil {
		return err
	}
	if !daemonActive {
		return j.Guard(t.ID, "", "", "")
	}
	r, err := j.Load(t.ID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && r.State != launchjournal.Stopped {
		return fmt.Errorf("%w: %s (%s)", launchjournal.ErrReserved, t.ID, r.State)
	}
	if err == nil || t.StartedAt != nil || t.ClaimedBy != "" || t.InvocationID != "" || t.EpicExecution != "" ||
		t.GraphState != nil || t.AnnotationReturnStatus != "" || t.IsRunning() && !t.IsPassiveEpic() {
		return &liveTicketMutation{t.ID}
	}
	// Scheduled promotion and Plannotator parking can write outside the
	// board transaction. Delete separately excludes those writes.
	if !deleting {
		reviewable := (t.Status == ticket.StatusOpen || t.Status == ticket.StatusHumanReview) &&
			(cfg.Web.Enabled == nil || *cfg.Web.Enabled)
		if t.ScheduledAt != "" || reviewable {
			return &liveTicketMutation{t.ID}
		}
	}
	return nil
}

type launchMutationRepo struct {
	*store.DiskRepo
	cfg         *config.Config
	id          string
	stageChange bool
}

func (r launchMutationRepo) WithMutation(fn func(app.MutationRepository) error) error {
	return withTicketLaunchLock(r.cfg, func(daemonActive bool) error {
		return r.DiskRepo.WithMutation(func(scoped app.MutationRepository) error {
			id, err := scoped.Resolve(r.id)
			if err != nil {
				return err
			}
			st, err := scoped.Get(id)
			if err != nil {
				return err
			}
			if r.stageChange && (st.Ticket.GraphState != nil || r.cfg.Pipelines[st.Ticket.Pipeline].IsGraph()) {
				return &graphStageMutation{id: id}
			}
			if err := guardTicketLaunch(r.cfg, st.Ticket, daemonActive, false); err != nil {
				return err
			}
			return fn(scoped)
		})
	})
}

func newLaunchMutationRepo(cfg *config.Config, id string) launchMutationRepo {
	return launchMutationRepo{DiskRepo: store.NewDiskRepo(cfg.TicketsDir), cfg: cfg, id: id}
}
