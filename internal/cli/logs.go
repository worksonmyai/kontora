package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
)

// Logs prints the agent log for a ticket. If stage is empty, it shows the most
// recent log file by modification time, falling back to ticket history when
// no log files exist. A named stage never substitutes another stage's log.
func Logs(tasksDir, logsDir, taskID, stage string, w io.Writer) error {
	tasksDir = config.ExpandTilde(tasksDir)
	logsDir = config.ExpandTilde(logsDir)
	resolvedID, err := resolveTaskID(tasksDir, taskID)
	if err != nil {
		return err
	}

	return LogsExactWithConfig(&config.Config{TicketsDir: tasksDir, LogsDir: logsDir}, resolvedID, stage, w)
}

// LogsExact retains fallback selection for legacy daemon requests without stage_only.
func LogsExact(tasksDir, logsDir, resolvedID, stage string, w io.Writer) error {
	return logsExactWithConfig(&config.Config{TicketsDir: tasksDir, LogsDir: logsDir}, resolvedID, stage, w, true)
}

// LogsExactWithConfig reads an already resolved ticket, including evaluation
// logs for configured conditions, without falling back when a stage is named.
func LogsExactWithConfig(cfg *config.Config, resolvedID, stage string, w io.Writer) error {
	return logsExactWithConfig(cfg, resolvedID, stage, w, false)
}

func logsExactWithConfig(cfg *config.Config, resolvedID, stage string, w io.Writer, legacyFallback bool) error {
	tasksDir := config.ExpandTilde(cfg.TicketsDir)
	logsDir := config.ExpandTilde(cfg.LogsDir)
	logDir := filepath.Join(logsDir, resolvedID)
	if stage != "" {
		if !session.ValidLogStage(stage) {
			return fmt.Errorf("invalid log stage %q", stage)
		}
		path := session.LogPath(logsDir, resolvedID, stage)
		var graph bool
		if t, err := ticket.ParseFile(filepath.Join(tasksDir, resolvedID+".md")); err == nil {
			if data, condition, err := ReadConditionLog(logDir, cfg.Pipelines[t.Pipeline].Graph, stage); condition {
				switch {
				case errors.Is(err, os.ErrNotExist):
					_, err = fmt.Fprintln(w, "No condition log found.")
				case err == nil:
					_, err = w.Write(data)
				}
				return err
			}
			if graphPath, _, isGraph := GraphRunLog(t, logsDir, stage, -1); isGraph {
				path, graph = graphPath, true
			}
		}
		if path == "" {
			return fmt.Errorf("no log found for stage %q: %w", stage, os.ErrNotExist)
		}
		err := printFile(logDir, path, w)
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !legacyFallback || graph {
			return fmt.Errorf("no log found for stage %q: %w", stage, err)
		}
	}

	entries, err := os.ReadDir(logDir)
	if err != nil {
		return printTaskHistory(tasksDir, resolvedID, w)
	}

	var newest string
	var newestTime int64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".log") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().UnixNano() > newestTime {
			newestTime = info.ModTime().UnixNano()
			newest = entry.Name()
		}
	}

	if newest == "" {
		return printTaskHistory(tasksDir, resolvedID, w)
	}

	return printFile(logDir, filepath.Join(logDir, newest), w)
}

// StageActivity returns the structured activity tape for one run of a stage.
// When that run has no sidecar it returns tape == nil and plaintext:
// <stage>.log for legacy runs, or <node>.<visit_id>.log for graph runs.
// This is the permanent case for agents that write no session JSONL.
//
// A named stage with no activity of its own returns os.ErrNotExist. An empty
// stage keeps the newest-log fallback.
func StageActivity(tasksDir, logsDir, taskID, stage string, run int) (tape *logfmt.Tape, content string, err error) {
	tasksDir = config.ExpandTilde(tasksDir)
	resolvedID, err := resolveTaskID(tasksDir, taskID)
	if err != nil {
		return nil, "", err
	}
	expandedLogsDir := config.ExpandTilde(logsDir)

	if stage == "" {
		var buf bytes.Buffer
		if err := Logs(tasksDir, logsDir, resolvedID, "", &buf); err != nil {
			return nil, "", err
		}
		return nil, buf.String(), nil
	}

	t, err := ticket.ParseFile(filepath.Join(tasksDir, resolvedID+".md"))
	if err != nil {
		return nil, "", err
	}
	if t.IsImportedRun(stage, run) {
		return nil, "", fmt.Errorf("imported run has no local activity: %w", os.ErrNotExist)
	}

	path := session.LogPath(expandedLogsDir, resolvedID, stage)
	if graphPath, _, graph := GraphRunLog(t, expandedLogsDir, stage, run); graph {
		path = graphPath
	}
	a, err := session.OpenActivityLog(expandedLogsDir, resolvedID, stage, run, path)
	if err != nil {
		return nil, "", err
	}
	defer a.Close()
	if a.Source == "events" {
		tape, err := a.Tape()
		return tape, "", err
	}
	content, _, _, err = a.Content(0)
	return nil, content, err
}

// ResolveTicketID expands a ticket ID prefix against the tickets directory.
// It is the same resolution the daemon and the remote client do, including the
// refusal to guess when a prefix matches more than one ticket.
func ResolveTicketID(ticketsDir, input string) (string, error) {
	return store.NewDiskRepo(ticketsDir).Resolve(input)
}

func resolveTaskID(tasksDir, input string) (string, error) {
	return ResolveTicketID(tasksDir, input)
}

// ReadLogFile reads the supplied path within logDir without selecting a fallback.
func ReadLogFile(logDir, path string) ([]byte, error) {
	name, err := filepath.Rel(logDir, path)
	if err != nil {
		return nil, fmt.Errorf("resolve log path: %w", err)
	}
	if !filepath.IsLocal(name) {
		return nil, fmt.Errorf("log path %q is outside ticket directory", path)
	}
	root, err := os.OpenRoot(logDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(name)
}

func printFile(logDir, path string, w io.Writer) error {
	data, err := ReadLogFile(logDir, path)
	if err != nil {
		return fmt.Errorf("reading log: %w", err)
	}
	_, err = w.Write(data)
	return err
}

func printTaskHistory(tasksDir, taskID string, w io.Writer) error {
	t, err := ticket.ParseFile(filepath.Join(tasksDir, taskID+".md"))
	if err != nil {
		fmt.Fprintln(w, "no logs found")
		return nil //nolint:nilerr // intentional: missing/unparseable ticket file means no history to show
	}

	if len(t.History) == 0 {
		fmt.Fprintln(w, styleFaint.Render("no logs found"))
		return nil
	}

	pad := lipgloss.NewStyle().PaddingRight(2)
	headers := []string{"STAGE", "AGENT", "EXIT", "STARTED", "COMPLETED"}
	tbl := table.New().
		Headers(headers...).
		Border(lipgloss.HiddenBorder()).
		StyleFunc(func(row, col int) lipgloss.Style {
			if row == table.HeaderRow {
				return pad.Bold(true).Faint(true)
			}
			if col == 2 { // EXIT column
				return pad
			}
			return pad
		})

	for _, h := range t.History {
		started := "—"
		if h.StartedAt != nil {
			started = h.StartedAt.Format("2006-01-02 15:04:05")
		}
		completed := "—"
		if h.CompletedAt != nil {
			completed = h.CompletedAt.Format("2006-01-02 15:04:05")
		}
		exitCode := fmt.Sprintf("%d", h.ExitCode)
		tbl.Row(historyStage(h), h.Agent, exitCode, started, completed)
	}

	fmt.Fprintln(w, tbl.Render())
	return nil
}
