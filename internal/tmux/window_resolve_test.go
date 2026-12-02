package tmux

import (
	"context"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveExactWindowIdentity(t *testing.T) {
	skipIfNoTmux(t)
	ctx := context.Background()
	session := "exact-" + randomSuffix()
	other := session + "-prefix"
	for _, name := range []string{session, other} {
		t.Cleanup(func() { _ = exec.Command("tmux", "-N", "kill-session", "-t", "="+name).Run() })
	}
	first, err := newWindowIdentity(session, "ticket", t.TempDir(), "sleep 30")
	require.NoError(t, err)
	_, err = newWindowIdentity(other, "ticket", t.TempDir(), "sleep 30")
	require.NoError(t, err)
	literal, err := newWindowIdentity(session, "ticket#,##{window_id#}", t.TempDir(), "sleep 30")
	require.NoError(t, err)

	for _, tt := range []struct {
		session, window string
		want            WindowIdentity
	}{
		{session, "ticket", first},
		{session, "ticket,#{window_id}", literal},
		{"exact", "ticket", WindowIdentity{}},
		{session, "tick", WindowIdentity{}},
		{session, first.WindowID, WindowIdentity{}},
		{session, "0", WindowIdentity{}},
	} {
		t.Run(tt.session+"/"+tt.window, func(t *testing.T) {
			got, err := ResolveExactWindowIdentity(ctx, tt.session, tt.window)
			if tt.want == (WindowIdentity{}) {
				require.ErrorContains(t, err, "no exact tmux window")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.want, got)
		})
	}

	_, err = newWindowIdentity(session, "ticket", t.TempDir(), "sleep 30")
	require.NoError(t, err)
	got, err := ResolveExactWindowIdentity(ctx, session, "ticket")
	require.ErrorContains(t, err, "ambiguous")
	assert.Empty(t, got)
}
