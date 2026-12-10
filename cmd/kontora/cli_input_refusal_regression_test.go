package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/testutil"
)

func noRequestFixture(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected daemon request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeRunInspectionConfig(t *testing.T, dir, store string, srv *httptest.Server) string {
	t.Helper()
	path := filepath.Join(dir, "config.yaml")
	data := fmt.Appendf(nil, `tickets_dir: %q
worktrees_dir: %q
logs_dir: %q
agents:
  claude:
    binary: true
web:
  host: 127.0.0.1
  port: %d
`, store, filepath.Join(dir, "worktrees"), filepath.Join(dir, "logs"), srv.Listener.Addr().(*net.TCPAddr).Port)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func TestCLIRejectsExplicitEmptyScheduleOptions(t *testing.T) {
	const id = "tst-schedule"
	const original = "---\nid: " + id + "\nstatus: open\nscheduled_at: 2099-09-01T09:00:00Z\n---\n# Original\n"
	const at = "2099-09-02T09:00:00Z"
	for _, verb := range []string{"new", "schedule"} {
		for _, mode := range []string{"local", "remote"} {
			t.Run(verb+"/"+mode, func(t *testing.T) {
				srv := noRequestFixture(t)
				store, scratch := t.TempDir(), t.TempDir()
				path := filepath.Join(store, id+".md")
				require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
				cfg := writeRunInspectionConfig(t, scratch, store, srv)
				env := []string{"KONTORA_URL="}
				if mode == "remote" {
					env = []string{"KONTORA_URL=" + srv.URL}
				}
				var repo string
				if verb == "new" {
					repo = testutil.InitRepo(t)
				}
				for _, tc := range []struct {
					name, errorFlag string
					flags           []string
					scheduleOnly    bool
				}{
					{name: "empty at", errorFlag: "at", flags: []string{"--at", ""}},
					{name: "empty after", errorFlag: "after", flags: []string{"--after="}},
					{name: "empty at with after", errorFlag: "at", flags: []string{"--after", "24h", "--at="}},
					{name: "empty after with at", errorFlag: "after", flags: []string{"--after", "", "--at", at}},
					{name: "empty at then valid at", errorFlag: "at", flags: []string{"--at=", "--at", at}},
					{name: "empty at with clear", errorFlag: "at", flags: []string{"--clear", "--at="}, scheduleOnly: true},
					{name: "empty after with clear", errorFlag: "after", flags: []string{"--clear", "--after", ""}, scheduleOnly: true},
				} {
					if tc.scheduleOnly && verb != "schedule" {
						continue
					}
					t.Run(tc.name, func(t *testing.T) {
						args := []string{verb, "--config", cfg}
						if verb == "new" {
							args = append(args, "--path", repo)
							args = append(args, tc.flags...)
							args = append(args, "Must not be created")
						} else {
							args = append(args, id)
							args = append(args, tc.flags...)
						}
						out, stderr, err := runCLISeparated(t, env, nil, args...)
						require.Error(t, err)
						assert.Empty(t, out)
						assert.Contains(t, stderr, "--"+tc.errorFlag+" cannot be empty")
						entries, err := os.ReadDir(store)
						require.NoError(t, err)
						require.Len(t, entries, 1)
						after, err := os.ReadFile(path)
						require.NoError(t, err)
						assert.Equal(t, original, string(after))
					})
				}
			})
		}
	}
}

func TestCLIRemoteInitRefusesExplicitStage(t *testing.T) {
	srv := noRequestFixture(t)
	for _, tc := range []struct{ name, flag string }{
		{name: "nonempty", flag: "--stage=review"},
		{name: "empty", flag: "--stage="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr, err := runCLISeparated(t, nil, nil, "init", "tst", "--url", srv.URL, "--pipeline", "pipe", "--path", "/repo", tc.flag)
			require.Error(t, err)
			assert.Empty(t, out)
			assert.Contains(t, stderr, "remote init does not support --stage")
		})
	}
}

func TestCLIWaitRefusesInvalidSelectorsBeforePublishing(t *testing.T) {
	const until = "2099-09-01T09:00:00Z"
	for _, tc := range []struct {
		name, want string
		flags      []string
	}{
		{"repeated check", "--check may be specified only once", []string{"--check=false", "--check=true"}},
		{"empty first repeated check", "--check may be specified only once", []string{"--check=", "--check=true"}},
		{"empty check", "--check must not be blank", []string{"--check="}},
		{"whitespace check", "--check must not be blank", []string{"--check= "}},
		{"empty until", "--until must not be blank", []string{"--until="}},
		{"whitespace until", "--until must not be blank", []string{"--until= "}},
		{"both selectors", "exactly one of --check and --until", []string{"--check=true", "--until=" + until}},
		{"empty check with until", "exactly one of --check and --until", []string{"--check=", "--until=" + until}},
		{"check with empty until", "exactly one of --check and --until", []string{"--check=true", "--until=", "--poll=1m", "--deadline=" + until}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv := session.Invocation{
				Version: session.WaitResultVersion, ID: "inv-wait", TicketID: "tst-wait", Stage: "research",
				ResultPath: filepath.Join(t.TempDir(), "result.json"), WorkflowExecutionID: "execution-1",
				NodeVisitID: "visit-1", DefinitionFingerprint: "fingerprint-1", WakeMax: 3, CheckTimeout: time.Minute,
			}
			var env []string
			for key, value := range inv.Env() {
				env = append(env, key+"="+value)
			}
			args := append([]string{"wait", "--next", "Continue."}, tc.flags...)
			out, stderr, err := runCLISeparated(t, env, nil, args...)
			require.Error(t, err)
			assert.Empty(t, out)
			assert.Contains(t, stderr, tc.want)
			assert.NoFileExists(t, inv.ResultPath)
		})
	}
}

func TestCLINoteRefusesInvalidExactFileInsteadOfPrefix(t *testing.T) {
	for _, tc := range []struct{ name, data, wantError string }{
		{name: "malformed", data: "---\nid: [\n---\n# Broken\n", wantError: "parsing frontmatter YAML"},
		{name: "wrong ID", data: "---\nid: wrong\nstatus: open\n---\n# Wrong\n", wantError: `has id "wrong", want "kon"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newHandoffFixture(t)
			exactPath := filepath.Join(filepath.Dir(fixture.ticketPath), "kon.md")
			require.NoError(t, os.WriteFile(exactPath, []byte(tc.data), 0o600))
			before, err := os.ReadFile(fixture.ticketPath)
			require.NoError(t, err)
			out, stderr, err := runCLISeparated(t, fixture.env, nil, "note", "kon", "Must not be saved")
			require.Error(t, err)
			assert.Empty(t, out)
			assert.Contains(t, stderr, exactPath)
			assert.Contains(t, stderr, tc.wantError)
			after, err := os.ReadFile(fixture.ticketPath)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
}
