package daemon

import (
	"crypto/rand"
	"fmt"
	"os"
	"regexp"

	"github.com/worksonmyai/kontora/internal/config"
)

type claudeHookChannels struct {
	idle    string
	compact string
}

// Generate channels for each launch, not for each ticket or conversation. A
// resume and its fresh fallback have different settings even in the same window
// slot, and a delayed hook from an earlier process cannot wake the new waiter.
func newClaudeHookChannels(agent config.Agent, checkpoint bool) claudeHookChannels {
	if !agent.IsClaude() {
		return claudeHookChannels{}
	}
	scope := "kontora-" + rand.Text()
	ch := claudeHookChannels{idle: scope + "-idle"}
	if checkpoint {
		ch.compact = scope + "-compact"
	}
	return ch
}

var hookChannelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// Stop signals a completed turn; Notification handles idling without a clean
// Stop. PostCompact is separate so it cannot wake the runner's idle loop. The
// hook's tmux client uses the server inherited from its pane via TMUX.
func writeHooksSettings(idleChannel, compactChannel string) (string, error) {
	if !hookChannelPattern.MatchString(idleChannel) || (compactChannel != "" &&
		(!hookChannelPattern.MatchString(compactChannel) || compactChannel == idleChannel)) {
		return "", fmt.Errorf("invalid Claude hook channels")
	}
	waitCmd := "tmux wait-for -S " + idleChannel
	hooks := fmt.Sprintf(`"Stop":[{"matcher":"","hooks":[{"type":"command","command":"%s"}]}],"Notification":[{"matcher":"idle_prompt","hooks":[{"type":"command","command":"%s"}]}]`, waitCmd, waitCmd)
	if compactChannel != "" {
		hooks += fmt.Sprintf(`,"PostCompact":[{"matcher":"","hooks":[{"type":"command","command":"tmux wait-for -S %s"}]}]`, compactChannel)
	}
	settings := `{"hooks":{` + hooks + `}}`
	f, err := os.CreateTemp("", "kontora-settings-*.json")
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(settings); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
