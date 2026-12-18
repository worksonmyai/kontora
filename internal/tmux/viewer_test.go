package tmux

import (
	"context"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestViewerGuardsReusedServer(t *testing.T) {
	skipIfNoTmux(t)
	ctx := context.Background()
	id, err := newWindowIdentity(testSession, "viewer-target-"+randomSuffix(), t.TempDir(), "sleep 30")
	require.NoError(t, err)
	t.Cleanup(func() { _ = KillWindowIdentity(id) })
	view, err := OpenViewer(ctx, id, "kontora-view-"+randomSuffix(), 80, 24)
	require.NoError(t, err)
	defer view.Close()
	other, err := newWindowIdentity(testSession, "viewer-sibling-"+randomSuffix(), t.TempDir(), "sleep 30")
	require.NoError(t, err)
	t.Cleanup(func() { _ = KillWindowIdentity(other) })
	for _, field := range []string{"pid", "start time"} {
		t.Run(field, func(t *testing.T) {
			stale := *view
			if field == "pid" {
				stale.identity.ServerPID++
			} else {
				stale.identity.ServerStartedAt++
			}
			const blocked = "kontora-viewer-identity-changed"
			out, err := stale.run(ctx, id.WindowID, "link-window", "-k", "-s", other.WindowID, "-t", stale.WindowTarget())
			require.Error(t, err)
			assert.Contains(t, out, blocked)
			attach, err := stale.AttachCommand(ctx, true, false).CombinedOutput()
			var status *exec.ExitError
			require.ErrorAs(t, err, &status)
			assert.NotZero(t, status.ExitCode())
			assert.Contains(t, string(attach), blocked)
			out, err = stale.run(ctx, stale.WindowTarget(), "refresh-client", "-t", "/no/such/client")
			require.Error(t, err)
			assert.Contains(t, out, blocked)
			stale.Close()
			actual, err := exec.Command("tmux", "list-windows", "-t", view.SessionID(), "-F", "#{window_id}").CombinedOutput()
			require.NoError(t, err, "%s", actual)
			assert.Equal(t, id.WindowID+"\n", string(actual))
		})
	}
}

func TestViewerClosePreservesLastLink(t *testing.T) {
	skipIfNoTmux(t)
	for _, tt := range []struct {
		name      string
		lastLink  bool
		duplicate bool
	}{
		{name: "shared"},
		{name: "last link", lastLink: true},
		{name: "duplicate links in last session", lastLink: true, duplicate: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id, err := newWindowIdentity("viewer-origin-"+randomSuffix(), "run", t.TempDir(), "sleep 30")
			require.NoError(t, err)
			t.Cleanup(func() { _ = KillWindowIdentity(id) })
			view, err := OpenViewer(t.Context(), id, "kontora-view-"+randomSuffix(), 80, 24)
			require.NoError(t, err)
			if tt.duplicate {
				controlTmux(t, "link-window", "-s", id.WindowID, "-t", view.SessionID()+":99")
			}
			if tt.lastLink {
				controlTmux(t, "kill-session", "-t", id.SessionID)
			}
			view.Close()
			view.Close()
			present, err := InspectWindowIdentity(id)
			require.NoError(t, err)
			assert.True(t, present)
			err = exec.Command("tmux", "has-session", "-t", view.SessionID()).Run()
			if tt.lastLink {
				require.NoError(t, err)
			} else {
				require.Error(t, err, "shared viewer session should be cleaned up")
			}
		})
	}
}

func TestViewerRejectsAdditionalWindow(t *testing.T) {
	skipIfNoTmux(t)
	for _, when := range []string{"during setup", "before attach"} {
		t.Run(when, func(t *testing.T) {
			id, err := newWindowIdentity(testSession, "viewer-target-"+randomSuffix(), t.TempDir(), "sleep 30")
			require.NoError(t, err)
			t.Cleanup(func() { _ = KillWindowIdentity(id) })
			viewer := "kontora-view-" + randomSuffix()
			if when == "during setup" {
				const hook = "after-new-session[9999]"
				controlTmux(t, "set-hook", "-g", hook, "new-window -d -- /bin/sleep 30")
				t.Cleanup(func() { controlTmux(t, "set-hook", "-gu", hook) })
				_, err := OpenViewer(t.Context(), id, viewer, 80, 24)
				require.ErrorContains(t, err, "viewer must contain only the requested window")
			} else {
				view, err := OpenViewer(t.Context(), id, viewer, 80, 24)
				require.NoError(t, err)
				defer view.Close()
				controlTmux(t, "new-window", "-d", "-t", view.SessionID()+":", "--", "/bin/sleep", "30")
				out, err := view.AttachCommand(t.Context(), true, false).CombinedOutput()
				require.Error(t, err)
				assert.Contains(t, string(out), "kontora-viewer-identity-changed")
				view.Close()
			}
			err = exec.Command("tmux", "has-session", "-t", "="+viewer).Run()
			require.Error(t, err, "isolated session must be cleaned up")
			present, err := InspectWindowIdentity(id)
			require.NoError(t, err)
			assert.True(t, present)
		})
	}
}

func TestViewerGuardedCommandListQuoting(t *testing.T) {
	skipIfNoTmux(t)
	id, err := newWindowIdentity(testSession, "viewer-target-"+randomSuffix(), t.TempDir(), "sleep 30")
	require.NoError(t, err)
	t.Cleanup(func() { _ = KillWindowIdentity(id) })
	view, err := OpenViewer(t.Context(), id, "kontora-view-"+randomSuffix(), 80, 24)
	require.NoError(t, err)
	defer view.Close()
	target := view.WindowTarget()
	for _, value := range []string{
		"plain",
		"a ; display-message -p injected",
		`it's "quoted" \; display-message -p injected`,
		"#{session_name} $HOME",
	} {
		t.Run(value, func(t *testing.T) {
			out, err := view.runGuarded(t.Context(), target, view.guard(target),
				[]string{"set-option", "-w", "-t", target, "@kontora-quote", value},
				[]string{"show-options", "-wv", "-t", target, "@kontora-quote"})
			require.NoError(t, err, "%s", out)
			assert.Equal(t, value, out, "each argument stays one tmux argument")
		})
	}
}
