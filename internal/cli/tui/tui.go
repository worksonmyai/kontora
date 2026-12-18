package tui

import (
	"context"
	"fmt"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/config"
)

// Run starts the interactive TUI. It auto-detects the data source
// (daemon API or file-based) and launches a fullscreen Bubble Tea program.
func Run(cfg *config.Config) error {
	return run(newSource(cfg))
}

// RunRemote uses the selected daemon without local discovery or file fallback.
func RunRemote(client *remote.Client) error {
	return run(&apiSource{client: client})
}

func run(src Source) error {
	m := newModel(src)

	p := tea.NewProgram(m, tea.WithAltScreen())

	if src.Connected() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ch := src.Subscribe(ctx)
		if ch != nil {
			go func() {
				for ev := range ch {
					p.Send(taskUpdatedMsg(ev))
				}
			}()
		}
	}

	result, err := p.Run()
	if err != nil {
		return fmt.Errorf("TUI: %w", err)
	}

	if final, ok := result.(model); ok && final.attachTarget != "" {
		return attachFromTUI(src, final.attachTarget)
	}
	return nil
}

func attachFromTUI(src Source, id string) error {
	s, ok := src.(*apiSource)
	if !ok || !s.AttachmentAvailable() {
		return attachmentError(src)
	}
	if _, err := s.FetchConfig(); err != nil {
		return fmt.Errorf("cannot verify board for attachment: %w", err)
	}
	if !s.AttachmentAvailable() {
		return errAttachmentUnavailable
	}
	return cli.AttachTicket(s.localConfig, id, false)
}
