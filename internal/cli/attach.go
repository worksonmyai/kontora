package cli

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/creack/pty/v2"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/launchjournal"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/tmux"
)

// ErrCancelled is returned when the user cancels an interactive picker.
var ErrCancelled = errors.New("cancelled")

// Attach connects to a verified ticket terminal. An empty ID opens a picker.
// Attachments are read-only unless readWrite is true.
func Attach(cfg *config.Config, taskID string, readWrite bool) error {
	if taskID == "" {
		selected, rw, err := pickSession(cfg, readWrite)
		if err != nil {
			return err
		}
		if err := recheckAttachTarget(cfg, selected.target); err != nil {
			return err
		}
		return attachRecordedWindow(cfg, selected.target, rw)
	}
	if automation.IsID(taskID) {
		client, err := LocalClient(cfg)
		if err != nil {
			return err
		}
		return remote.Attach(context.Background(), client, taskID, readWrite)
	}
	target, err := resolveAttach(cfg, taskID)
	if err != nil {
		return err
	}
	return attachRecordedWindow(cfg, target, readWrite)
}

// AttachTicket connects to a verified local terminal by exact ticket ID.
func AttachTicket(cfg *config.Config, id string, readWrite bool) error {
	target, err := resolveAttachID(cfg, id)
	if err != nil {
		return err
	}
	return attachRecordedWindow(cfg, target, readWrite)
}

type attachTarget struct {
	record                        launchjournal.Record
	started, invocation, claimant string
}

func attachRecordedWindow(cfg *config.Config, target attachTarget, rw bool) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	cols, rows := uint16(80), uint16(24)
	if size, err := pty.GetsizeFull(os.Stdin); err == nil && size.Cols > 0 && size.Rows > 0 {
		cols, rows = size.Cols, size.Rows
	}
	viewer, err := tmux.OpenViewer(ctx, target.record.Window, fmt.Sprintf("kontora-native-view-%x", rand.Uint64()), cols, rows)
	if err != nil {
		return err
	}
	defer viewer.Close()
	// Viewer setup does tmux I/O; the ticket or its launch can change meanwhile.
	if err := recheckAttachTarget(cfg, target); err != nil {
		return err
	}
	cmd := viewer.AttachCommand(ctx, rw, true)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func recheckAttachTarget(cfg *config.Config, expected attachTarget) error {
	id := expected.record.TicketID
	current, err := resolveAttachID(cfg, id)
	if err != nil || current != expected {
		return fmt.Errorf("terminal for ticket %s changed: %w", id, errors.Join(launchjournal.ErrChanged, err))
	}
	return nil
}

func resolveAttach(cfg *config.Config, taskID string) (attachTarget, error) {
	id, err := resolveTaskID(config.ExpandTilde(cfg.TicketsDir), taskID)
	if err != nil {
		return attachTarget{}, err
	}
	return resolveAttachID(cfg, id)
}

func resolveAttachID(cfg *config.Config, id string) (attachTarget, error) {
	if !ticket.IsSafeID(id) {
		return attachTarget{}, fmt.Errorf("invalid ticket ID %q", id)
	}
	j, err := ticketLaunchJournal(cfg)
	if err != nil {
		return attachTarget{}, fmt.Errorf("cannot open launch journal for ticket %s: %w", id, err)
	}
	target, _, err := resolveLocalTerminal(cfg, j, id)
	return target, err
}

func resolveLocalTerminal(cfg *config.Config, j *launchjournal.Journal, id string) (attachTarget, *ticket.Ticket, error) {
	dir := config.ExpandTilde(cfg.TicketsDir)
	path := filepath.Join(dir, id+".md")
	checkTicket := func() (*ticket.Ticket, error) {
		if err := ticket.CheckBoardControl(dir); err != nil {
			return nil, err
		}
		if pending, err := store.HasPendingTransfer(dir, id); err != nil {
			return nil, err
		} else if pending {
			return nil, launchjournal.ErrChanged
		}
		t, err := ticket.ParseFile(path)
		if err != nil {
			return nil, err
		}
		if t.IsPassiveEpic() {
			return nil, fmt.Errorf("passive epic %s has no ticket terminal", id)
		}
		if t.ID != id || t.HasOwnershipMetadata() || t.ClaimedBy != "" && t.ClaimedBy != cfg.InstanceName {
			return nil, launchjournal.ErrChanged
		}
		return t, nil
	}
	cannotVerify := func(err error) error {
		return fmt.Errorf("cannot verify terminal for ticket %s: %w", id, err)
	}
	before, err := checkTicket()
	if errors.Is(err, os.ErrNotExist) {
		return attachTarget{}, nil, fmt.Errorf("ticket %s is gone: %w", id, errors.Join(launchjournal.ErrNoTerminal, err))
	}
	if err != nil {
		return attachTarget{}, nil, cannotVerify(err)
	}
	r, err := j.Load(id)
	if errors.Is(err, os.ErrNotExist) || err == nil && r.State != launchjournal.Ready && r.State != launchjournal.DebugShell {
		return attachTarget{}, nil, fmt.Errorf("no recorded terminal for ticket %s: %w", id, errors.Join(launchjournal.ErrNoTerminal, err))
	}
	if err != nil {
		return attachTarget{}, nil, cannotVerify(err)
	}
	target := localAttachTarget(r, before)
	if r.Started != "" && r.Started != target.started || r.State == launchjournal.Ready && r.Invocation != target.invocation {
		return attachTarget{}, nil, cannotVerify(launchjournal.ErrChanged)
	}
	present, err := tmux.InspectWindowIdentity(r.Window)
	if err != nil {
		return attachTarget{}, nil, cannotVerify(err)
	}
	if !present {
		return attachTarget{}, nil, fmt.Errorf("recorded terminal for ticket %s is gone: %w", id, launchjournal.ErrNoTerminal)
	}
	t, err := checkTicket()
	if err != nil {
		return attachTarget{}, nil, cannotVerify(err)
	}
	after, err := j.Load(id)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return attachTarget{}, nil, cannotVerify(err)
	}
	if err != nil || localAttachTarget(after, t) != target {
		return attachTarget{}, nil, cannotVerify(errors.Join(launchjournal.ErrChanged, err))
	}
	return target, t, nil
}

func localAttachTarget(r launchjournal.Record, t *ticket.Ticket) attachTarget {
	var started time.Time
	if t.StartedAt != nil {
		started = *t.StartedAt
	}
	return attachTarget{r, started.UTC().Format(time.RFC3339Nano), t.InvocationID, t.ClaimedBy}
}

// attachItem combines a verified terminal with ticket metadata for the picker.
type attachItem struct {
	id     string
	target attachTarget
	title  string
	stage  string
	agent  string
	dur    string
}

// attachModel is the Bubble Tea model for the session picker.
type attachModel struct {
	items     []attachItem
	cursor    int
	readWrite bool
	cancelled bool
}

func (m attachModel) Init() tea.Cmd { return nil }

func (m attachModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if msg, ok := msg.(tea.KeyMsg); ok {
		switch msg.String() {
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(m.items)-1 {
				m.cursor++
			}
		case "tab":
			m.readWrite = !m.readWrite
		case "enter":
			return m, tea.Quit
		case "q", "esc", "ctrl+c":
			m.cancelled = true
			return m, tea.Quit
		}
	}
	return m, nil
}

var (
	styleSel = lipgloss.NewStyle().Bold(true)
	styleDim = lipgloss.NewStyle().Faint(true)
	styleRO  = lipgloss.NewStyle().Foreground(lipgloss.Color("2")) // green
	styleRW  = lipgloss.NewStyle().Foreground(lipgloss.Color("1")) // red
)

func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n-3]) + "..."
}

func (m attachModel) View() string {
	var b strings.Builder
	b.WriteString("Select a ticket terminal to attach:\n\n")

	for i, item := range m.items {
		line := fmt.Sprintf("%-10s %-42s %-10s %-16s %s",
			item.id, truncate(item.title, 40), truncate(item.stage, 10), truncate(item.agent, 16), item.dur)

		if i == m.cursor {
			fmt.Fprintf(&b, "▸ %s\n", styleSel.Render(line))
		} else {
			fmt.Fprintf(&b, "  %s\n", styleDim.Render(line))
		}
	}

	b.WriteByte('\n')
	if m.readWrite {
		b.WriteString(styleRW.Render("[RW]"))
	} else {
		b.WriteString(styleRO.Render("[RO]"))
	}
	b.WriteString("  j/k navigate · enter attach · tab toggle RO/RW · q cancel\n")

	return b.String()
}

func pickSession(cfg *config.Config, readWrite bool) (attachItem, bool, error) {
	items, err := buildAttachItems(cfg)
	if err != nil {
		return attachItem{}, false, err
	}
	if len(items) == 0 {
		return attachItem{}, false, fmt.Errorf("no attachable ticket terminals for board %q", cfg.TicketsDir)
	}

	m := attachModel{
		items:     items,
		readWrite: readWrite,
	}
	p := tea.NewProgram(m)
	result, err := p.Run()
	if err != nil {
		return attachItem{}, false, fmt.Errorf("picker: %w", err)
	}
	final := result.(attachModel)
	if final.cancelled {
		return attachItem{}, false, ErrCancelled
	}
	return final.items[final.cursor], final.readWrite, nil
}

func buildAttachItems(cfg *config.Config) ([]attachItem, error) {
	j, err := ticketLaunchJournal(cfg)
	if err != nil {
		return nil, fmt.Errorf("cannot open launch journal for board %q: %w", cfg.TicketsDir, err)
	}
	records, err := j.List()
	if err != nil {
		return nil, fmt.Errorf("cannot read launch journal for board %q: %w", cfg.TicketsDir, err)
	}

	var items []attachItem
	var verificationErrors []error
	for _, record := range records {
		if record.State != launchjournal.Ready && record.State != launchjournal.DebugShell {
			continue
		}
		target, t, err := resolveLocalTerminal(cfg, j, record.TicketID)
		if err != nil {
			if !errors.Is(err, launchjournal.ErrNoTerminal) && !errors.Is(err, launchjournal.ErrChanged) {
				verificationErrors = append(verificationErrors, err)
			}
			continue
		}
		if target.record != record {
			continue
		}
		item := attachItem{
			target: target,
			id:     record.TicketID,
			title:  "—",
			stage:  "—",
			agent:  "—",
			dur:    "—",
		}

		if title := t.Title(); title != "" {
			item.title = title
		}
		if t.Stage != "" {
			item.stage = t.Stage
		}
		if agent := app.ResolveViewAgent(cfg, t); agent != "" {
			item.agent = agent
		}
		if t.StartedAt != nil {
			item.dur = FormatDuration(time.Since(*t.StartedAt))
		}

		items = append(items, item)
	}
	if len(items) == 0 {
		return nil, errors.Join(verificationErrors...)
	}
	return items, nil
}
