package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creack/pty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
)

func TestBashTicketCompletionConnectionOverrides(t *testing.T) {
	bin, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	var script strings.Builder
	require.NoError(t, cli.Completion("bash", &script))
	path := filepath.Join(t.TempDir(), "completion.bash")
	require.NoError(t, os.WriteFile(path, []byte(script.String()), 0o600))
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, "/api/tickets?all=true", r.URL.RequestURI())
		assert.Equal(t, "Bearer environment-token", r.Header.Get("Authorization"))
		fmt.Fprint(w, `{"tickets":[{"id":"remote-closed-id","status":"closed"}]}`)
	}))
	defer srv.Close()
	env := []string{"KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=environment-token"}
	for _, tc := range []struct {
		name, line string
		wantID     bool
	}{
		{"environment connection with empty inline value", "view --config=", true},
		{"option-like inline value", "view --config='--url'", true},
		{"URL after empty inline value", "dep --config= --url " + srv.URL, false},
		{"empty URL after empty inline value", "dep --config= --url=", false},
		{"token after empty inline value", "dep --tickets-dir= --token 'typed credential'", false},
		{"empty token after empty inline value", "dep --tickets-dir= --token=", false},
		{"token after standalone equals value", "dep --config = --token 'typed credential'", false},
		{"option-like separate value", "view --config --url", false},
		{"not a ticket position", "view --config= already-selected", false},
		{"second ticket position", "dep --config= already-selected", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := requests.Load()
			out := runShellCompletion(t, bin, "bash", path, "kontora "+tc.line+" ", env)
			if tc.wantID {
				assert.Equal(t, "remote-closed-id", out)
				assert.Equal(t, before+1, requests.Load())
			} else {
				assert.NotContains(t, out, "remote-closed-id")
				assert.Equal(t, before, requests.Load())
			}
		})
	}
}

func TestBashTicketCompletionSuppressesAmbiguousLookup(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `{"tickets":[{"id":"remote-id","status":"open"}]}`)
	}))
	defer srv.Close()
	env := []string{"KONTORA_URL=" + srv.URL, "KONTORA_TOKEN=environment-token"}
	marker := filepath.Join(t.TempDir(), "evaluated")
	for _, tc := range []struct {
		name, line string
	}{
		{"connection option after cursor", "kontora view ti|cket --token=typed"},
		{"unknown flag", "kontora dep --config= --unknown= |"},
		{"option-like separate value", "kontora dep --config --token |"},
		{"unclosed quote", "kontora view --config=\"unclosed |"},
		{"variable", `kontora view --config "$CONFIG" |`},
		{"glob", "kontora view --config *.yaml |"},
		{"process substitution", "kontora view --config <(printf path) |"},
		{"command substitution", "kontora view --config=$(printf x > " + shellWord(marker) + ") |"},
		{"compound command", "kontora view --config= ; kontora view |"},
		{"value position", "kontora view --config |"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after, ok := strings.Cut(tc.line, "|")
			require.True(t, ok)
			payload := strings.Join([]string{"bash", before + after, before, ""}, "\x00")
			out, err := runCLIWithStdin(t, env, strings.NewReader(payload), "__complete-ticket-ids")
			require.NoError(t, err, out)
			assert.Empty(t, out)
			assert.Zero(t, requests.Load())
		})
	}
	assert.NoFileExists(t, marker)
}

// Run real completion without executing the command the shell completes.
func runShellCompletion(t *testing.T, bin, shell, script, line string, env []string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	env = append([]string{
		"PATH=" + filepath.Dir(buildKontora(t)) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"TERM=xterm",
		"INPUTRC=/dev/null",
	}, env...)
	env = cliTestEnv(t, env)
	if shell == "fish" {
		cmd := exec.CommandContext(ctx, bin, "--no-config", "-c", `source $argv[1]; complete -C $argv[2]`, script, line)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}

	args := []string{"--noprofile", "--norc", "-i"}
	setup := `set -o emacs; bind '"\C-i": complete'; `
	if shell == "zsh" {
		args = []string{"-dfi"}
		setup = `autoload -Uz compinit; compinit -Di; bindkey -e; `
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 30, Cols: 512})
	require.NoError(t, err)
	defer func() {
		cancel()
		_ = terminal.Close()
		_ = cmd.Wait()
	}()

	const ready = "KONTORA_COMPLETION_READY"
	const result = "KONTORA_COMPLETION_RESULT="
	setup += "source " + shellWord(script) + `; kontora() { if [ "$1" = __complete-ticket-ids ]; then command kontora "$@"; return; fi; local last; for last in "$@"; do :; done; printf '\n` + result + `%s\n' "$last"; exit; }; printf '\n` + ready + `\n'`
	reader := bufio.NewReader(terminal)
	var transcript strings.Builder
	waitFor := func(prefix string) string {
		t.Helper()
		for {
			got, err := reader.ReadString('\n')
			transcript.WriteString(got)
			require.NoError(t, err, "waiting for %s:\n%s", prefix, transcript.String())
			if rest, ok := strings.CutPrefix(got, prefix); ok {
				return strings.TrimRight(rest, "\r\n")
			}
		}
	}
	_, err = io.WriteString(terminal, setup+"\r")
	require.NoError(t, err)
	waitFor(ready)
	_, err = io.WriteString(terminal, line+"\t\r")
	require.NoError(t, err)
	return waitFor(result)
}
