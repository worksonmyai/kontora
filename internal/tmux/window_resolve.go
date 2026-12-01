package tmux

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

var tmuxFormatLiteral = strings.NewReplacer("#", "##", ",", "#,", "}", "#}")

// ResolveExactWindowIdentity is a compatibility lookup for callers without a
// recorded identity. It takes one server snapshot and rejects duplicate names
// rather than letting tmux choose a window by index, prefix or current link.
func ResolveExactWindowIdentity(ctx context.Context, session, window string) (WindowIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	filter := fmt.Sprintf("#{&&:#{==:#{session_name},%s},#{==:#{window_name},%s}}",
		tmuxFormatLiteral.Replace(session), tmuxFormatLiteral.Replace(window))
	// Keep window names out of the tab-delimited identity output.
	out, err := exec.CommandContext(ctx, "tmux", "-N", "-u", "list-windows", "-a", "-f", filter, "-F", identityFormat).CombinedOutput()
	if err != nil {
		return WindowIdentity{}, fmt.Errorf("resolving tmux window: %s: %w", strings.TrimSpace(string(out)), err)
	}
	if len(out) == 0 {
		return WindowIdentity{}, fmt.Errorf("no exact tmux window %q in session %q", window, session)
	}
	if strings.Contains(strings.TrimSuffix(string(out), "\n"), "\n") {
		return WindowIdentity{}, fmt.Errorf("ambiguous tmux window %q in session %q", window, session)
	}
	return parseWindowIdentity(string(out))
}
