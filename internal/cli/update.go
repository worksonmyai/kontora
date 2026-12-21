package cli

import (
	"fmt"

	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// Update applies an update on disk. Prose and pipeline edits require the
// selected daemon to be offline. Live edits must go through its verified API.
func Update(cfg *config.Config, id string, req web.UpdateTicketRequest) error {
	_, err := UpdateLocalTicket(cfg, id, req)
	return err
}

// UpdateLocalTicket returns the exact ID that was saved.
func UpdateLocalTicket(cfg *config.Config, id string, req web.UpdateTicketRequest) (string, error) {
	if err := req.ValidateDescription(); err != nil {
		return "", err
	}
	var result web.TicketBodyReplacement
	write := func() error {
		var err error
		result, err = updateOnDisk(cfg, id, req, "")
		return err
	}
	switch {
	case req.Pipeline != nil:
		err := withOfflineTicketWrite(cfg, "edit a pipeline", write)
		return result.ID, err
	case req.Body != nil || req.Description != nil:
		err := withOfflineTicketWrite(cfg, "edit ticket prose", write)
		return result.ID, err
	default:
		err := write()
		return result.ID, err
	}
}

// UpdateSelectedTicket routes local prose and pipeline edits using the selected daemon lock.
func UpdateSelectedTicket(configPath, ticketsDir, input string, req web.UpdateTicketRequest, expectedBodyHash string) (web.TicketBodyReplacement, error) {
	var result web.TicketBodyReplacement
	lockPath := config.DaemonLockPathForConfig(configPath)
	err := withDaemonLock(lockPath, func(daemonActive bool) error {
		if daemonActive {
			var err error
			result, err = updateViaLocalDaemon(configPath, ticketsDir, input, req, expectedBodyHash)
			if err != nil {
				return fmt.Errorf("daemon lock %q is held: %w", lockPath, err)
			}
			return nil
		}
		cfg, err := configload.Load(configPath)
		if err != nil {
			return fmt.Errorf("loading config: %w", err)
		}
		cfg.ApplyEnvOverrides()
		cfg.SetTicketsDir(ticketsDir)
		if dir, err := config.DirectoryIdentity(cfg.TicketsDir); err == nil {
			cfg.TicketsDir = dir
		}
		result, err = updateOnDisk(cfg, input, req, expectedBodyHash)
		return err
	})
	return result, err
}

// SelectedDaemonConnection loads only connection settings. A rejected plugin
// or pipeline draft must not hide the running daemon's applied schema.
func SelectedDaemonConnection(configPath, ticketsDir string) (*config.Config, error) {
	connection, err := configload.LoadDaemonConnection(configPath)
	if err != nil {
		return nil, fmt.Errorf("load local daemon connection: %w", err)
	}
	connection.ApplyEnvOverrides()
	connection.SetTicketsDir(ticketsDir)
	dir, err := config.DirectoryIdentity(connection.TicketsDir)
	if err != nil {
		return nil, err
	}
	connection.TicketsDir = dir
	return connection, nil
}

func updateViaLocalDaemon(configPath, ticketsDir, input string, req web.UpdateTicketRequest, expectedBodyHash string) (web.TicketBodyReplacement, error) {
	connection, err := SelectedDaemonConnection(configPath, ticketsDir)
	if err != nil {
		return web.TicketBodyReplacement{}, err
	}
	client, err := LocalClient(connection)
	if err != nil {
		return web.TicketBodyReplacement{}, err
	}
	id, err := ResolveTicketID(connection.TicketsDir, input)
	if err != nil {
		return web.TicketBodyReplacement{}, err
	}
	return UpdateThroughDaemon(client, id, req, expectedBodyHash)
}

// UpdateThroughDaemon sends an edit to an exact ticket ID.
func UpdateThroughDaemon(client *remote.Client, id string, req web.UpdateTicketRequest, expectedBodyHash string) (web.TicketBodyReplacement, error) {
	if expectedBodyHash != "" {
		return client.ReplaceTicketBody(id, web.TicketBodyReplacementRequest{Body: req.Body, ExpectedBodyHash: expectedBodyHash})
	}
	var err error
	if req.Description != nil {
		err = client.UpdateTicketDescription(id, req)
	} else {
		err = client.UpdateTicket(id, req)
	}
	return web.TicketBodyReplacement{ID: id}, err
}

func updateOnDisk(cfg *config.Config, id string, req web.UpdateTicketRequest, expectedBodyHash string) (web.TicketBodyReplacement, error) {
	repo := store.NewDiskRepo(cfg.TicketsDir)
	var prepared *app.PreparedExecutionSettings
	var resolved string
	if req.Path != nil || req.Branch != nil {
		// Resolving Git repository identities can run subprocesses, so prepare
		// the proposal before taking the board mutation lock. Nothing is saved.
		var err error
		resolved, err = repo.Resolve(id)
		if err != nil {
			return web.TicketBodyReplacement{}, err
		}
		st, err := repo.Get(resolved)
		if err != nil {
			return web.TicketBodyReplacement{}, err
		}
		if err := applyUpdate(cfg, st.Ticket, req); err != nil {
			return web.TicketBodyReplacement{}, err
		}
		svc := app.New(app.Static(cfg), repo, app.NoopRuntime{})
		prepared, err = svc.PrepareExecutionSettings(st.Ticket)
		if err != nil {
			return web.TicketBodyReplacement{}, err
		}
	}
	var result web.TicketBodyReplacement
	err := repo.WithMutation(func(repo app.MutationRepository) error {
		if resolved == "" {
			var err error
			resolved, err = repo.Resolve(id)
			if err != nil {
				return err
			}
		}
		st, err := repo.Get(resolved)
		if err != nil {
			return err
		}
		if expectedBodyHash != "" && ticket.BodyHash(st.Ticket.Body) != expectedBodyHash {
			return ticket.ErrBodyChanged
		}
		if err := applyUpdate(cfg, st.Ticket, req); err != nil {
			return err
		}
		if prepared != nil {
			// Reject changed execution inputs; this check reads fresh state but
			// never invokes Git while the transaction is held.
			if err := prepared.Validate(repo, st.Ticket); err != nil {
				return err
			}
		}
		if err := repo.Save(st); err != nil {
			return err
		}
		result.ID = resolved
		if expectedBodyHash != "" {
			result.BodyHash = ticket.BodyHash(st.Ticket.Body)
		}
		return nil
	})
	return result, err
}

// refuseReservedUpdate keeps an in-place action's agent and checkout fixed,
// the same as the daemon does.
func refuseReservedUpdate(t *ticket.Ticket, req web.UpdateTicketRequest) error {
	if req.Pipeline == nil && req.Path == nil && req.Agent == nil && req.Branch == nil && req.BaseBranch == nil {
		return nil
	}
	return ticket.RefuseActionRun(t, "change the workflow, checkout or agent of")
}

func applyUpdate(cfg *config.Config, t *ticket.Ticket, req web.UpdateTicketRequest) error {
	// Only a passive epic's derived status does not constrain brief editing.
	// Agent epics use the same edit guard as ordinary work.
	if !t.IsPassiveEpic() && (t.IsRunning() || !cfg.StatusAllowsEdit(string(t.Status))) {
		return fmt.Errorf("%w: cannot update ticket in status %s", app.ErrInvalidState, t.Status)
	}

	if err := cfg.ValidateNotifyFields(req.Notify, req.NotifyChannels); err != nil {
		return fmt.Errorf("%w: %v", web.ErrInvalidNotify, err)
	}
	if req.Inputs != nil {
		return fmt.Errorf("%w: workflow inputs can only be edited through the daemon", app.ErrInvalidState)
	}
	if err := refuseReservedUpdate(t, req); err != nil {
		return err
	}
	if err := app.ValidateCheckoutFields(t, req.Path, req.Branch, req.BaseBranch); err != nil {
		return err
	}

	if req.Pipeline != nil {
		// There is no project default to skip here, but "none" still has to
		// mean "no pipeline", or the word would work in new and init and error
		// out in update.
		pipeline := config.ClearNone(*req.Pipeline)
		if pipeline != t.Pipeline {
			if err := app.ValidatePipelineEdit(cfg, t, pipeline); err != nil {
				return err
			}
			if reason := app.CheckoutDeclarationConflict(cfg.Pipelines[pipeline].Inputs, t.Inputs); reason != "" {
				return fmt.Errorf("%w: %s", app.ErrInvalidState, reason)
			}
			if err := t.SetField("pipeline", pipeline); err != nil {
				return err
			}
		}
	}
	if req.Path != nil {
		if err := t.SetField("path", *req.Path); err != nil {
			return err
		}
	}
	if req.Agent != nil {
		agent := config.ClearNone(*req.Agent)
		if agent != "" {
			if _, ok := cfg.Agents[agent]; !ok {
				return fmt.Errorf("%w %q", app.ErrUnknownAgent, agent)
			}
		}
		if err := t.SetField("agent", agent); err != nil {
			return err
		}
	}
	if req.Branch != nil {
		if err := t.SetField("branch", *req.Branch); err != nil {
			return err
		}
	}
	if req.BaseBranch != nil {
		if err := t.SetField("base_branch", *req.BaseBranch); err != nil {
			return err
		}
	}
	if err := app.SetNotifyFields(t, req.Notify, req.NotifyChannels); err != nil {
		return err
	}
	if req.Body != nil {
		t.SetBody(*req.Body)
	}
	if req.Description != nil {
		return t.SetDescription(*req.Description)
	}

	return nil
}
