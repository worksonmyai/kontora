package app

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

// IsEpicChild resolves parent kind without requiring the daemon to have indexed
// the parent. Missing parents and ordinary tickets do not establish epic membership.
func (s *Service) IsEpicChild(parentID string) (bool, error) {
	if parentID == "" {
		return false, nil
	}
	st, err := s.repo.Get(parentID)
	if err == nil {
		if st.Ticket.ID != parentID {
			return false, fmt.Errorf("%w: parent %s file declares id %q", ErrInvalidState, parentID, st.Ticket.ID)
		}
		return st.Ticket.Kind == ticket.KindEpic, nil
	}
	if !errors.Is(err, ErrNotFound) && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("reading parent %s: %w", parentID, err)
	}
	// Watcher discovery can lag creation.
	if !ticket.IsSafeID(parentID) {
		return false, fmt.Errorf("%w: unsafe parent id %q", ErrInvalidState, parentID)
	}
	path := filepath.Join(config.ExpandTilde(s.cfg().TicketsDir), parentID+".md")
	parent, err := ticket.ParseFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading parent %s: %w", parentID, err)
	}
	if !ticket.IsCanonicalPath(path, parent.ID) {
		return false, fmt.Errorf("%w: parent %s file declares id %q", ErrInvalidState, parentID, parent.ID)
	}
	return parent.Kind == ticket.KindEpic, nil
}

// Linked worktrees and symlink spellings of the same repo are valid.
// Passive epics can group tickets from different repositories until activation.
func ValidateEpicChildRepository(epic, child *ticket.Ticket) error {
	if !epic.IsAgentEpic() {
		return nil
	}
	if epic.Path == "" || child.Path == "" {
		return fmt.Errorf("%w: agent epic and children require a repository path", ErrInvalidState)
	}
	common, err := worktree.CommonDir(config.ExpandTilde(epic.Path))
	if err != nil {
		return fmt.Errorf("%w: epic %s repository: %v", ErrInvalidState, epic.ID, err)
	}
	childCommon, err := worktree.CommonDir(config.ExpandTilde(child.Path))
	if err != nil {
		return fmt.Errorf("%w: child %s repository: %v", ErrInvalidState, child.ID, err)
	}
	if common != childCommon {
		return fmt.Errorf("%w: child %s must use the same repository as epic %s", ErrInvalidState, child.ID, epic.ID)
	}
	return nil
}

func (s *Service) initEpic(st *StoredTicket, req InitRequest) (Result, error) {
	t := st.Ticket
	if t.Status == ticket.StatusArchived {
		return Result{}, fmt.Errorf("%w: cannot initialize archived epic %s", ErrInvalidState, t.ID)
	}
	if t.IsPassiveEpic() && req.Status != string(ticket.StatusTodo) {
		return Result{}, fmt.Errorf("%w: starting a passive epic requires explicit init status todo", ErrInvalidState)
	}
	if t.Kontora && !t.IsPassiveEpic() && t.Status != ticket.StatusOpen {
		return Result{}, fmt.Errorf("%w: ticket already initialized", ErrInvalidState)
	}
	status := req.Status
	if status == "" {
		status = string(ticket.StatusTodo)
	}
	if status != string(ticket.StatusOpen) && status != string(ticket.StatusTodo) {
		return Result{}, fmt.Errorf("%w: init status must be open or todo", ErrInvalidState)
	}
	if config.ClearNone(req.Pipeline) != "" || req.Stage != "" || t.Pipeline != "" || t.Stage != "" || t.ScheduledAt != "" || t.Parent != "" {
		return Result{}, fmt.Errorf("%w: epics cannot have a pipeline, stage, schedule or parent", ErrInvalidState)
	}
	if req.Path != "" {
		if err := t.SetField("path", req.Path); err != nil {
			return Result{}, err
		}
	}
	cfg := s.cfg()
	_, agent := cfg.ResolveTicketDefaults(t.Path, config.NoneSentinel, firstNonempty(req.Agent, t.Agent), false)
	if agent == "" {
		agent = cfg.DefaultAgent
	}
	if _, ok := cfg.Agents[agent]; !ok {
		return Result{}, fmt.Errorf("%w %q", ErrUnknownAgent, agent)
	}
	if err := t.SetField("epic_execution", ticket.EpicExecutionAgent); err != nil {
		return Result{}, err
	}
	if err := applyInitFields(cfg, t, req, "", agent); err != nil {
		return Result{}, err
	}
	if err := s.validateExecution(t); err != nil {
		return Result{}, err
	}
	for _, field := range []struct {
		key   string
		value any
	}{
		{"status", status}, {"attempt", 0}, {"last_error", ""},
	} {
		if err := t.SetField(field.key, field.value); err != nil {
			return Result{}, err
		}
	}
	if err := s.saveRetargetedEpic(cfg, st); err != nil {
		return Result{}, err
	}
	if status == string(ticket.StatusTodo) {
		s.runtime.Enqueue(t)
	}
	s.runtime.ReconcileDependencies(t.ID)
	s.runtime.BroadcastUpdated(t.ID)
	return Result{ID: t.ID, Status: status}, nil
}

func epicChildPipeline(cfg *config.Config, epic *ticket.Ticket) (string, error) {
	_, project, _ := cfg.ProjectFor(epic.Path)
	if project.EpicChildPipeline == "" {
		return "", fmt.Errorf("%w: missing epic_child_pipeline for stored path %q; add or update the matching project entry and choose a non-publishing pipeline", ErrInvalidState, epic.Path)
	}
	return project.EpicChildPipeline, nil
}

func (s *Service) saveRetargetedEpic(cfg *config.Config, epic *StoredTicket) error {
	updated, err := SaveRetargetedEpic(s.repo, cfg, epic, true)
	for _, id := range updated {
		s.runtime.BroadcastUpdated(id)
	}
	return err
}

// SaveRetargetedEpic requires the mutation lock. Run any prepared execution
// validation first: it compares the children's stored pipelines and stages.
// A run request with no changes to the epic itself need not rewrite it.
func SaveRetargetedEpic(repo MutationRepository, cfg *config.Config, epic *StoredTicket, saveEpic bool) ([]string, error) {
	changes, err := planEpicRetarget(repo, cfg, epic.Ticket)
	if err != nil {
		return nil, err
	}
	var updated []string
	for _, change := range changes {
		if err = repo.Save(change.after); err != nil {
			break
		}
		updated = append(updated, change.after.Ticket.ID)
	}
	if err == nil && saveEpic {
		err = repo.Save(epic)
	}
	if err == nil {
		return updated, nil
	}
	// The files are independent. If a save fails, restore earlier writes while
	// the mutation lock is held and surface any rollback failures explicitly.
	var unrestored []string
	for i, id := range slices.Backward(updated) {
		if rollbackErr := repo.Save(changes[i].before); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("restoring child %s: %w", id, rollbackErr))
			unrestored = append(unrestored, id)
		}
	}
	return unrestored, err
}

type epicRetarget struct {
	before, after *StoredTicket
}

func planEpicRetarget(repo MutationRepository, cfg *config.Config, epic *ticket.Ticket) ([]epicRetarget, error) {
	pipeline, err := epicChildPipeline(cfg, epic)
	if err != nil {
		return nil, err
	}
	stored, err := repo.List()
	if err != nil {
		return nil, err
	}
	stored = slices.Clone(stored)
	slices.SortFunc(stored, func(a, b *StoredTicket) int { return strings.Compare(a.Ticket.ID, b.Ticket.ID) })
	var changes []epicRetarget
	for _, listed := range stored {
		if listed.Ticket.Parent != epic.ID {
			continue
		}
		st, err := repo.Get(listed.Ticket.ID)
		if errors.Is(err, ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// A queued annotation may not have run evidence yet, but it still needs
		// its current pipeline. Graph pipelines cannot run annotations.
		if st.Ticket.Parent != epic.ID || !st.Ticket.NeverRan() || st.Ticket.AnnotationReturnStatus != "" {
			continue
		}
		after := detached(st)
		child := after.Ticket
		previousPipeline, previousStage := child.Pipeline, child.Stage
		if child.Pipeline != pipeline {
			if err := child.SetField("pipeline", pipeline); err != nil {
				return nil, err
			}
		}
		if child.Kontora {
			if err := initStage(cfg, child, InitRequest{}, false, "", ""); err != nil {
				return nil, err
			}
		} else if child.Stage != "" {
			if err := child.SetField("stage", ""); err != nil {
				return nil, err
			}
		}
		if previousPipeline == child.Pipeline && previousStage == child.Stage {
			continue
		}
		if err := ordinary(st); err != nil {
			return nil, err
		}
		note := fmt.Sprintf("pipeline changed from %s to %s for epic %s", firstNonempty(previousPipeline, "none"), pipeline, epic.ID)
		if previousPipeline == child.Pipeline {
			note = fmt.Sprintf("stage reset from %s to %s for epic %s", firstNonempty(previousStage, "none"), firstNonempty(child.Stage, "none"), epic.ID)
		}
		if _, err := child.AddNote(ticket.AddNoteOptions{Text: note, Author: ticket.SystemAuthor}); err != nil {
			return nil, err
		}
		changes = append(changes, epicRetarget{before: st, after: after})
	}
	return changes, nil
}

func validateEpicGitSettings(t *ticket.Ticket) error {
	repo := config.ExpandTilde(t.Path)
	if t.Branch != "" {
		cmd := exec.Command("git", "check-ref-format", "--branch", t.Branch)
		cmd.Dir = repo
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%w: invalid integration branch %q", ErrInvalidState, t.Branch)
		}
	}
	if _, err := worktree.ResolveBase(repo, t.BaseBranch); err != nil {
		return fmt.Errorf("%w: epic base branch: %v", ErrInvalidState, err)
	}
	return nil
}

// ValidateExecutionSettings is the non-transactional convenience API. Mutation
// callers must prepare before locking and Validate against their scoped repo.
func (s *Service) ValidateExecutionSettings(t *ticket.Ticket) error {
	_, err := s.PrepareExecutionSettings(t)
	return err
}

// executionIndex refreshes discovery entries, including children not yet in the
// watcher's index. Missing grouping parents do not prevent ordinary work.
func executionIndex(repo MutationRepository, cfg *config.Config, t *ticket.Ticket) (map[string]*ticket.Ticket, error) {
	if !t.IsAgentEpic() && t.Parent == "" {
		return map[string]*ticket.Ticket{t.ID: t}, nil
	}
	stored, err := repo.List()
	if err != nil {
		return nil, err
	}
	index := make(map[string]*ticket.Ticket, len(stored))
	dir := filepath.Clean(config.ExpandTilde(cfg.TicketsDir))
	diskBacked := false
	for _, st := range stored {
		if st.FilePath != "" && filepath.Clean(filepath.Dir(st.FilePath)) == dir {
			diskBacked = true
		}
		if !t.IsAgentEpic() && st.Ticket.ID != t.Parent {
			continue
		}
		fresh, err := repo.Get(st.Ticket.ID)
		if errors.Is(err, ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			// Discovery of an unrelated malformed file is not a requested
			// participant read. Known children and the requested parent are.
			if st.Ticket.Parent == t.ID || st.Ticket.ID == t.Parent || st.Ticket.ID == t.ID {
				return nil, err
			}
			continue
		}
		index[fresh.Ticket.ID] = fresh.Ticket
	}
	// A local creation can precede the watcher's first listing of a child.
	if diskBacked {
		files, err := ticket.ListFiles(dir)
		if err != nil {
			return nil, err
		}
		for _, path := range files {
			if !t.IsAgentEpic() && filepath.Base(path) != t.Parent+".md" {
				continue
			}
			fresh, err := ticket.ParseFile(path)
			if err != nil {
				continue
			}
			if ticket.IsCanonicalPath(path, fresh.ID) {
				index[fresh.ID] = fresh
			}
		}
	}
	index[t.ID] = t
	return index, nil
}

func executionBranch(cfg *config.Config, t *ticket.Ticket) string {
	if branch := strings.TrimSpace(t.Branch); branch != "" {
		return branch
	}
	id := t.ID
	if cfg.BranchNamingFor(t.Path).Mode == config.BranchNamingModeSlug {
		if slug := worktree.Slug(t.Title()); slug != "" {
			id = slug + "-" + id
		}
	}
	return worktree.BranchName(cfg.BranchPrefixFor(t.Path), id)
}

func firstNonempty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
