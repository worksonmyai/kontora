package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/frontmatter"
	"github.com/worksonmyai/kontora/internal/testutil"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestLocalRunChecksBoard(t *testing.T) {
	const sharedID, boardOnlyID = "tst-run", "tst-board-only"
	board, other := t.TempDir(), t.TempDir()
	writeTicket := func(dir, id string) {
		content := fmt.Appendf(nil, "---\nid: %s\nstatus: open\nkontora: true\n---\n# Test\n", id)
		require.NoError(t, os.WriteFile(filepath.Join(dir, id+".md"), content, 0o600))
	}
	writeTicket(board, sharedID)
	writeTicket(other, sharedID)
	writeTicket(board, boardOnlyID)
	alias := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(board, alias))
	child := filepath.Join(board, "child")
	require.NoError(t, os.Mkdir(child, 0o755))
	childAlias := filepath.Join(other, "child-link")
	require.NoError(t, os.Symlink(child, childAlias))
	for _, tc := range []struct {
		name, requested, advertised, id string
		wantPost, fileToken             bool
	}{
		{name: "other board", requested: board, advertised: other, id: sharedID},
		{name: "same board through symlink", requested: board, advertised: alias, id: sharedID, wantPost: true},
		{name: "file reference with client token", requested: board, advertised: board, id: sharedID, wantPost: true, fileToken: true},
		{name: "file reference on other board", requested: board, advertised: other, id: sharedID, fileToken: true},
		{name: "symlink with a parent component", requested: childAlias + "/..", advertised: board, id: boardOnlyID, wantPost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gets, posts atomic.Int32
			const clientToken = "local-client-token"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.fileToken && !assert.Equal(t, "Bearer "+clientToken, r.Header.Get("Authorization")) {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.Method == http.MethodPost {
					posts.Add(1)
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /api/config":
					gets.Add(1)
					_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: tc.advertised})
				case "POST /api/tickets/" + tc.id + "/run":
					assert.EqualValues(t, 1, gets.Load())
					_ = json.NewEncoder(w).Encode(web.TicketInfo{ID: tc.id})
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			cfg := filepath.Join(t.TempDir(), "config.yaml")
			content := fmt.Sprintf("tickets_dir: %q\nagents:\n  claude:\n    binary: true\nweb:\n  host: 127.0.0.1\n  port: %d\n", tc.requested, srv.Listener.Addr().(*net.TCPAddr).Port)
			var env []string
			if tc.fileToken {
				content += fmt.Sprintf("  token: {file: %q}\n", filepath.Join(t.TempDir(), "daemon-only-token"))
				env = []string{"KONTORA_TOKEN=" + clientToken}
			}
			require.NoError(t, os.WriteFile(cfg, []byte(content), 0o600))

			out, err := runCLI(t, env, "run", "--config", cfg, tc.id)
			assert.EqualValues(t, 1, gets.Load())
			if tc.wantPost {
				require.NoError(t, err, out)
				assert.Contains(t, out, "queued")
				assert.EqualValues(t, 1, posts.Load())
				assert.FileExists(t, filepath.Join(board, ".kontora", "board.lock"))
				assert.NoFileExists(t, filepath.Join(other, ".kontora", "board.lock"))
				return
			}
			require.Error(t, err)
			for _, want := range []string{srv.URL, other, board, "does not match requested board"} {
				assert.Contains(t, out, want)
			}
			assert.Zero(t, posts.Load())
		})
	}
}

func TestLocalUpdatePipelineUsesAppliedConfig(t *testing.T) {
	const id = "tst-update"
	const original = "---\nid: " + id + "\nstatus: paused\nkontora: true\npipeline: old\n---\n# Original\n"
	board, other := t.TempDir(), t.TempDir()
	path := filepath.Join(board, id+".md")
	var puts atomic.Int32
	serve := func(advertised string) *httptest.Server {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: advertised})
		})
		mux.HandleFunc("PUT /api/tickets/"+id, func(w http.ResponseWriter, r *http.Request) {
			puts.Add(1)
			var req web.UpdateTicketRequest
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&req)) || !assert.NotNil(t, req.Pipeline) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			assert.Equal(t, new("# Edited\n"), req.Body)
			if *req.Pipeline != "applied-only" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "unknown pipeline in the applied config"})
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		return httptest.NewServer(mux)
	}
	live, wrong := serve(board), serve(other)
	defer live.Close()
	defer wrong.Close()
	stopped := serve(board)
	stoppedPort := stopped.Listener.Addr().(*net.TCPAddr).Port
	stopped.Close()
	const draft = `agents:
  claude: {binary: "true"}
stages:
  work: {prompt: Work}
pipelines:
  draft-only:
    - {stage: work, agent: claude, on_success: done, on_failure: pause}
`
	for _, tc := range []struct {
		name, target, wantError string
		server                  *httptest.Server
		invalid, held           bool
		wantPUT, wantDisk       bool
	}{
		{name: "reject disk-only pipeline", target: "draft-only", server: live, wantPUT: true, wantError: "unknown pipeline in the applied config"},
		{name: "accept applied-only pipeline", target: "applied-only", server: live, wantPUT: true},
		{name: "invalid draft still reaches matching daemon", target: "applied-only", server: live, invalid: true, wantPUT: true},
		{name: "wrong board fails closed", target: "draft-only", server: wrong, wantError: "does not match requested board"},
		{name: "daemon lock held without API", target: "draft-only", held: true, wantError: "daemon lock"},
		{name: "offline valid draft", target: "draft-only", wantDisk: true},
		{name: "offline invalid draft", target: "draft-only", invalid: true, wantError: "loading config:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			puts.Store(0)
			require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.yaml")
			port := stoppedPort
			if tc.server != nil {
				port = tc.server.Listener.Addr().(*net.TCPAddr).Port
			}
			content := fmt.Sprintf("tickets_dir: %q\nweb: {port: %d}\n", other, port) + draft
			if tc.invalid {
				prefix, _, _ := strings.Cut(content, "pipelines:\n")
				content = prefix + "pipelines: [invalid]\n"
			}
			require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))
			if tc.held || tc.server != nil {
				lock, err := os.Create(filepath.Join(dir, "lock"))
				require.NoError(t, err)
				defer lock.Close()
				require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
			}
			out, err := runCLIWithStdin(t, nil, strings.NewReader("# Edited\n"), "update", "tst-upd", "--config", cfgPath, "--tickets-dir", board, "--pipeline", tc.target, "--body-file", "-")
			if tc.wantError != "" {
				require.Error(t, err, out)
				assert.Contains(t, out, tc.wantError)
			} else {
				require.NoError(t, err, out)
				assert.Contains(t, out, id+" updated")
			}
			if tc.wantPUT {
				assert.EqualValues(t, 1, puts.Load())
			} else {
				assert.Zero(t, puts.Load())
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			if tc.wantDisk {
				updated, err := ticket.ParseBytes(data)
				require.NoError(t, err)
				assert.Equal(t, tc.target, updated.Pipeline)
				assert.Equal(t, "# Edited\n", updated.Body)
			} else {
				assert.Equal(t, original, string(data), "must not fall back to a disk save")
			}
		})
	}
}

func TestLocalListAttention(t *testing.T) {
	board := t.TempDir()
	other := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(board, "tst-offline.md"), []byte(
		"---\nid: tst-offline\nstatus: human_review\nkontora: true\n---\n# Local ticket\n"), 0o600))
	for _, tc := range []struct {
		name, advertised, wantError string
		noDaemon, empty, failList   bool
		filters                     []string
		wantIDs                     []string
	}{
		{name: "matching board", advertised: board, wantIDs: []string{"tst-review", "tst-question"}},
		{name: "list fails after verification", advertised: board, failList: true, wantError: "cannot list tickets"},
		{name: "no attention", advertised: board, empty: true},
		{name: "no daemon", noDaemon: true, wantError: "cannot verify daemon board"},
		{name: "other board", advertised: other, wantError: "does not match requested board"},
		{name: "conflicting status", noDaemon: true, filters: []string{"--status", "todo"}, wantError: "--attention and --status"},
		{name: "explicit empty status", noDaemon: true, filters: []string{"--status="}, wantError: "--attention and --status"},
		{name: "explicit false ready", noDaemon: true, filters: []string{"--ready=false"}, wantError: "--attention and --ready"},
		{name: "explicit false blocked", noDaemon: true, filters: []string{"--blocked=false"}, wantError: "--attention and --blocked"},
		{name: "explicit false closed", noDaemon: true, filters: []string{"--closed=false"}, wantError: "--attention and --closed"},
		{name: "explicit false archived", noDaemon: true, filters: []string{"--archived=false"}, wantError: "--attention and --archived"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/config":
					_ = json.NewEncoder(w).Encode(web.ConfigInfo{TicketsDir: tc.advertised})
				case "GET /api/tickets":
					assert.Equal(t, board, tc.advertised, "do not list tickets on another board")
					if tc.failList {
						http.Error(w, `{"error":"cannot list tickets"}`, http.StatusServiceUnavailable)
						return
					}
					tickets := []web.TicketInfo{{ID: "tst-plain", Status: "todo"}}
					if !tc.empty {
						tickets = append(tickets,
							web.TicketInfo{ID: "tst-review", Status: "human_review"},
							web.TicketInfo{ID: "tst-question", Status: "todo", WaitingForInput: true},
						)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"tickets": tickets})
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			cfg := filepath.Join(t.TempDir(), "config.yaml")
			content := fmt.Sprintf("tickets_dir: %q\nagents:\n  claude:\n    binary: true\nweb:\n  host: 127.0.0.1\n  port: %d\n", board, srv.Listener.Addr().(*net.TCPAddr).Port)
			require.NoError(t, os.WriteFile(cfg, []byte(content), 0o600))
			if tc.noDaemon {
				srv.Close()
			}

			args := append([]string{"ls", "--config", cfg, "--json", "--attention"}, tc.filters...)
			out, stderr, err := runCLISeparated(t, nil, nil, args...)
			if tc.wantError != "" {
				require.Error(t, err)
				assert.Empty(t, out)
				assert.Contains(t, stderr, tc.wantError)
				return
			}
			require.NoError(t, err, stderr)
			if tc.empty {
				assert.Equal(t, "[]\n", out)
				return
			}
			var rows []cli.ListItem
			require.NoError(t, json.Unmarshal([]byte(out), &rows))
			var ids []string
			for _, row := range rows {
				ids = append(ids, row.ID)
				assert.Equal(t, row.ID == "tst-question", row.WaitingForInput, row.ID)
			}
			assert.ElementsMatch(t, tc.wantIDs, ids)
		})
	}
}

func TestConfigRejectsPositionals(t *testing.T) {
	for _, command := range []string{"config", "config edit"} {
		t.Run(command, func(t *testing.T) {
			dir := t.TempDir()
			missing := filepath.Join(dir, "missing.yaml")
			const token = "fixture-bearer-credential"
			env := []string{config.PathEnvVar + "=" + missing, "EDITOR=" + filepath.Join(dir, "no-editor"), "KONTORA_TOKEN=" + token, "KONTORA_URL="}
			args := append(strings.Fields(command), "unexpected", "--config", missing)
			out, err := runCLIInDir(t, dir, env, nil, args...)
			require.Error(t, err)
			assert.Contains(t, out, `unexpected argument "unexpected"`)
			assert.NotContains(t, out, "No configuration found")
			assert.NotContains(t, out, "no-editor")
			assert.NotContains(t, out, token)

			out, err = runCLIInDir(t, dir, env, nil, append(strings.Fields(command), "--help")...)
			require.NoError(t, err, out)
			assert.Contains(t, out, "KONTORA_TOKEN")
			assert.NotContains(t, out, token)
		})
	}
}

func TestResolveConfigPath(t *testing.T) {
	cases := []struct {
		name       string
		setupLocal bool
		setupDirs  []int // indices into configDirs to create config files in
		wantIdx    int   // -1 = local, 0+ = index into configDirs
	}{
		{
			name:       "local exists",
			setupLocal: true,
			wantIdx:    -1,
		},
		{
			name:      "first config dir",
			setupDirs: []int{0},
			wantIdx:   0,
		},
		{
			name:      "falls back to second config dir",
			setupDirs: []int{1},
			wantIdx:   1,
		},
		{
			name:      "first dir wins when both exist",
			setupDirs: []int{0, 1},
			wantIdx:   0,
		},
		{
			name:    "nothing found returns first dir path",
			wantIdx: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workDir := t.TempDir()
			configDirs := []string{t.TempDir(), t.TempDir()}

			localPath := filepath.Join(workDir, ".kontora", "config.yaml")

			if tc.setupLocal {
				require.NoError(t, os.MkdirAll(filepath.Dir(localPath), 0o755))
				require.NoError(t, os.WriteFile(localPath, []byte("# local"), 0o644))
			}
			for _, idx := range tc.setupDirs {
				p := filepath.Join(configDirs[idx], "kontora", "config.yaml")
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
				require.NoError(t, os.WriteFile(p, []byte("# dir"), 0o644))
			}

			got := config.ResolveConfigPath(workDir, configDirs)

			var expected string
			if tc.wantIdx == -1 {
				expected = localPath
			} else {
				expected = filepath.Join(configDirs[tc.wantIdx], "kontora", "config.yaml")
			}

			assert.Equal(t, expected, got)
		})
	}
}

// TestDispatchCoversCommandTable checks that every verb in cli.Commands reaches
// a handler. An unknown verb prints usage and exits 1, so a command listed in
// the table but missing from the switch shows up as that exact output.
func TestDispatchCoversCommandTable(t *testing.T) {
	for _, cmd := range cli.Commands {
		t.Run(cmd.Name, func(t *testing.T) {
			assert.Contains(t, handlers, cmd.Name,
				"%q is in cli.Commands but nothing dispatches it", cmd.Name)
		})
	}

	// And the reverse: a handler with no table entry is invisible in the usage
	// text and in the completions.
	names := make(map[string]bool, len(cli.Commands))
	for _, cmd := range cli.Commands {
		names[cmd.Name] = true
	}
	for verb := range handlers {
		assert.True(t, names[verb], "%q is dispatched but missing from cli.Commands", verb)
	}
}

func TestRenderUsage(t *testing.T) {
	usage := renderUsage()

	_, body, ok := strings.Cut(usage, "\n")
	require.True(t, ok, "usage has no line after the Usage: line")

	footerStart := strings.LastIndex(body, "\n\n")
	require.NotEqual(t, -1, footerStart, "usage has no footer separator")
	assert.Equal(t, "Help for most commands: kontora <command> -h\n"+
		"Built-in reference: kontora skills list\n"+
		"Getting started: https://worksonmyai.github.io/kontora/getting-started/\n"+
		"CLI reference: https://worksonmyai.github.io/kontora/cli/\n", body[footerStart+2:])

	lines := strings.Split(body[:footerStart], "\n")
	group := ""
	seen := map[string]string{}
	descColumn := map[string]int{}
	for _, line := range lines {
		switch {
		case line == "":
		case !strings.HasPrefix(line, "  "):
			group = strings.TrimSuffix(line, ":")
			assert.Contains(t, cli.CommandGroups, group, "unknown heading %q", line)
		default:
			fields := strings.Fields(line)
			require.NotEmpty(t, fields)
			verb := fields[0]
			assert.Empty(t, seen[verb], "%q is listed under %q and %q", verb, seen[verb], group)
			seen[verb] = group
			descColumn[verb] = strings.Index(line, fields[1])
		}
	}

	for _, cmd := range cli.Commands {
		assert.Equal(t, cmd.Group, seen[cmd.Name], "%q is not listed under its own group", cmd.Name)
	}
	assert.Len(t, seen, len(cli.Commands))

	// estimate-compaction is the longest verb, and must not push its own
	// description past where every other one starts.
	assert.Equal(t, descColumn["ls"], descColumn["estimate-compaction"])
}

func TestRootHelp(t *testing.T) {
	usage := ansi.Strip(renderUsage())
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"help verb", []string{"help"}, 0},
		{"help verb with short flag", []string{"help", "-h"}, 0},
		{"help verb with long flag", []string{"help", "--help"}, 0},
		{"short flag", []string{"-h"}, 0},
		{"long flag", []string{"--help"}, 0},
		{"unknown command", []string{"not-a-kontora-command"}, 1},
		{"bare non-TTY", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := runCLISeparated(t, nil, nil, tc.args...)
			if tc.code == 0 {
				require.NoError(t, err, stderr)
				assert.Empty(t, stderr)
				assert.Equal(t, usage, ansi.Strip(stdout))
			} else {
				var exitErr *exec.ExitError
				require.ErrorAs(t, err, &exitErr)
				assert.Equal(t, tc.code, exitErr.ExitCode())
				assert.Empty(t, stdout)
				assert.Equal(t, usage, ansi.Strip(stderr))
			}
		})
	}
}

// skills -h lists its topics and version has nothing to explain. Automation
// help has TestAutomationHelpOffline.
func TestVerbHelp(t *testing.T) {
	docsPaths := map[string]string{
		"setup":             "/getting-started/",
		"start":             "/getting-started/",
		"doctor":            "/getting-started/",
		"new":               "/tickets/",
		"update":            "/tickets/",
		"config":            "/configuration/",
		"config edit":       "/configuration/",
		"config get":        "/configuration/",
		"workflow-simulate": "/configuration/#workflow-graphs",
		"completion":        "/configuration/#shell-completions",
		"plugin":            "/plugins/",
		"plugin new":        "/plugin-development/",
		"plugin dev":        "/plugin-development/",
		"plugin lint":       "/plugin-development/",
		"plugin diff":       "/plugin-development/",
		"plugin check":      "/plugin-development/",
		"plugin call":       "/plugin-development/",
		"plugin describe":   "/plugin-development/",
		"plugin test":       "/plugin-development/",
		"plugin schema":     "/plugin-development/",
	}
	var names []string
	for _, cmd := range cli.Commands {
		if slices.Contains([]string{"automation", "skills", "version"}, cmd.Name) {
			continue
		}
		names = append(names, cmd.Name)
		if cmd.Name == "config" || cmd.Name == "plugin" {
			for _, sub := range cmd.Subcommands {
				names = append(names, cmd.Name+" "+sub.Name)
			}
		}
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			cmd, ok := cli.LookupCommand(name)
			require.True(t, ok)
			out, err := runCLIInDir(t, t.TempDir(), nil, nil, append(strings.Fields(name), "-h")...)
			require.NoError(t, err, out)
			assert.Contains(t, out, "Usage: kontora "+name)
			assert.Contains(t, out, cmd.Desc)
			verb, _, _ := strings.Cut(name, " ")
			path := cmp.Or(docsPaths[name], docsPaths[verb], "/cli/")
			assertUsageFooter(t, out, verb, path)
			switch name {
			case "setup":
				assert.Contains(t, out, "Usage: kontora setup [flags]\n")
				assert.Contains(t, out, "\n  -recipe ")
			case "plugin describe":
				assert.Contains(t, out, "Usage: kontora plugin describe [flags] NAME|PATH\n")
				assert.Contains(t, out, "\n  -config ")
			}
		})
	}
}

func assertUsageFooter(t *testing.T, out, section, path string) {
	t.Helper()
	assert.Contains(t, out, fmt.Sprintf("\nReference: kontora skills show cli %q\nDocs: https://worksonmyai.github.io/kontora%s\n", "kontora "+section, path))
	assert.Equal(t, 1, strings.Count(out, "\nDocs:"))
}

func TestHelpHidesConnectionDefaults(t *testing.T) {
	const shared = "synthetic-shared-token"
	const operator = "synthetic-operator-token"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/automations", r.URL.Path)
		assert.Equal(t, "Bearer "+shared, r.Header.Get("Authorization"))
		assert.Equal(t, operator, r.Header.Get(web.OperatorTokenHeader))
		fmt.Fprint(w, `{"available":true,"automations":[]}`)
	}))
	defer server.Close()
	env := []string{"KONTORA_URL=" + server.URL, "KONTORA_TOKEN=" + shared, "KONTORA_OPERATOR_TOKEN=" + operator}
	for _, tc := range []struct {
		name     string
		operator bool
	}{
		{"config", false},
		{"config edit", false},
		{"config get", false},
		{"attach", true},
		{"automation ls", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runCLI(t, env, append(strings.Fields(tc.name), "-h")...)
			require.NoError(t, err, out)
			assert.Contains(t, out, "\n  -url ")
			assert.Contains(t, out, "\n  -token ")
			if tc.operator {
				assert.Contains(t, out, "\n  -operator-token ")
			}
			for _, value := range []string{server.URL, shared, operator} {
				assert.NotContains(t, out, value)
			}
		})
	}
	assert.Zero(t, requests.Load(), "help must not reach the daemon")
	out, err := runCLI(t, env, "automation", "ls")
	require.NoError(t, err, out)
	assert.EqualValues(t, 1, requests.Load())
}

func TestFlagAfterText(t *testing.T) {
	fs := newFlagSet("new")
	fs.String("status", "", "")
	fs.Bool("quiet", false, "")
	for _, tc := range []struct {
		name  string
		words []string
		want  string
	}{
		{"plain title", []string{"Add", "a", "health", "check"}, ""},
		{"long flag after the title", []string{"Title", "--status", "open"}, "--status"},
		{"single-dash flag", []string{"Title", "-quiet"}, "-quiet"},
		{"flag with a value", []string{"Title", "--status=open"}, "--status=open"},
		{"short help", []string{"Title", "-h"}, "-h"},
		{"long help", []string{"Title", "--help"}, "--help"},
		{"unknown flag-like word stays text", []string{"Fix", "the", "-race", "flake"}, ""},
		{"quoted text containing a flag", []string{"Support --status in update"}, ""},
		{"bare dashes", []string{"-", "--"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, flagAfterText(fs, tc.words))
		})
	}
}

func TestEstimateCompactionCommand(t *testing.T) {
	for _, cmd := range cli.Commands {
		if cmd.Name == "estimate-compaction" {
			assert.False(t, cmd.Remote, "estimate-compaction must be local-only")
			assert.True(t, cmd.Config, "estimate-compaction reads the config for logs_dir")
			assert.False(t, cmd.TicketID, "estimate-compaction does not take a ticket ID")

			flags := make(map[string]bool)
			for _, f := range cmd.Flags {
				flags[f.Name] = true
			}
			assert.True(t, flags["logs-dir"], "must have --logs-dir flag")
			assert.True(t, flags["stage"], "must have --stage flag")
			assert.True(t, flags["thresholds"], "must have --thresholds flag")
			assert.True(t, flags["top"], "must have --top flag")
			return
		}
	}
	t.Fatal("estimate-compaction not found in cli.Commands")
}

// TestSessionsCommand pins the local-only decision. Every path the verb prints
// names a file on the machine that runs it, so a --url that made it answer for
// another host would print paths the caller cannot open.
func TestSessionsCommand(t *testing.T) {
	for _, cmd := range cli.Commands {
		if cmd.Name != "sessions" {
			continue
		}
		assert.False(t, cmd.Remote, "sessions must be local-only")
		assert.True(t, cmd.Config, "sessions reads the config for logs_dir and tickets_dir")
		assert.True(t, cmd.TicketID, "sessions takes a ticket ID")

		flags := make(map[string]bool)
		for _, f := range cmd.Flags {
			flags[f.Name] = true
		}
		for _, name := range []string{"stage", "run", "logs", "events", "all"} {
			assert.True(t, flags[name], "must have --%s flag", name)
		}
		return
	}
	t.Fatal("sessions not found in cli.Commands")
}

// TestCLIDocsCoverEveryCommand keeps docs/cli.md honest: a command added to the
// table without a docs entry is the drift that left view, delete, skip,
// set-stage and fmt undocumented for as long as they existed.
func TestCLIDocsCoverEveryCommand(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "cli.md"))
	require.NoError(t, err)
	docs := string(data)

	for _, cmd := range cli.Commands {
		t.Run(cmd.Name, func(t *testing.T) {
			assert.Contains(t, docs, "`kontora "+cmd.Name,
				"%q has no heading in docs/cli.md", cmd.Name)
			if cmd.Name == "automation" {
				for _, child := range cmd.Subcommands {
					assert.Contains(t, docs, "### `kontora automation "+child.Name+" ",
						"automation child has no searchable heading")
				}
			}
		})
	}
}

func TestAutomationDocumentationContracts(t *testing.T) {
	cases := []struct {
		file string
		want []string
	}{
		{"cli.md", []string{"Every operation needs a running daemon", "no offline fallback", "exact configuration key", "Display names and abbreviated IDs", "KONTORA_OPERATOR_TOKEN", "independently", "--revision", "without an automatic retry", "original full automation ID", "--request-id", "retained history", "--prompt-file -", "--enabled=false", "`null`", "`[]`", "--raw", "mutually exclusive", "`20`", "`200`", "`ls --json` prints the availability envelope when HTTP 200 reports unavailable storage", "HTTP errors produce diagnostics and a nonzero exit without JSON stdout"}},
		{"automations.md", []string{"daemon API", "no offline storage fallback", "exact configuration keys only", "KONTORA_OPERATOR_TOKEN", "independently", "--revision", "original full ID", "request ID is rejected with a key", "--yes", "-f", "--run N", "--json", "--raw"}},
		{"configuration.md", []string{"no offline runtime-store fallback", "exact configuration key", "KONTORA_OPERATOR_TOKEN", "--revision", "--enabled=false", "--prompt-file -", "original full automation ID, not a key", "--request-id", "--run N"}},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "..", "docs", tc.file))
			require.NoError(t, err)
			for _, want := range tc.want {
				assert.Contains(t, string(data), want)
			}
			assert.NotContains(t, string(data), "Use the dashboard or [HTTP API](api.md#automations) to edit")
		})
	}
}

func TestAutomationHelpOffline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("help contacted the daemon: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	var automation cli.Command
	for _, command := range cli.Commands {
		if command.Name == "automation" {
			automation = command
		}
	}
	require.NotEmpty(t, automation.Subcommands)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no subcommand", nil},
		{"short flag", []string{"-h"}},
		{"long flag", []string{"--help"}},
	} {
		t.Run("parent "+tc.name, func(t *testing.T) {
			out, stderr, err := runCLISeparated(t, []string{"KONTORA_URL=" + server.URL}, nil, append([]string{"automation"}, tc.args...)...)
			require.NoError(t, err, stderr)
			assert.Empty(t, stderr)
			assert.Contains(t, out, "Usage: kontora automation")
			assertUsageFooter(t, out, "automation", "/automations/")
			for _, child := range automation.Subcommands {
				assert.Contains(t, out, child.Name)
				assert.Contains(t, out, child.Desc)
			}
		})
	}
	for _, child := range automation.Subcommands {
		for _, help := range []string{"-h", "--help"} {
			t.Run(child.Name+" "+help, func(t *testing.T) {
				missing := filepath.Join(t.TempDir(), "missing-config.yaml")
				stdout, out, err := runCLISeparated(t, nil, nil, "automation", child.Name,
					"--config", missing, "--url", server.URL, help)
				require.NoError(t, err, out)
				assert.Empty(t, stdout)
				assert.Contains(t, out, "Usage: kontora automation "+child.Name)
				assert.Contains(t, out, child.Desc)
				assertUsageFooter(t, out, "automation "+child.Name, "/automations/")
				for _, flag := range child.Flags {
					assert.Contains(t, out, "\n  -"+flag.Name, "metadata flag missing from help")
				}
				for _, name := range []string{"config", "url", "token", "operator-token"} {
					assert.Contains(t, out, "\n  -"+name)
				}
				assert.NotContains(t, out, "tickets-dir")
				if child.Name == "update" {
					for _, suffix := range []string{"(default \"skip\")", "(default \"30m\")", "(default \"UTC\")", "(default \"worktree\")"} {
						assert.NotContains(t, out, suffix)
					}
					for _, flag := range []string{"enabled", "timeout", "timezone", "workspace", "overlap"} {
						_, description, ok := strings.Cut(out, "\n  -"+flag)
						require.True(t, ok)
						description, _, _ = strings.Cut(description, "\n  -")
						assert.Contains(t, description, "omitted preserves the current value")
					}
				}
				if child.Name == "new" {
					for _, value := range []string{"skip", "30m", "UTC", "worktree"} {
						assert.Contains(t, out, "(default \""+value+"\")")
					}
				}
				if child.Name == "attach" {
					assert.NotContains(t, out, "-json")
				}
			})
		}
	}
}

// TestCreateViewListEndToEnd drives the built binary against a scratch config,
// which is the only way to cover the flag parsing, the file that is written,
// and the JSON a script reads back, in one pass.
func TestCreateViewListEndToEnd(t *testing.T) {
	scratch := t.TempDir()
	ticketsDir := filepath.Join(scratch, "tickets")
	repo := testutil.InitRepo(t)
	configPath := filepath.Join(scratch, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(
		"tickets_dir: "+ticketsDir+"\n"+
			"worktrees_dir: "+filepath.Join(scratch, "wt")+"\n"+
			"logs_dir: "+filepath.Join(scratch, "logs")+"\n"+
			"default_agent: claude\n"+
			"agents:\n  claude:\n    binary: true\n"), 0o644))

	bodyPath := filepath.Join(scratch, "body.md")
	require.NoError(t, os.WriteFile(bodyPath, []byte("## Goal\n\nSmoke test.\n"), 0o644))

	out, err := runCLI(t, nil, "new", "--config", configPath, "--status", "open", "--quiet",
		"--description-file", bodyPath, "--path", repo, "Replacement smoke test")
	require.NoError(t, err, out)
	id := strings.TrimSpace(out)
	assert.Equal(t, id+"\n", out, "--quiet prints the id and nothing else")

	// The first persisted status is open, so a daemon with auto_pick_up cannot
	// claim the ticket between creation and an edit.
	written, err := os.ReadFile(filepath.Join(ticketsDir, id+".md"))
	require.NoError(t, err)
	assert.Contains(t, string(written), "status: open")

	out, err = runCLI(t, nil, "view", "--config", configPath, "--body", id)
	require.NoError(t, err, out)
	_, body, err := frontmatter.Split(string(written))
	require.NoError(t, err)
	assert.Equal(t, body, out, "view --body prints the file after the closing delimiter")
	assert.Contains(t, out, "# Replacement smoke test")
	assert.Contains(t, out, "Smoke test.")

	// The single-ticket listing below proves the refused command created nothing.
	out, err = runCLI(t, nil, "new", "--config", configPath, "--path", repo, "Trailing flag", "--status", "open")
	require.Error(t, err, out)
	assert.Contains(t, out, "--status comes after the title")

	out, err = runCLI(t, nil, "ls", "--config", configPath, "--json")
	require.NoError(t, err, out)
	var items []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &items))
	require.Len(t, items, 1)
	assert.Equal(t, id, items[0]["id"])
	assert.Equal(t, "open", items[0]["status"])
	assert.NotContains(t, items[0], "body")

	out, err = runCLI(t, nil, "ls", "--config", configPath, "--ready", "--blocked")
	require.Error(t, err, out)
	assert.Contains(t, out, "--ready and --blocked")
}

// TestTicketsDirPrecedence runs the built binary for each rung of the ladder:
// --tickets-dir, then KONTORA_TICKETS_DIR, then TICKETS_DIR, then the file. Each
// created ticket must exist only in the selected store.
func TestTicketsDirPrecedence(t *testing.T) {
	repo := testutil.InitRepo(t)
	cases := []struct {
		name    string
		legacy  bool
		kontora string
		flag    bool
		want    string
	}{
		{name: "config only", want: "file"},
		{name: "legacy var beats the file", legacy: true, want: "legacy"},
		{name: "kontora var beats the legacy var", legacy: true, kontora: "kontora", want: "kontora"},
		{name: "flag beats both vars", legacy: true, kontora: "kontora", flag: true, want: "flag"},
		{name: "a blank var falls back to the file", kontora: "   ", want: "file"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scratch := t.TempDir()
			stores := map[string]string{}
			for _, name := range []string{"file", "kontora", "legacy", "flag"} {
				dir := filepath.Join(scratch, name)
				require.NoError(t, os.MkdirAll(dir, 0o755))
				stores[name] = dir
			}
			configPath := filepath.Join(scratch, "config.yaml")
			require.NoError(t, os.WriteFile(configPath, []byte(
				"tickets_dir: "+stores["file"]+"\n"+
					"secondary_tickets_dirs:\n  - "+stores["file"]+"\n  - "+stores["kontora"]+"\n  - "+stores["legacy"]+"\n  - "+stores["flag"]+"\n"+
					"worktrees_dir: "+filepath.Join(scratch, "wt")+"\n"+
					"logs_dir: "+filepath.Join(scratch, "logs")+"\n"+
					"default_agent: claude\n"+
					"agents:\n  claude:\n    binary: true\n"), 0o644))
			var env, overrides []string
			if tc.legacy {
				env = append(env, config.LegacyTicketsDirEnvVar+"="+stores["legacy"])
			}
			if tc.kontora != "" {
				value := tc.kontora
				if dir, ok := stores[value]; ok {
					value = dir
				}
				env = append(env, config.TicketsDirEnvVar+"="+value)
			}
			if tc.flag {
				overrides = []string{"--tickets-dir", stores["flag"]}
			}
			args := append([]string{"new", "--config", configPath, "--status", "open", "--quiet", "--path", repo}, overrides...)
			args = append(args, "ticket in "+tc.want)
			out, err := runCLI(t, env, args...)
			require.NoError(t, err, out)
			id := strings.TrimSpace(out)
			for name, dir := range stores {
				if name == tc.want {
					assert.FileExists(t, filepath.Join(dir, id+".md"))
				} else {
					entries, err := os.ReadDir(dir)
					require.NoError(t, err)
					assert.Empty(t, entries, "unselected store %s must remain empty", name)
				}
			}
			args = append([]string{"view", "--config", configPath, "--body", id}, overrides...)
			out, err = runCLI(t, env, args...)
			require.NoError(t, err, out)
			assert.Contains(t, out, "# ticket in "+tc.want)

			args = append([]string{"ls", "--config", configPath, "--json"}, overrides...)
			out, err = runCLI(t, env, args...)
			require.NoError(t, err, out)
			var items []map[string]any
			require.NoError(t, json.Unmarshal([]byte(out), &items))
			require.Len(t, items, 1)
			assert.Equal(t, id, items[0]["id"])
			assert.Equal(t, "ticket in "+tc.want, items[0]["title"])
			assert.Equal(t, "open", items[0]["status"])

			// Retry needs the resolved execution config as well as the selected
			// store, even for an ordinary ticket without an explicit branch.
			for _, action := range []string{"pause", "retry"} {
				args := append([]string{action, "--config", configPath, id}, overrides...)
				out, err := runCLI(t, env, args...)
				require.NoError(t, err, out)
			}
			got, err := ticket.ParseFile(filepath.Join(stores[tc.want], id+".md"))
			require.NoError(t, err)
			assert.Equal(t, ticket.StatusTodo, got.Status)
			assert.Empty(t, got.Branch)
		})
	}
}

// A pager must never engage when stdout is not a terminal. runCLI pipes stdout,
// so /bin/false as the pager would swallow the output if it ever ran.
func TestViewIsNotPagedWhenPiped(t *testing.T) {
	scratch := t.TempDir()
	ticketsDir := filepath.Join(scratch, "tickets")
	repo := testutil.InitRepo(t)
	configPath := filepath.Join(scratch, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(
		"tickets_dir: "+ticketsDir+"\n"+
			"worktrees_dir: "+filepath.Join(scratch, "wt")+"\n"+
			"logs_dir: "+filepath.Join(scratch, "logs")+"\n"+
			"default_agent: claude\n"+
			"agents:\n  claude:\n    binary: true\n"), 0o644))

	out, err := runCLI(t, nil, "new", "--config", configPath, "--status", "open", "--quiet",
		"--path", repo, "Pager smoke test")
	require.NoError(t, err, out)
	id := strings.TrimSpace(out)

	pagerEnv := []string{cli.PagerEnvVar + "=/bin/false"}

	paged, err := runCLI(t, pagerEnv, "view", "--config", configPath, id)
	require.NoError(t, err, paged)
	plain, err := runCLI(t, nil, "view", "--config", configPath, id)
	require.NoError(t, err, plain)
	assert.Equal(t, plain, paged, "a piped view is identical with and without a pager set")
	assert.Contains(t, paged, "Pager smoke test")

	written, err := os.ReadFile(filepath.Join(ticketsDir, id+".md"))
	require.NoError(t, err)
	_, body, err := frontmatter.Split(string(written))
	require.NoError(t, err)
	bodyOut, err := runCLI(t, pagerEnv, "view", "--config", configPath, "--body", id)
	require.NoError(t, err, bodyOut)
	assert.Equal(t, body, bodyOut, "--body stays byte-stable with a pager set")

	const tail = "\n## Notes\n\n**2026-08-08**\n\none\n\n**2026-08-09**\n\ntwo\n\n## Later\n\nkeep\n"
	for _, tt := range []struct {
		name, suffix, want string
		flags              []string
	}{
		{name: "no notes", flags: []string{"--notes"}},
		{name: "no last notes", flags: []string{"--last", "2"}},
		{name: "notes", suffix: tail, flags: []string{"--notes"}, want: strings.TrimPrefix(tail, "\n")},
		{name: "last", suffix: tail, flags: []string{"--last", "1"}, want: "**2026-08-09**\n\ntwo\n\n## Later\n\nkeep\n"},
		{name: "above count", suffix: tail, flags: []string{"--last", "5"}, want: strings.TrimPrefix(tail, "\n")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(filepath.Join(ticketsDir, id+".md"), append(append([]byte(nil), written...), []byte(tt.suffix)...), 0o644))
			args := append([]string{"view", "--config", configPath}, tt.flags...)
			args = append(args, id)
			out, err := runCLI(t, pagerEnv, args...)
			require.NoError(t, err, out)
			assert.Equal(t, tt.want, out)
		})
	}
}

// The daemon runs unattended against whatever store it resolved, so it says
// when that came from the environment rather than the config file it was given.
func TestTicketsDirEnvNote(t *testing.T) {
	scratch := t.TempDir()
	fromFile := filepath.Join(scratch, "file")
	fromEnv := filepath.Join(scratch, "env")

	configPath := filepath.Join(scratch, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(
		"tickets_dir: "+fromFile+"\n"+
			"default_agent: claude\n"+
			"agents:\n  claude:\n    binary: true\n"), 0o644))

	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "no variable set", want: ""},
		{
			name: "the variable names the directory the file already names",
			env:  map[string]string{config.TicketsDirEnvVar: fromFile},
			want: "",
		},
		{
			name: "the variable moves the store",
			env:  map[string]string{config.TicketsDirEnvVar: fromEnv},
			want: config.TicketsDirEnvVar + " sets tickets_dir to " + fromEnv + "; " + configPath + " resolves to " + fromFile,
		},
		{
			name: "the legacy variable is named as itself",
			env:  map[string]string{config.LegacyTicketsDirEnvVar: fromEnv},
			want: config.LegacyTicketsDirEnvVar + " sets tickets_dir to " + fromEnv + "; " + configPath + " resolves to " + fromFile,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(config.TicketsDirEnvVar, "")
			t.Setenv(config.LegacyTicketsDirEnvVar, "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := config.Load(configPath)
			require.NoError(t, err)

			assert.Equal(t, tc.want, foldEnvOverConfig(cfg, configPath))
		})
	}
}

func TestRemoteListExplicitTUI(t *testing.T) {
	bin := buildKontora(t)
	for _, interactive := range []bool{false, true} {
		t.Run(fmt.Sprintf("tui=%t", interactive), func(t *testing.T) {
			var listings atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "Bearer remote", r.Header.Get("Authorization"))
				switch r.URL.Path {
				case "/api/tickets":
					listings.Add(1)
					assert.Equal(t, !interactive, r.URL.Query().Get("all") == "true")
					fmt.Fprint(w, `{"tickets":[{"id":"tst-1","status":"todo","kontora":true,"title":"Remote card"}]}`)
				case "/api/config":
					assert.True(t, interactive)
					fmt.Fprint(w, `{}`)
				case "/api/plugins/catalog":
					assert.True(t, interactive)
					fmt.Fprint(w, `{"board":"remote","revision":"1","commands":[],"views":[],"forms":[]}`)
				case "/api/events":
					assert.True(t, interactive)
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, ":connected\n\n")
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			args := []string{"ls", "--url", srv.URL, "--token", "remote"}
			if interactive {
				args = append(args, "--tui")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Env = cliTestEnv(t, []string{"TERM=tmux-256color", "TMUX="})
			terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 240})
			require.NoError(t, err)
			defer terminal.Close()
			var output strings.Builder
			buf := make([]byte, 8192)
			quit := false
			for {
				n, err := terminal.Read(buf)
				output.Write(buf[:n])
				if err != nil {
					break
				}
				if interactive && !quit && strings.Contains(ansi.Strip(output.String()), "Remote card") {
					_, err := terminal.WriteString("q")
					assert.NoError(t, err)
					quit = true
				}
			}
			require.NoError(t, cmd.Wait(), ansi.Strip(output.String()))
			assert.Positive(t, listings.Load())
			assert.Contains(t, ansi.Strip(output.String()), "Remote card")
			assert.Equal(t, interactive, strings.Contains(output.String(), "\x1b[?1049h"))
		})
	}
}

func TestRemoteListTUIRejectsQueriesAndPipes(t *testing.T) {
	for _, args := range [][]string{nil, {"--static"}, {"--json"}, {"--closed"}, {"--archived"}, {"--status", "todo"}, {"--limit", "1"}, {"--attention"}} {
		out, err := runCLI(t, nil, append([]string{"ls", "--tui", "--url", "http://127.0.0.1:0"}, args...)...)
		require.Error(t, err, out)
		if len(args) == 0 {
			assert.Contains(t, out, "requires an interactive terminal")
		} else {
			assert.Contains(t, out, "--tui cannot be combined")
		}
	}
}

func TestLocalTUIRejectsUnverifiedDaemonBoard(t *testing.T) {
	bin := buildKontora(t)
	for _, tc := range []struct {
		name, identity, diagnostic string
	}{
		{name: "different directory", identity: "board-a", diagnostic: "does not match requested board"},
		{name: "missing identity", diagnostic: "directory identity missing"},
		{name: "relative identity", identity: "relative/tickets", diagnostic: "directory identity missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch := t.TempDir()
			boardA, boardB := filepath.Join(scratch, "board-a"), filepath.Join(scratch, "board-b")
			originals := map[string]string{}
			for dir, title := range map[string]string{boardA: "Daemon board A", boardB: "Requested board B"} {
				require.NoError(t, os.MkdirAll(dir, 0o755))
				path := filepath.Join(dir, "kon-shared.md")
				originals[path] = "---\nid: kon-shared\nstatus: paused\nkontora: true\n---\n# " + title + "\n\n" + title + " detail body\n"
				require.NoError(t, os.WriteFile(path, []byte(originals[path]), 0o600))
			}
			identity := tc.identity
			if identity == "board-a" {
				identity = boardA
			}
			var mu sync.Mutex
			var requests []string
			probed := make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.Method+" "+r.URL.Path)
				mu.Unlock()
				switch r.URL.Path {
				case "/api/config":
					_ = json.NewEncoder(w).Encode(web.ConfigInfo{
						TicketsDir: identity, TmuxSession: "board-a", TmuxSocket: filepath.Join(scratch, "a.sock"),
						Agents: []string{"claude", "codex"},
					})
					select {
					case probed <- struct{}{}:
					default:
					}
				case "/api/tickets":
					_ = json.NewEncoder(w).Encode(map[string]any{"tickets": []web.TicketInfo{
						{ID: "kon-shared", Title: "Daemon board A", Status: "paused", Kontora: true},
					}})
				case "/api/events":
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "event: ticket_updated\ndata: {\"ticket\":{\"id\":\"kon-shared\",\"title\":\"Daemon board A\"}}\n\n")
				default:
					_ = json.NewEncoder(w).Encode(web.TicketInfo{ID: "kon-shared", Title: "Daemon board A", Status: "paused", Kontora: true})
				}
			}))
			defer srv.Close()
			host, port, err := net.SplitHostPort(srv.Listener.Addr().String())
			require.NoError(t, err)
			portNumber, err := strconv.Atoi(port)
			require.NoError(t, err)
			configPath := filepath.Join(scratch, "config.yaml")
			require.NoError(t, os.WriteFile(configPath, fmt.Appendf(nil, `tickets_dir: %q
worktrees_dir: %q
logs_dir: %q
agents:
  claude:
    binary: true
web:
  host: %q
  port: %d
`, boardA, filepath.Join(scratch, "wt"), filepath.Join(scratch, "logs"), host, portNumber), 0o600))
			// A broken attachment guard must not execute the developer's tmux.
			tools := filepath.Join(scratch, "bin")
			require.NoError(t, os.MkdirAll(tools, 0o755))
			attached := filepath.Join(scratch, "attached")
			require.NoError(t, os.WriteFile(filepath.Join(tools, "tmux"), fmt.Appendf(nil, "#!/bin/sh\nprintf attached > %q\nexit 91\n", attached), 0o755))

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "ls", "--config", configPath, "--tickets-dir", boardB)
			cmd.Dir = scratch
			// The PTY has no terminal emulator to answer OSC color queries.
			cmd.Env = cliTestEnv(t, []string{"TERM=tmux-256color", "TMUX=", "PATH=" + tools + string(os.PathListSeparator) + os.Getenv("PATH")})
			terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 400})
			require.NoError(t, err)
			exited := make(chan struct{})
			var processErr error
			go func() {
				processErr = cmd.Wait()
				close(exited)
			}()
			output := make(chan string, 64)
			readDone := make(chan struct{})
			go func() {
				defer close(readDone)
				defer close(output)
				buf := make([]byte, 32*1024)
				for {
					n, err := terminal.Read(buf)
					if n > 0 {
						select {
						case output <- string(buf[:n]):
						case <-ctx.Done():
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
			t.Cleanup(func() {
				cancel()
				_ = terminal.Close()
				<-exited
				<-readDone
			})
			var transcript strings.Builder
			waitFor := func(wants ...string) string {
				t.Helper()
				var fresh strings.Builder
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				for {
					plain := ansi.Strip(fresh.String())
					if slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(plain, want) }) {
						select {
						case chunk, ok := <-output:
							require.True(t, ok, "PTY closed before %q:\n%s", wants, ansi.Strip(transcript.String()))
							transcript.WriteString(chunk)
							fresh.WriteString(chunk)
						case <-timer.C:
							t.Fatalf("waiting for %q:\n%s", wants, ansi.Strip(transcript.String()))
						}
						continue
					}
					return plain
				}
			}
			send := func(keys string) {
				t.Helper()
				_, err := io.WriteString(terminal, keys)
				require.NoError(t, err)
			}
			select {
			case <-probed:
			case <-ctx.Done():
				t.Fatal("CLI did not probe /api/config")
			}
			initial := waitFor("Requested board B", "file mode", tc.diagnostic, "actions and attachment disabled")
			for _, hint := range []string{"a attach", "p pause", "r retry", "s skip", "n new"} {
				assert.NotContains(t, initial, hint)
			}
			for i, key := range []string{"a", "p", "r", "s", "n", "g"} {
				// Keep the card visible so Bubble Tea does not clip the filter header when an error appears.
				// NUL separates keys so Bubble Tea cannot combine them into one rune message.
				marker := "boardB"[i : i+1]
				send(key + "\x00/\x00" + marker)
				wants := []string{"/" + marker + "▌"}
				if key == "a" {
					wants = append(wants, "attachment is disabled in file mode")
				}
				waitFor(wants...)
				send("\x1b")
				waitFor("file mode")
			}
			send("\r")
			waitFor("Requested board B detail body")
			send("g")
			waitFor("daemon not verified; actions and attachment unavailable")
			send("q")
			waitFor("file mode")
			send("q")
			select {
			case <-exited:
				require.NoError(t, processErr, ansi.Strip(transcript.String()))
			case <-ctx.Done():
				t.Fatal("CLI did not exit after q")
			}
			for chunk := range output {
				transcript.WriteString(chunk)
			}
			assert.NotContains(t, ansi.Strip(transcript.String()), "Daemon board A")
			assert.NoFileExists(t, attached)
			mu.Lock()
			assert.Equal(t, []string{"GET /api/config"}, requests, "no board A reads, mutations, or subscriptions")
			mu.Unlock()
			for path, original := range originals {
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, original, string(data), path)
			}
		})
	}
}
