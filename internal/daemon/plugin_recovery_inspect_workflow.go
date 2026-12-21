package daemon

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/config"

	"github.com/worksonmyai/kontora/internal/ticket"
)

func recoveryEntries(dir string) ([]os.DirEntry, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("invalid recovery directory %s", dir)
	}
	return os.ReadDir(dir)
}

func recoveryJSON(path string, dst any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("nonregular recovery record %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if dst == nil {
		if !jsontext.Value(data).IsValid() {
			return fmt.Errorf("invalid recovery record %s", path)
		}
	} else if err := json.Unmarshal(data, dst, json.RejectUnknownMembers(true), jsonv1.FormatDurationAsNano(true)); err != nil {
		return fmt.Errorf("invalid recovery record %s: %w", path, err)
	}
	return nil
}

func (c *recoveryInspection) releases(dir string) error {
	entries, err := recoveryEntries(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if pluginReleaseDirEntry(e) {
			files, err := os.ReadDir(path)
			if err != nil {
				return err
			}
			for _, file := range files {
				if err := c.release(filepath.Join(path, file.Name()), true); err != nil {
					return err
				}
			}
		} else if err := c.release(path, false); err != nil {
			return err
		}
	}
	return nil
}

func (c *recoveryInspection) release(path string, plugin bool) error {
	if err := recoveryJSON(path, nil); err != nil {
		return err
	}
	e, err := readWorkflowEvent(path)
	if err != nil {
		return fmt.Errorf("read workflow release %s: %w", path, err)
	}
	if plugin != (e.Kind == "plugin") || filepath.Base(path) != e.Receipt.ID+".json" {
		return fmt.Errorf("misplaced workflow release %s", path)
	}
	for _, a := range e.Applications {
		if a.Applied {
			continue
		}
		source := fmt.Sprintf("pending release %s ticket %s wait %s", e.Receipt.ID, a.TicketID, a.WaitID)
		if plugin {
			var match *ticket.WorkflowWait
			for i := range a.After.State.WaitHistory {
				w := &a.After.State.WaitHistory[i]
				if w.ID != a.WaitID {
					continue
				}
				if match != nil {
					return fmt.Errorf("%s: ambiguous wait history", source)
				}
				match = w
			}
			if match == nil || !ticket.IsPluginWaitKind(match.Kind) || match.Receipt == nil || match.Receipt.ID != e.Receipt.ID {
				return fmt.Errorf("%s: missing plugin wait evidence", source)
			}
			if err := c.mode(match.Kind, source+" request "+e.Human.RequestID); err != nil {
				return err
			}
		}
		if err := c.wait(a.After.State.Wait, source); err != nil {
			return err
		}
		for _, node := range []*config.WorkflowNode{a.After.Next, a.After.Wait} {
			if node != nil && (node.Type == "action" || node.Type == "wait" && ticket.IsPluginWaitKind(node.Mode)) {
				if err := c.mode(node.Mode, source+" destination "+node.ID); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// A journal can survive a missing ticket or a changed cursor. Enumerate logs
// independently rather than looking only at tickets still on the board.
func (c *recoveryInspection) logs() error {
	dir := expandTilde(c.cfg.LogsDir)
	entries, err := recoveryEntries(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		id := e.Name()
		if e.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("ambiguous recovery log %s", filepath.Join(dir, id))
		}
		if !e.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(dir, id))
		if err != nil {
			return err
		}
		for _, file := range files {
			path := filepath.Join(dir, id, file.Name())
			if err := c.logRecord(id, path); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *recoveryInspection) logRecord(id, path string) error {
	switch filepath.Base(path) {
	case "invocation.json":
		if err := recoveryJSON(path, nil); err != nil {
			return err
		}
		rec, err := loadExecution(c.cfg, id)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", path, err)
		}
		if rec.NodeKind != "action" || rec.Phase == "acknowledged" {
			return nil
		}
		source := fmt.Sprintf("ticket %s action %s invocation %s", id, rec.TicketStage, rec.Invocation.ID)
		g := c.cfg.Pipelines[rec.Pipeline].Graph
		if g == nil {
			return fmt.Errorf("%s: missing workflow", source)
		}
		if err := c.verifyDefinition(&ticket.Ticket{Path: rec.RepoPath}, g, rec.Invocation.DefinitionFingerprint, source); err != nil {
			return err
		}
		n, ok := g.Node(rec.TicketStage)
		if !ok || n.Type != "action" {
			return fmt.Errorf("%s: unknown action", source)
		}
		if err := c.mode(n.Mode, source); err != nil {
			return err
		}
	case "workflow-probe.json":
		var j workflowProbeJournal
		if err := recoveryJSON(path, &j); err != nil {
			return err
		}
		if j.TicketID != id || j.Active == nil || j.Active.Wait == nil || j.Active.Wait.ID != j.WaitID {
			return fmt.Errorf("invalid probe %s", path)
		}
		if err := c.wait(j.Active.Wait, "ticket "+id+" probe "+j.PollID); err != nil {
			return err
		}
	case "workflow-control.json":
		var j workflowControlTransition
		if err := recoveryJSON(path, &j); err != nil {
			return err
		}
		if j.TicketID != id || j.After == nil || j.WaitID == "" {
			return fmt.Errorf("invalid control transition %s", path)
		}
		source := "ticket " + id + " pending control " + j.WaitID
		if err := c.wait(j.After.Wait, source); err != nil {
			return err
		}
		for i := range j.After.WaitHistory {
			if w := &j.After.WaitHistory[i]; w.ID == j.WaitID {
				return c.wait(w, source)
			}
		}
	}
	return nil
}
