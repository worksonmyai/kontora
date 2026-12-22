package cli

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	controlstore "github.com/worksonmyai/kontora/internal/orchestrator/store"
)

// noTicketsDirEnv keeps a developer's exported TICKETS_DIR out of Doctor, which
// folds the environment over the config the way every CLI verb does.
func noTicketsDirEnv(t *testing.T) {
	t.Helper()
	t.Setenv(config.TicketsDirEnvVar, "")
	t.Setenv(config.LegacyTicketsDirEnvVar, "")
}

func writeValidConfig(t *testing.T, dir string) string {
	t.Helper()
	configPath := filepath.Join(dir, "config.yaml")
	content := `agents:
  true:
    binary: "true"

stages:
  s:
    prompt: do stuff

pipelines:
  p:
    - stage: s
      agent: "true"
      on_success: done
      on_failure: pause
`
	require.NoError(t, os.WriteFile(configPath, []byte(content), 0o644))
	return configPath
}

// holdDaemonLock takes the flock a running daemon holds beside configPath, for
// the rest of the test. flock is per open file description, so a lock this
// process takes on its own fd still blocks the probe's.
func holdDaemonLock(t *testing.T, configPath string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(filepath.Dir(configPath), "lock"), os.O_CREATE|os.O_RDWR, 0o644)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	t.Cleanup(func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	})
}

func TestDoctor_ValidConfig(t *testing.T) {
	noTicketsDirEnv(t)
	dir := t.TempDir()
	configPath := writeValidConfig(t, dir)

	var buf bytes.Buffer
	err := Doctor(configPath, &buf)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "Config")
	assert.Contains(t, out, "git")
	assert.Contains(t, out, "tmux")
	assert.Contains(t, out, "All checks passed")
}

func TestBugHuntO1DoctorSecondaryAliases(t *testing.T) {
	noTicketsDirEnv(t)
	dir := t.TempDir()
	primary := t.TempDir()
	other := t.TempDir()
	alias := filepath.Join(dir, "other-link")
	require.NoError(t, os.Symlink(other, alias))
	path := filepath.Join(dir, "config.yaml")
	content := fmt.Sprintf("agents: {local: {binary: true}}\nweb: {enabled: false}\ntickets_dir: %q\nsecondary_tickets_dirs: [%q, %q]\n", primary, other, alias)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	var out bytes.Buffer
	require.Error(t, Doctor(path, &out))
	assert.Contains(t, out.String(), "aliases secondary_tickets_dirs[0]")

	// The same aliases are ignored when both point to the effective primary.
	t.Setenv(config.TicketsDirEnvVar, other)
	out.Reset()
	require.NoError(t, Doctor(path, &out))
	assert.Contains(t, out.String(), "All checks passed")
}

func TestBugHuntO1DoctorBoardAuthorityReadOnly(t *testing.T) {
	noTicketsDirEnv(t)
	dir := t.TempDir()
	primary := t.TempDir()
	stateDir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := fmt.Sprintf("agents: {local: {binary: true}}\nweb: {enabled: false}\ntickets_dir: %q\n", primary)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	board, err := controlstore.AcquireBoard(primary, controlstore.Authority{BoardID: "doctor-board", OwnerID: "doctor-owner", StateDir: stateDir})
	require.NoError(t, err)
	require.NoError(t, board.Close())
	require.NoError(t, os.RemoveAll(stateDir))

	var out bytes.Buffer
	require.Error(t, Doctor(path, &out))
	assert.Contains(t, out.String(), "board doctor-board has durable orchestrator authority")
	_, err = os.Stat(stateDir)
	assert.ErrorIs(t, err, os.ErrNotExist, "doctor must not open the authority store")
}

func TestDoctor_WorkflowPreflight(t *testing.T) {
	noTicketsDirEnv(t)
	for _, tc := range []struct {
		name, when, want string
		invalid          bool
	}{
		{"warnings", "field: verdict, equals: approved", `condition branch never taken: "false"`, false},
		{"typo verdict", "field: verdict, equals: aprove", `no reaching agent declares verdict "aprove"`, true},
		{"out of range", "field: exit_code, equals: 300", "outside 0..255", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			data := fmt.Sprintf(`agents:
  true: {binary: "true"}
stages:
  review: {prompt: review}
pipelines:
  deploy:
    version: 2
    entry: deployed
    nodes:
      - {id: deployed, type: wait, mode: deployment, environment: test}
      - {id: review, type: agent, stage: review, agent: "true", verdicts: [approved]}
      - {id: decision, type: condition, when: {%s}}
      - {id: end, type: end, status: done}
    edges:
      - {from: {node: deployed, port: released}, to: review}
      - {from: {node: review, port: complete}, to: decision}
      - {from: {node: decision, port: 'true'}, to: end}
      - {from: {node: decision, port: 'false'}, to: end}
web: {enabled: false}
`, tc.when)
			require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
			var buf bytes.Buffer
			err := Doctor(path, &buf)
			out := buf.String()
			assert.Contains(t, out, tc.want)
			if tc.invalid {
				require.Error(t, err)
			} else {
				require.NoError(t, err, out)
				assert.Regexp(t, `! Pipeline "deploy"\s+node "deployed": wait mode "deployment" requires an existing checkout`, out)
				assert.Contains(t, out, `Witness (entry "deployed"):`)
				assert.Regexp(t, `! Pipeline "deploy"\s+node "decision"`, out)
				assert.NotContains(t, out, `(no failed edge)`)
			}
		})
	}
}

func TestDoctor_Plugins(t *testing.T) {
	noTicketsDirEnv(t)
	for _, tc := range []struct {
		name      string
		script    string
		want      []string
		fail      bool
		runDoctor bool
		extra     string
	}{
		{"missing", "", []string{`✗ Plugin "my-ci" script`, "my-ci.lua"}, true, false, ""},
		{"syntax error", "\nlocal = 1", []string{`✓ Plugin "my-ci" script`, `✗ Plugin "my-ci" load`, "my-ci.lua:2:"}, true, false, ""},
		{"descriptor error", `return require('kontora').plugin {version='1'}`, []string{`✓ Plugin "my-ci" load`, `✗ Plugin "my-ci" descriptor`, "name is required"}, true, false, ""},
		{"plugin row", `return require('kontora').plugin {
  name='ci', version='1', settings={{name='repo', type='string', default='example/repo'}},
  doctor=function(plugin)
    return {{level='ok', name='Repository', detail=plugin.settings.repo .. ' on ' .. plugin.kontora_version}}
  end,
}`, []string{`✓ Plugin "my-ci" descriptor`, `✓ Plugin "my-ci": Repository`, "example/repo on v1.2.3"}, false, true, ""},
		{"plugin failure", `return require('kontora').plugin {
  name='ci', version='1', doctor=function() return {{level='fail', name='Health', detail='not ready'}} end,
}`, []string{`✗ Plugin "my-ci": Health`, "not ready"}, true, true, ""},
		{"malformed row", `return require('kontora').plugin {
  name='ci', version='1', doctor=function() return {{level='ok', name='Incomplete'}} end,
}`, []string{`✗ Plugin "my-ci" doctor`, "doctor row 1: detail must be a string"}, true, true, ""},
		{"negative concurrency", `return require('kontora').plugin {
  name='ci', version='1', doctor=function() error('INVALID_CONFIG_CALLBACK_RAN') end,
}`, []string{`✓ Plugin "my-ci" descriptor`, "max_concurrent_agents must not be negative"}, true, true, "max_concurrent_agents: -1\n"},
		{"invalid default agent", `return require('kontora').plugin {
  name='ci', version='1', doctor=function() error('INVALID_CONFIG_CALLBACK_RAN') end,
}`, []string{`✓ Plugin "my-ci" descriptor`, `default_agent "missing": not found in agents`}, true, true, "default_agent: missing\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "my-ci.lua")
			if tc.script != "" {
				require.NoError(t, os.WriteFile(path, []byte(tc.script), 0o600))
			}
			cfgPath := writeValidConfig(t, dir)
			cfg, err := os.ReadFile(cfgPath)
			require.NoError(t, err)
			cfg = fmt.Appendf(cfg, "\nweb: {enabled: false}\nplugins_dir: %q\nplugins: {my-ci: {path: my-ci.lua}}\n%s", dir, tc.extra)
			require.NoError(t, os.WriteFile(cfgPath, cfg, 0o600))
			var out bytes.Buffer
			err = DoctorWithOptions(cfgPath, &out, DoctorOptions{RunPluginDoctor: tc.runDoctor, Version: "v1.2.3"})
			if tc.fail {
				require.Error(t, err, out.String())
			} else {
				require.NoError(t, err, out.String())
			}
			for _, want := range tc.want {
				require.Contains(t, out.String(), want)
			}
			assert.NotContains(t, out.String(), "INVALID_CONFIG_CALLBACK_RAN")
		})
	}
}

func TestDoctor_ChecksPluginPortsBeforeReachability(t *testing.T) {
	noTicketsDirEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	data := fmt.Sprintf(`agents: {test: {binary: "true"}}
plugins_dir: %q
plugins:
  ci: {path: ci.lua}
  broken: {path: broken.lua}
pipelines:
  deploy:
    version: 2
    entry: pending
    nodes:
      - {id: pending, type: wait, mode: ci/build, timeout: 1h}
      - {id: complete, type: end, status: done}
      - {id: expired, type: end, status: paused}
    edges:
      - {from: {node: pending, port: raedy}, to: expired}
      - {from: {node: pending, port: timeout}, to: expired}
web: {enabled: false}
`, dir)
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.lua"), []byte(`local = 1`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ci.lua"), []byte(`return require('kontora').plugin {
  name='ci', version='1',
  waits={{mode='build', ports={'ready'}, default_poll='1m', probe=function() return {state='pending'} end}},
}`), 0o600))

	var out bytes.Buffer
	require.Error(t, Doctor(path, &out))
	assert.Contains(t, out.String(), `node "pending": unknown port "raedy"`)
	assert.Contains(t, out.String(), `✗ Plugin "broken" load`)
	assert.NotContains(t, out.String(), "unreachable node")
}

func TestDoctor_PluginFailuresAreIndependent(t *testing.T) {
	noTicketsDirEnv(t)
	dir := t.TempDir()
	cfgPath := writeValidConfig(t, dir)
	cfg, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	cfg = bytes.Replace(cfg, []byte(`binary: "true"`), []byte("binary: kontora-doctor-missing-agent"), 1)
	cfg = fmt.Appendf(cfg, `
web: {enabled: false}
plugins_dir: %q
plugins:
  broken: {path: broken.lua}
  missing-setting: {path: required.lua}
  wrong-setting: {path: required.lua, with: {repo: true}}
  healthy: {path: healthy.lua}
notifications:
  channels:
    deferred: {type: broken/missing}
    invalid: {type: healthy/missing}
`, dir)
	cfg = bytes.Replace(cfg, []byte("pipelines:\n"), []byte(`pipelines:
  deploy:
    version: 2
    entry: pending
    nodes:
      - {id: pending, type: wait, mode: healthy/build, timeout: 1h}
      - {id: end, type: end, status: done}
    edges:
      - {from: {node: pending, port: ready}, to: end}
      - {from: {node: pending, port: timeout}, to: end}
`), 1)
	require.NoError(t, os.WriteFile(cfgPath, cfg, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.lua"), []byte(`return require('kontora').plugin {version='1'}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "required.lua"), []byte(`return require('kontora').plugin {
  name='ci', version='1', settings={{name='repo', type='string', required=true}},
  doctor=function() error('INVALID_SETTINGS_CALLBACK_RAN') end,
}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "healthy.lua"), []byte(`return require('kontora').plugin {
  name='ci', version='1', doctor=function() return {{level='ok', name='Health', detail='healthy callback ran'}} end,
  waits={{mode='build', ports={'ready'}, default_poll='1m', needs={'commit'}, probe=function() error('unexpected probe') end}},
}`), 0o600))

	for _, tc := range []struct {
		name string
		run  bool
	}{
		{"without opt-in", false},
		{"with opt-in", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			require.Error(t, DoctorWithOptions(cfgPath, &out, DoctorOptions{RunPluginDoctor: tc.run}))
			text := out.String()
			assert.Contains(t, text, `✗ Plugin "broken" descriptor`)
			assert.Regexp(t, `✗ Plugin "missing-setting" settings\s+with\.repo is required`, text)
			assert.Regexp(t, `✗ Plugin "wrong-setting" settings\s+with\.repo must have type string`, text)
			assert.Contains(t, text, `unknown channel type "healthy/missing"`)
			assert.Contains(t, text, `✗ Agent "true" (kontora-doctor-missing-agent)`)
			assert.Contains(t, text, `node "pending": wait mode "healthy/build" requires an existing checkout`)
			assert.NotContains(t, text, "INVALID_SETTINGS_CALLBACK_RAN")
			if tc.run {
				assert.Contains(t, text, `✓ Plugin "healthy": Health`)
				assert.Contains(t, text, "healthy callback ran")
			} else {
				assert.Regexp(t, `✓ Plugin "healthy" doctor\s+skipped`, text)
				assert.NotContains(t, text, "healthy callback ran")
			}
		})
	}
}

func TestDoctor_Daemon(t *testing.T) {
	cases := []struct {
		name string
		// lock is what sits beside the config: "" none, "stale" a file nothing
		// locks, "held" a file another open description holds, "unreadable"
		// something that is not a file at all.
		lock string
		want string
	}{
		{name: "no lock file means no daemon", want: "not running"},
		{name: "a lock nothing holds is left over from a kill", lock: "stale", want: "not running"},
		{name: "a held lock means a daemon is running", lock: "held", want: "running"},
		{name: "a lock that cannot be opened is reported as read", lock: "unreadable", want: "could not read the lock file"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noTicketsDirEnv(t)
			dir := t.TempDir()
			configPath := writeValidConfig(t, dir)
			lockPath := filepath.Join(dir, "lock")

			switch tc.lock {
			case "stale":
				require.NoError(t, os.WriteFile(lockPath, nil, 0o644))
			case "held":
				holdDaemonLock(t, configPath)
			case "unreadable":
				// Opening a directory O_RDWR fails, which is the branch that
				// reports the error rather than an answer.
				require.NoError(t, os.Mkdir(lockPath, 0o755))
			}

			var buf bytes.Buffer
			require.NoError(t, Doctor(configPath, &buf))

			assert.Regexp(t, `Daemon\s+`+tc.want, buf.String())
			if tc.want == "not running" {
				assert.Contains(t, buf.String(), "kontora start")
			}
			if tc.lock == "stale" || tc.lock == "held" {
				assert.FileExists(t, lockPath, "the probe must not remove the lock file")
			}
		})
	}
}

func TestDoctor_LivePluginErrors(t *testing.T) {
	noTicketsDirEnv(t)
	for _, tc := range []struct {
		name         string
		lockHeld     bool
		invalidDraft bool
		missingAPI   bool
		wrongBoard   bool
	}{
		{name: "last reload error from matching daemon even without a lock beside the draft"},
		{name: "last reload error despite invalid draft", invalidDraft: true},
		{name: "plugin API unavailable is warn-only", missingAPI: true},
		{name: "do not use another board's registry", lockHeld: true, wrongBoard: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			liveBoard := dir
			if tc.wrongBoard {
				liveBoard = t.TempDir()
			}
			var listCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method, "doctor must never mutate the daemon")
				switch r.URL.Path {
				case "/health":
					w.WriteHeader(http.StatusOK)
				case "/api/config":
					assert.Equal(t, "Bearer local-test-token", r.Header.Get("Authorization"))
					fmt.Fprintf(w, `{"tickets_dir":%q}`, liveBoard)
				case "/api/plugins":
					listCalls.Add(1)
					assert.Equal(t, "Bearer local-test-token", r.Header.Get("Authorization"))
					if tc.missingAPI {
						http.NotFound(w, r)
						return
					}
					fmt.Fprint(w, `[{"name":"ci","status":"error","last_error":"previous reload failed"},{"name":"loaded","status":"loaded"}]`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			addr := srv.Listener.Addr().(*net.TCPAddr)
			cfgPath := writeValidConfig(t, dir)
			cfg, err := os.ReadFile(cfgPath)
			require.NoError(t, err)
			cfg = fmt.Appendf(cfg, "\ntickets_dir: %q\nweb: {host: %q, port: %d, token: local-test-token}\n", dir, addr.IP.String(), addr.Port)
			if tc.invalidDraft {
				cfg = append(cfg, "default_agent: missing\n"...)
			}
			require.NoError(t, os.WriteFile(cfgPath, cfg, 0o600))
			if tc.lockHeld {
				holdDaemonLock(t, cfgPath)
			}

			var out bytes.Buffer
			err = Doctor(cfgPath, &out)
			if tc.invalidDraft {
				require.Error(t, err, out.String())
				assert.Contains(t, out.String(), `default_agent "missing": not found`)
			} else {
				require.NoError(t, err, out.String())
			}
			switch {
			case tc.wrongBoard:
				assert.Zero(t, listCalls.Load())
				assert.Contains(t, out.String(), "does not match requested board")
			case tc.missingAPI:
				assert.EqualValues(t, 1, listCalls.Load())
				assert.Contains(t, out.String(), "live status unavailable")
			default:
				assert.EqualValues(t, 1, listCalls.Load())
				assert.Regexp(t, `! Plugin "ci" daemon\s+last_error: previous reload failed`, out.String())
				assert.NotContains(t, out.String(), `Plugin "loaded"`)
			}
		})
	}
}

func TestDoctor_PipelineDefaults(t *testing.T) {
	const warning = "runs one agent on its description rather than a pipeline"

	cases := []struct {
		name     string
		extra    string
		wantWarn bool
	}{
		{name: "no projects and no default_pipeline warns", wantWarn: true},
		{name: "a default_pipeline silences it", extra: "default_pipeline: p\n"},
		{name: "a project that sets a pipeline silences it", extra: "projects:\n  demo:\n    path: %REPO%\n    pipeline: p\n"},
		{name: "a project without a pipeline still warns", extra: "projects:\n  demo:\n    path: %REPO%\n", wantWarn: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noTicketsDirEnv(t)
			dir := t.TempDir()
			configPath := writeValidConfig(t, dir)
			extra := strings.ReplaceAll(tc.extra, "%REPO%", initTestRepo(t))

			content, err := os.ReadFile(configPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(configPath, append(content, []byte(extra)...), 0o644))

			var buf bytes.Buffer
			require.NoError(t, Doctor(configPath, &buf))

			if tc.wantWarn {
				assert.Contains(t, buf.String(), warning)
				return
			}
			assert.NotContains(t, buf.String(), warning)
		})
	}
}

func TestDoctor_ConfigMissing(t *testing.T) {
	var buf bytes.Buffer
	err := Doctor("/nonexistent/path/config.yaml", &buf)
	require.Error(t, err)

	out := buf.String()
	assert.Contains(t, out, "Config")
	assert.Contains(t, out, "Some checks failed")
}

func TestDoctor_ConfigInvalid(t *testing.T) {
	noTicketsDirEnv(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("invalid: {{{"), 0o644))

	var buf bytes.Buffer
	err := Doctor(configPath, &buf)
	require.Error(t, err)

	out := buf.String()
	assert.Contains(t, out, "Config")
	assert.Contains(t, out, "Some checks failed")
}

func TestDoctor_DirMissing(t *testing.T) {
	noTicketsDirEnv(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	content := fmt.Sprintf(`tickets_dir: %s/nonexistent/tickets
logs_dir: %s/nonexistent/logs

agents:
  true:
    binary: "true"

stages:
  s:
    prompt: do stuff

pipelines:
  p:
    - stage: s
      agent: "true"
      on_success: done
      on_failure: pause
`, dir, dir)
	require.NoError(t, os.WriteFile(configPath, []byte(content), 0o644))

	var buf bytes.Buffer
	err := Doctor(configPath, &buf)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "will be auto-created")
}

func TestDoctor_AgentBinaryMissing(t *testing.T) {
	noTicketsDirEnv(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	content := `agents:
  myagent:
    binary: nonexistent-binary-abc123

stages:
  s:
    prompt: do stuff

pipelines:
  p:
    - stage: s
      agent: myagent
      on_success: done
      on_failure: pause
`
	require.NoError(t, os.WriteFile(configPath, []byte(content), 0o644))

	var buf bytes.Buffer
	err := Doctor(configPath, &buf)
	require.Error(t, err)

	out := buf.String()
	assert.Contains(t, out, "nonexistent-binary-abc123")
	assert.Contains(t, out, "Some checks failed")
}

func TestDoctor_WebPortBound(t *testing.T) {
	cases := []struct {
		name          string
		daemonRunning bool
		serveHealth   bool
		wantSymbol    string
		want          string
	}{
		{name: "a port nothing explains is a warning", wantSymbol: "!", want: "taken by another process"},
		{
			name:          "a daemon that lost the port still warns",
			daemonRunning: true,
			wantSymbol:    "!",
			want:          "so the running daemon is not serving this address; it keeps retrying",
		},
		{
			name:        "a port the dashboard answers on is fine",
			serveHealth: true,
			wantSymbol:  "✓",
			want:        "serving the kontora dashboard",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noTicketsDirEnv(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.serveHealth && r.URL.Path == "/health" {
					w.WriteHeader(http.StatusOK)
					return
				}
				http.NotFound(w, r)
			}))
			t.Cleanup(srv.Close)
			port := srv.Listener.Addr().(*net.TCPAddr).Port

			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.yaml")
			content := fmt.Sprintf(`web:
  enabled: true
  host: 127.0.0.1
  port: %d

agents:
  true:
    binary: "true"

stages:
  s:
    prompt: do stuff

pipelines:
  p:
    - stage: s
      agent: "true"
      on_success: done
      on_failure: pause
`, port)
			require.NoError(t, os.WriteFile(configPath, []byte(content), 0o644))
			if tc.daemonRunning {
				holdDaemonLock(t, configPath)
			}

			var buf bytes.Buffer
			// Port bound is a warning, not a failure.
			require.NoError(t, Doctor(configPath, &buf))

			out := buf.String()
			assert.Regexp(t, tc.wantSymbol+` Web port\s+.*`+regexp.QuoteMeta(tc.want), out)
			assert.Contains(t, out, fmt.Sprintf("127.0.0.1:%d", port))
			assert.NotContains(t, out, "has no dashboard")
		})
	}
}

func TestDoctor_RemoteServers(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	reply := func(status int, board string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/peer/v1/config", r.URL.Path)
			assert.Equal(t, "Bearer private-token", r.Header.Get("Authorization"))
			w.Header().Set("X-Kontora-Board", board)
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for _, tc := range []struct {
		name, url  string
		mode       os.FileMode
		symbol     string
		want, more string
	}{
		{"accepted", reply(200, "studio"), 0o600, "✓", "accepts this board", ""},
		{"readable token", reply(200, "studio"), 0o644, "!", "is readable by group or other (mode 0644)", "accepts this board"},
		{"rejected token", reply(401, ""), 0o600, "!", "rejected the token", ""},
		{"wrong board", reply(200, "other"), 0o600, "!", "has a board ID other than studio", ""},
		{"stopped", closed.URL, 0o600, "!", "Connection refused by 127.0.0.1", ""},
		{"missing token", closed.URL, 0, "!", "token_file: ", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noTicketsDirEnv(t)
			dir := t.TempDir()
			token := filepath.Join(dir, "token")
			if tc.mode != 0 {
				require.NoError(t, os.WriteFile(token, []byte("private-token"), tc.mode))
			}
			configPath := writeValidConfig(t, dir)
			f, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0)
			require.NoError(t, err)
			_, err = fmt.Fprintf(f, "\nremote_servers:\n  - name: Studio\n    id: studio\n    url: %s\n    token_file: %s\n", tc.url, token)
			require.NoError(t, err)
			require.NoError(t, f.Close())

			var buf bytes.Buffer
			require.NoError(t, Doctor(configPath, &buf), "an unreachable server is a warning")
			assert.Regexp(t, tc.symbol+` Server "Studio"\s+.*`+regexp.QuoteMeta(tc.want), buf.String())
			assert.Contains(t, buf.String(), tc.more)
			assert.NotContains(t, buf.String(), "private-token")
		})
	}
}

func TestDoctor_ProjectPaths(t *testing.T) {
	noTicketsDirEnv(t)
	repo := initTestRepo(t)
	notARepo := t.TempDir()

	cases := []struct {
		name     string
		path     string
		wantFail bool
		want     string
	}{
		{name: "a git repository passes", path: repo, want: repo},
		{name: "a directory that is not a repository fails", path: notARepo, wantFail: true, want: "not a git repository"},
		{name: "a missing path fails", path: filepath.Join(notARepo, "gone"), wantFail: true, want: "does not exist"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.yaml")
			content := fmt.Sprintf(`agents:
  true:
    binary: "true"

stages:
  s:
    prompt: do stuff

pipelines:
  p:
    - stage: s
      agent: "true"
      on_success: done
      on_failure: pause

projects:
  demo:
    path: %s
`, tc.path)
			require.NoError(t, os.WriteFile(configPath, []byte(content), 0o644))

			var buf bytes.Buffer
			err := Doctor(configPath, &buf)
			if tc.wantFail {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Contains(t, buf.String(), tc.want)
		})
	}
}

func TestDoctor_WarningsAreCounted(t *testing.T) {
	noTicketsDirEnv(t)
	// A missing directory is a warning, so the closing line must not claim a
	// clean bill of health.
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	content := fmt.Sprintf(`tickets_dir: %s/nonexistent/tickets

agents:
  true:
    binary: "true"

stages:
  s:
    prompt: do stuff

pipelines:
  p:
    - stage: s
      agent: "true"
      on_success: done
      on_failure: pause
`, dir)
	require.NoError(t, os.WriteFile(configPath, []byte(content), 0o644))

	var buf bytes.Buffer
	require.NoError(t, Doctor(configPath, &buf))
	assert.Regexp(t, `All checks passed, with \d+ warning`, buf.String())
}

func TestDoctor_ReportsTicketsDirSource(t *testing.T) {
	envDir := t.TempDir()

	cases := []struct {
		name       string
		env        string
		wantSource bool
	}{
		{name: "config value stands", env: ""},
		{name: "environment overrides the config", env: envDir, wantSource: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(config.TicketsDirEnvVar, tc.env)
			t.Setenv(config.LegacyTicketsDirEnvVar, "")

			configPath := writeValidConfig(t, t.TempDir())

			var buf bytes.Buffer
			require.NoError(t, Doctor(configPath, &buf))
			out := buf.String()

			if !tc.wantSource {
				assert.NotContains(t, out, config.TicketsDirEnvVar)
				return
			}
			assert.Contains(t, out, envDir)
			assert.Contains(t, out, config.TicketsDirEnvVar)
			assert.Contains(t, out, "Tickets dir conflict")
			assert.Regexp(t, `All checks passed, with \d+ warning`, out)
		})
	}
}

func TestDoctor_NotificationChannels(t *testing.T) {
	const secretValue = "s3cr3t-webhook-url"

	tests := []struct {
		name string
		// setup writes the credential file and returns the channel YAML.
		setup     func(t *testing.T, dir string) string
		wantLevel string
		wantIn    []string
	}{
		{
			name: "a set environment variable",
			setup: func(t *testing.T, _ string) string {
				t.Setenv("KONTORA_DOCTOR_TOKEN", secretValue)
				return "      type: telegram\n      secret_env: KONTORA_DOCTOR_TOKEN\n      chat_id: \"1\"\n"
			},
			wantLevel: "✓",
			wantIn:    []string{`Notify "tg" (telegram)`, "$KONTORA_DOCTOR_TOKEN"},
		},
		{
			name: "an unset environment variable",
			setup: func(t *testing.T, _ string) string {
				t.Setenv("KONTORA_DOCTOR_TOKEN", "")
				return "      type: telegram\n      secret_env: KONTORA_DOCTOR_TOKEN\n      chat_id: \"1\"\n"
			},
			wantLevel: "!",
			wantIn:    []string{"$KONTORA_DOCTOR_TOKEN", "empty or unset"},
		},
		{
			name: "a readable owner-only file",
			setup: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "hook-url")
				require.NoError(t, os.WriteFile(path, []byte(secretValue), 0o600))
				return "      type: mattermost\n      secret_file: " + path + "\n"
			},
			wantLevel: "✓",
			wantIn:    []string{`Notify "tg" (mattermost)`},
		},
		{
			name: "a world-readable file",
			setup: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "hook-url")
				require.NoError(t, os.WriteFile(path, []byte(secretValue), 0o644))
				return "      type: mattermost\n      secret_file: " + path + "\n"
			},
			wantLevel: "!",
			wantIn:    []string{"readable by group or other"},
		},
		{
			name: "an empty file",
			setup: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "hook-url")
				require.NoError(t, os.WriteFile(path, nil, 0o600))
				return "      type: mattermost\n      secret_file: " + path + "\n"
			},
			wantLevel: "!",
			wantIn:    []string{"is empty"},
		},
		{
			name: "a missing file",
			setup: func(_ *testing.T, dir string) string {
				return "      type: mattermost\n      secret_file: " + filepath.Join(dir, "gone") + "\n"
			},
			wantLevel: "!",
			wantIn:    []string{"reading", "gone"},
		},
		{
			// The daemon trims what it reads, so a file holding only a newline
			// resolves to nothing. Doctor used to stat it and call it fine.
			name: "a file holding only whitespace",
			setup: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "hook-url")
				require.NoError(t, os.WriteFile(path, []byte("\n  \n"), 0o600))
				return "      type: mattermost\n      secret_file: " + path + "\n"
			},
			wantLevel: "!",
			wantIn:    []string{"is empty"},
		},
		{
			// The URL is the credential for an incoming webhook, so a row that
			// printed it would put one in every pasted bug report.
			name: "a webhook prints its secret source, not its url",
			setup: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "token")
				require.NoError(t, os.WriteFile(path, []byte(secretValue), 0o600))
				return "      type: webhook\n      url: https://example.test/hooks/" + secretValue + "\n      secret_file: " + path + "\n"
			},
			wantLevel: "✓",
			wantIn:    []string{"token"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			noTicketsDirEnv(t)
			dir := t.TempDir()
			configPath := writeValidConfig(t, dir)

			body, err := os.ReadFile(configPath)
			require.NoError(t, err)
			body = append(body, []byte("\nnotifications:\n  channels:\n    tg:\n"+tt.setup(t, dir))...)
			require.NoError(t, os.WriteFile(configPath, body, 0o644))

			var buf bytes.Buffer
			require.NoError(t, Doctor(configPath, &buf))

			out := buf.String()
			for _, want := range tt.wantIn {
				assert.Contains(t, out, want)
			}
			assert.NotContains(t, out, secretValue, "doctor must print the source, never the value")

			for line := range strings.SplitSeq(out, "\n") {
				if strings.Contains(line, "Notify ") {
					assert.Contains(t, line, tt.wantLevel)
				}
			}
		})
	}
}
