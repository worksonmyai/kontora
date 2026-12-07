package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
)

// Pause sets a ticket's status to paused.
func Pause(cfg *config.Config, taskID string) error {
	return SetStatus(cfg, taskID, string(ticket.StatusPaused))
}

// Retry uses the verified local daemon only when live admission blocks a local write.
func Retry(cfg *config.Config, taskID string) error {
	repo := retryRepo{newLaunchMutationRepo(cfg, taskID), config.ExpandTilde(cfg.LogsDir)}
	_, err := app.New(app.Static(cfg), repo, app.NoopRuntime{}).Retry(taskID)
	admission, ok := errors.AsType[*liveTicketMutation](err)
	if !ok {
		return err
	}
	client, clientErr := LocalClient(cfg)
	if clientErr != nil {
		return fmt.Errorf("%w: %w", admission, clientErr)
	}
	return client.Retry(admission.id)
}

type retryRepo struct {
	launchMutationRepo
	logsDir string
}

func (r retryRepo) WithMutation(fn func(app.MutationRepository) error) error {
	return r.launchMutationRepo.WithMutation(func(scoped app.MutationRepository) error {
		return fn(retryMutationRepo{scoped, r.logsDir})
	})
}

type retryMutationRepo struct {
	app.MutationRepository
	logsDir string
}

func (r retryMutationRepo) Save(st *app.StoredTicket) error {
	// Check the resolved ticket's journal under the board mutation lock.
	path := filepath.Join(session.TicketDir(r.logsDir, st.Ticket.ID), "workflow-condition.json")
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%w: retry blocked by workflow condition journal %s; start the daemon and retry", app.ErrInvalidState, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: cannot check workflow condition journal: %v", app.ErrInvalidState, err)
	}
	return r.MutationRepository.Save(st)
}

// Cancel sets a ticket's status to cancelled.
func Cancel(cfg *config.Config, taskID string) error {
	return SetStatus(cfg, taskID, string(ticket.StatusCancelled))
}

// Done sets a ticket's status to done.
func Done(cfg *config.Config, taskID string) error {
	return SetStatus(cfg, taskID, string(ticket.StatusDone))
}

// SetStage selects a legacy stage or an executable graph node.
func SetStage(cfg *config.Config, taskID, targetStage string) error {
	repo := newLaunchMutationRepo(cfg, taskID)
	repo.stageChange = true
	_, err := app.New(app.Static(cfg), repo, app.NoopRuntime{}).SetStage(taskID, targetStage)
	if graph, ok := errors.AsType[*graphStageMutation](err); ok {
		client, clientErr := LocalClient(cfg)
		if clientErr != nil {
			return fmt.Errorf("%w: %w", graph, clientErr)
		}
		return client.SetStageInPipeline(graph.id, targetStage, web.StagePipelineGraph)
	}
	admission, ok := errors.AsType[*liveTicketMutation](err)
	if !ok {
		return err
	}
	// The daemon's stage mutation preserves status and does not enqueue.
	client, clientErr := LocalClient(cfg)
	if clientErr != nil {
		return fmt.Errorf("daemon lock %q is held; cannot use the daemon API for board %q: %w", cfg.DaemonLockPath(), cfg.TicketsDir, clientErr)
	}
	return client.SetStageInPipeline(admission.id, targetStage, web.StagePipelineLegacy)
}

// Run enqueues a ticket for processing via the local daemon API.
// It returns the dependency ids that hold the ticket back, so the caller can
// say "blocked" rather than "queued" for a ticket the daemon will not pick up.
func Run(cfg *config.Config, taskID string) ([]string, error) {
	// Resolve ticket ID prefix against local files for the API call.
	tasksDir := config.ExpandTilde(cfg.TicketsDir)
	resolvedID, err := resolveTaskID(tasksDir, taskID)
	if err != nil {
		return nil, err
	}

	client, err := LocalClient(cfg)
	if err != nil {
		return nil, err
	}
	info, err := client.Run(resolvedID)
	if err != nil {
		return nil, err
	}
	return info.Blockers, nil
}

// Skip delegates graph routing to the daemon and keeps legacy skips file-only.
func Skip(cfg *config.Config, taskID string) error {
	repo := newLaunchMutationRepo(cfg, taskID)
	repo.stageChange = true
	_, err := app.New(app.Static(cfg), repo, app.NoopRuntime{}).Skip(taskID)
	graph, ok := errors.AsType[*graphStageMutation](err)
	if !ok {
		return err
	}
	client, clientErr := LocalClient(cfg)
	if clientErr != nil {
		return fmt.Errorf("%w: %w", graph, clientErr)
	}
	return client.SkipGraph(graph.id)
}
