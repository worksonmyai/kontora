package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
)

func TestPluginAppBindings(t *testing.T) {
	for _, key := range []string{"KONTORA_URL", cli.AssistantThreadEnv, config.TicketEnvVar} {
		t.Setenv(key, "")
	}
	t.Setenv(config.PathEnvVar, "ignored.yaml")
	args := []string{"--prefix=rel", "release", "--project=repo", "--agent=worker", "--config=board.yaml"}
	for i, arg := range args {
		missing := slices.Concat(args[:i], args[i+1:])
		_, _, err := parsePluginApp(newFlagSet("plugin app"), missing)
		require.Error(t, err, "omitted %s", arg)
	}
	m, opts, err := parsePluginApp(newFlagSet("plugin app"), args)
	require.NoError(t, err)
	require.Equal(t, []string{"board.yaml"}, m.Configs)
	require.False(t, m.Apply)
	want := cli.PluginAppOptions{Instance: "release", Prefix: "rel", Project: "repo", Agent: "worker"}
	require.Equal(t, want, opts)

	want.Digest = strings.Repeat("a", 64)
	want.Automations = true
	m, opts, err = parsePluginApp(newFlagSet("plugin app"), append(args, "--automations", "--apply", want.Digest))
	require.NoError(t, err)
	require.True(t, m.Apply)
	require.Equal(t, want, opts)
}

func TestPluginAppRestrictions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.yaml")
	args := []string{"plugin", "app", "release", "--config", path, "--prefix", "rel", "--project", "repo", "--agent", "worker"}
	for _, tc := range []struct {
		env, want string
	}{
		{"KONTORA_URL=http://127.0.0.1:1", "remote mode"},
		{"KONTORA_ASSISTANT_THREAD=thread", "remote mode"},
		{"KONTORA_TICKET_ID=tst-running", "stage agent"},
	} {
		for _, extra := range [][]string{nil, {"--apply", strings.Repeat("a", 64)}} {
			out, err := runCLI(t, []string{tc.env}, append(args, extra...)...)
			require.Error(t, err)
			require.Contains(t, out, tc.want)
			require.NotContains(t, out, path)
		}
	}
	for _, extra := range [][]string{{"--apply"}, {"--apply="}, {"--apply=a", "--apply=b"}, {"--config", "other.yaml"}, {"--prefix=other"}, {"--url=other"}, {"--token=other"}} {
		out, err := runCLI(t, nil, append(args, extra...)...)
		require.Error(t, err)
		require.Contains(t, out, "flag")
		require.NotContains(t, out, path)
	}
	out, err := runCLI(t, []string{"KONTORA_TICKET_ID=tst-running"}, "plugin", "app", "--help")
	require.NoError(t, err)
	require.Contains(t, out, "-apply digest")
	require.Contains(t, out, "not available to stage agents")
}
