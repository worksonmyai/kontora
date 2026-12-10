package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
)

func TestParserFlagsMatchCommandTable(t *testing.T) {
	flagLine := regexp.MustCompile(`(?m)^  -(\S+)( \S+)?`)
	type flagSpec struct {
		name       string
		takesValue bool
	}
	for _, parent := range cli.Commands {
		check := func(path string, cmd cli.Command) {
			t.Run(path, func(t *testing.T) {
				out, err := runCLI(t, nil, append(strings.Fields(path), "-h")...)
				require.NoError(t, err, out)
				var actual, described []flagSpec
				for _, match := range flagLine.FindAllStringSubmatch(out, -1) {
					actual = append(actual, flagSpec{match[1], match[2] != ""})
				}
				for _, f := range cmd.AllFlags() {
					described = append(described, flagSpec{f.Name, f.TakesValue()})
					if f.Short != "" {
						described = append(described, flagSpec{f.Short, f.TakesValue()})
					}
				}
				assert.ElementsMatch(t, described, actual)
			})
		}
		check(parent.Name, parent)
		for _, child := range parent.Subcommands {
			check(parent.Name+" "+child.Name, child)
		}
	}
}

func TestHelpBeforeExecutionChecks(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	const secret = "synthetic-help-credential"
	missing := filepath.Join(t.TempDir(), "no-config.yaml")
	remote := []string{"KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=" + secret, config.PathEnvVar + "=" + missing}
	stage := []string{config.TicketEnvVar + "=test-running", config.PathEnvVar + "=" + missing}
	for _, tc := range []struct {
		path, want string
		env        []string
	}{
		{"search", "QUERY", remote},
		{"start", "Start the daemon", remote},
		{"archive", "This command is not available to stage agents", stage},
		{"supervisor", "Commands for an epic supervisor turn", stage},
		{"skills show", "show TOPIC [SECTION]", remote},
		{"config get", "KEY", remote},
		{"automation attach", "operator-token", remote},
	} {
		t.Run(tc.path, func(t *testing.T) {
			path := strings.Fields(tc.path)
			for _, args := range [][]string{append([]string{"help"}, path...), append(path, "-h")} {
				out, err := runCLI(t, tc.env, args...)
				require.NoError(t, err, out)
				assert.Contains(t, out, "Usage: kontora "+tc.path)
				assert.Contains(t, out, tc.want)
				assert.NotContains(t, out, secret)
				assert.NotContains(t, out, srv.URL)
			}
		})
	}
	for _, tc := range []struct {
		args, env []string
		want      string
	}{
		{[]string{"search", "test"}, remote, "not available in remote mode"},
		{[]string{"archive", "--days", "1", "--yes"}, stage, "refused"},
		{[]string{"ls", "--token", "--help", "--config", missing}, nil, "No configuration found"},
		{[]string{"help", "skills", "not-a-command"}, stage, "unknown command path"},
	} {
		out, err := runCLI(t, tc.env, tc.args...)
		require.Error(t, err, out)
		assert.Contains(t, out, tc.want)
	}
	assert.Zero(t, requests.Load())
}

func TestTicketCompletionUsesSelectedBoard(t *testing.T) {
	root := t.TempDir()
	board := func(name, id string) string {
		path := filepath.Join(root, name)
		require.NoError(t, os.Mkdir(path, 0o700))
		data := fmt.Sprintf("---\nid: %s\nstatus: closed\n---\n# Ticket\n", id)
		require.NoError(t, os.WriteFile(filepath.Join(path, id+".md"), []byte(data), 0o600))
		return path
	}
	wrong := board("first board", "wrong-id")
	chosen := board("selected board", "selected-id")
	configFile := func(name, dir string) string {
		path := filepath.Join(root, name)
		require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, "tickets_dir: %q\nagents: {test: {binary: \"true\"}}\n", dir), 0o600))
		return path
	}
	firstConfig := configFile("first config.yaml", wrong)
	selectedConfig := configFile("selected = 日本.yaml", chosen)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `{"tickets":[{"id":"remote-id","status":"closed"}]}`)
	}))
	defer srv.Close()

	for _, shell := range cli.SupportedShells {
		t.Run(shell, func(t *testing.T) {
			bin, err := exec.LookPath(shell)
			if err != nil {
				t.Skip(shell + " is not installed")
			}
			script := filepath.Join(root, "completion."+shell)
			var code strings.Builder
			require.NoError(t, cli.Completion(shell, &code))
			require.NoError(t, os.WriteFile(script, []byte(code.String()), 0o600))
			for _, tc := range []struct {
				name, line string
				want       bool
			}{
				{"last config", "view --config " + shellWord(firstConfig) + " --config=" + shellWord(selectedConfig), true},
				{"config after empty inline selector", "view --config= --config " + shellWord(selectedConfig), true},
				{"escaped config", "view --config " + strings.ReplaceAll(selectedConfig, " ", `\ `), true},
				{"last store", "view --config " + shellWord(firstConfig) + " --tickets-dir=" + shellWord(wrong) + " --tickets-dir " + shellWord(chosen), true},
				{"explicit URL", "view --config " + shellWord(selectedConfig) + " --url=" + srv.URL, false},
				{"explicit empty URL", "view --config " + shellWord(selectedConfig) + " --url=", false},
				{"explicit token", "view --config " + shellWord(selectedConfig) + " --token 'typed credential'", false},
				{"help path", "help view", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					out := runShellCompletion(t, bin, shell, script, "kontora "+tc.line+" ", nil)
					assert.Equal(t, tc.want, strings.Contains(out, "selected-id"), "%s", out)
					assert.NotContains(t, out, "wrong-id")
					assert.NotContains(t, out, "remote-id")
				})
			}
		})
	}
	assert.Zero(t, requests.Load())
}

func shellWord(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
