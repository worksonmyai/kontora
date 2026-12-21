package daemon

import (
	"crypto/sha256"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/jobs"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
)

// PluginRecoveryBlockers inspects offline recovery evidence for one instance.
// The caller must hold the daemon lock through inspection and any config edit.
// An error means the inspection was incomplete and must also prevent removal.
func PluginRecoveryBlockers(cfg *config.Config, path, name string) ([]string, error) {
	if cfg == nil || name == "" || cfg.DaemonLockPath() == "" || cfg.LogsDir == "" {
		return nil, errors.New("plugin recovery inspection requires a file-backed config and instance name")
	}
	board, err := config.DirectoryIdentity(cfg.TicketsDir)
	if err != nil {
		return nil, fmt.Errorf("inspect ticket board: %w", err)
	}
	lock := expandTilde(cfg.DaemonLockPath())
	journal := fmt.Sprintf("%s.events-%x", lock, sha256.Sum256([]byte(board)))
	rows, err := event.InspectUnresolved(journal, name)
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", journal, err)
	}
	pending, err := jobs.Blockers(lock, name, "")
	if err != nil {
		return nil, fmt.Errorf("inspect plugin jobs: %w", err)
	}
	check := recoveryInspection{cfg: cfg, name: name, blockers: pending}
	for _, d := range rows {
		check.addf("%s delivery %s event %s", d.State, d.Subscription, d.Event.ID)
	}
	if err := check.tickets(board); err != nil {
		return nil, err
	}
	if err := check.releases(filepath.Join(board, ".workflow-events")); err != nil {
		return nil, err
	}
	if err := check.logs(); err != nil {
		return nil, err
	}
	if err := check.automations(path); err != nil {
		return nil, err
	}
	slices.Sort(check.blockers)
	return slices.Compact(check.blockers), nil
}

type recoveryInspection struct {
	cfg      *config.Config
	name     string
	blockers []string
}

func (c *recoveryInspection) addf(format string, args ...any) {
	c.blockers = append(c.blockers, fmt.Sprintf(format, args...))
}

func (c *recoveryInspection) mode(mode, source string) error {
	owner, local, ok := strings.CutLast(mode, "/")
	if !ok || owner == "" || local == "" || strings.ContainsAny(mode, " \t\r\n") {
		return fmt.Errorf("%s: invalid plugin mode %q", source, mode)
	}
	if owner == c.name {
		c.addf("%s (%s)", source, mode)
	}
	return nil
}

func (c *recoveryInspection) wait(w *ticket.WorkflowWait, source string) error {
	if w == nil {
		return nil
	}
	if w.ID == "" || w.Kind == "" {
		return fmt.Errorf("%s: incomplete wait %s", source, w.ID)
	}
	if ticket.IsPluginWaitKind(w.Kind) {
		return c.mode(w.Kind, source+" wait "+w.ID)
	}
	return nil
}

func (c *recoveryInspection) verifyDefinition(t *ticket.Ticket, graph *config.WorkflowGraph, saved, source string) error {
	current, err := workflowFingerprint(c.cfg, t, graph)
	if err != nil {
		return fmt.Errorf("%s: cannot verify workflow definition: %w", source, err)
	}
	if current != saved {
		return fmt.Errorf("%s: workflow definition differs from saved execution", source)
	}
	return nil
}

func (c *recoveryInspection) tickets(board string) error {
	paths, err := ticket.ListFiles(board)
	if err != nil {
		return err
	}
	repo := store.NewDiskRepo(board)
	for _, path := range paths {
		st, err := repo.GetRegular(strings.TrimSuffix(filepath.Base(path), ".md"))
		if err != nil {
			return err
		}
		t := st.Ticket
		s := t.GraphState
		if s == nil {
			continue
		}
		source := fmt.Sprintf("ticket %s execution %s", t.ID, s.ExecutionID)
		if err := c.wait(s.Wait, source); err != nil {
			return err
		}
		if t.Status == ticket.StatusDone || t.Status == ticket.StatusCancelled || t.Status == ticket.StatusArchived {
			continue
		}
		graph := c.cfg.Pipelines[t.Pipeline].Graph
		if graph == nil {
			if s.Wait == nil {
				return fmt.Errorf("%s: unknown workflow %s", source, t.Pipeline)
			}
			continue
		}
		if s.Wait == nil {
			if err := c.verifyDefinition(t, graph, s.DefinitionFingerprint, source); err != nil {
				return err
			}
		}
		node, ok := graph.Node(t.Stage)
		if !ok {
			return fmt.Errorf("%s: unknown workflow node %s", source, t.Stage)
		}
		if node.Type == "action" {
			if err := c.mode(node.Mode, source+" action "+node.ID+" invocation "+t.InvocationID); err != nil {
				return err
			}
		}
		if node.Type == "wait" && s.Wait == nil && ticket.IsPluginWaitKind(node.Mode) {
			if err := c.mode(node.Mode, source+" wait node "+node.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *recoveryInspection) automations(path string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		return err
	}
	for _, scope := range []string{absolute, expandTilde(c.cfg.TicketsDir)} {
		runs, pending, err := automation.InspectRecovery("", scope, c.name)
		if err != nil {
			return fmt.Errorf("inspect automations for %s: %w", scope, err)
		}
		for _, e := range pending {
			c.addf("automation %s run %s pending completion %s", e.AutomationID, e.RunID, e.ID)
		}
		for _, r := range runs {
			if err := c.launch(r); err != nil {
				return fmt.Errorf("automation %s run %d: %w", r.AutomationID, r.N, err)
			}
		}
	}
	return nil
}

func (c *recoveryInspection) launch(r automation.Run) error {
	launch, err := readAutomationLaunch(r)
	if err != nil {
		return fmt.Errorf("read frozen launch: %w", err)
	}
	// Startup uses a case-insensitive decoder. Reject duplicate or ambiguous
	// hook lists before deciding that a saved launch needs no callbacks.
	path := filepath.Join(launch.Paths.Dir, "launch.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &automationLaunch{}, json.RejectUnknownMembers(true), jsonv1.FormatDurationAsNano(true)); err != nil {
		return fmt.Errorf("ambiguous frozen launch %s", path)
	}
	for _, specs := range launch.Hooks {
		for _, h := range specs {
			if h.PluginIdentity == "" && h.Run != "" {
				continue
			}
			if h.PluginIdentity == "" || h.Run != "" {
				return errors.New("ambiguous frozen hook")
			}
			if err := c.mode(h.Name, fmt.Sprintf("automation %s run %d invocation %s frozen hook", r.AutomationID, r.N, r.InvocationID)); err != nil {
				return err
			}
		}
	}
	return nil
}
