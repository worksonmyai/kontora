package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	controlstore "github.com/worksonmyai/kontora/internal/orchestrator/store"
	"github.com/worksonmyai/kontora/internal/pipeline"
	"github.com/worksonmyai/kontora/internal/plugin/bundled"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/web"
)

type DoctorOptions struct {
	// RunPluginDoctor opts in to running trusted callbacks with host access.
	RunPluginDoctor bool
	Version         string
}

// Doctor runs a series of checks against the kontora setup and prints
// results as colored status indicators, without running plugin callbacks.
func Doctor(configPath string, w io.Writer) error {
	return DoctorWithOptions(configPath, w, DoctorOptions{})
}

// DoctorWithOptions returns an error if any hard prerequisite fails.
func DoctorWithOptions(configPath string, w io.Writer, opts DoctorOptions) error {
	var hasFail bool
	var warnings int

	check := func(level, name, detail string) {
		printCheck(w, level, name, detail)
		switch level {
		case "FAIL":
			hasFail = true
		case "WARN":
			warnings++
		}
	}

	fmt.Fprintln(w, styleBold.Render("Checking kontora setup..."))
	fmt.Fprintln(w)

	ctx := context.Background()
	var stateDir string
	var descriptors config.Catalog
	var callbacks map[string]registry.Spec
	defer func() {
		for _, spec := range callbacks {
			_ = spec.Runtime.Close(ctx)
		}
		if stateDir != "" {
			_ = os.RemoveAll(stateDir)
		}
	}()
	cfg, err := configload.LoadForDoctor(configPath, func(cfg *config.Config) (config.Catalog, error) {
		if opts.RunPluginDoctor {
			var err error
			stateDir, err = os.MkdirTemp("", "kontora-doctor-")
			if err != nil {
				check("FAIL", "Plugin state", err.Error())
			}
		}
		resolved, ready, err := resolveDoctorPlugins(ctx, cfg, opts.RunPluginDoctor, stateDir, check)
		descriptors, callbacks = resolved, ready
		return resolved, err
	})
	var ticketsDirEnv, ticketsDirFile string
	if err != nil {
		label := "Config"
		if cfg != nil {
			label = "Plugin config"
		}
		check("FAIL", label, err.Error())
	} else {
		check("OK", "Config", configPath)
	}
	if cfg != nil {
		// The environment outranks the file for tickets_dir, so record what the
		// file said before folding it in: this is the one setting that can move
		// under the user without the config showing it.
		ticketsDirFile = config.ExpandTilde(cfg.TicketsDir)
		ticketsDirEnv = cfg.ApplyEnvOverrides()
	}

	daemonRunning := checkDaemon(configPath, check)

	checkDirs(cfg, ticketsDirEnv, ticketsDirFile, check)
	checkBoardSources(cfg, check)
	checkTools(check)
	checkAgents(cfg, check)
	checkProjects(cfg, check)
	checkWorkflows(cfg, descriptors, check)
	checkPlannotator(cfg, check)
	checkNotifications(cfg, check)
	if cfg != nil && len(callbacks) > 0 {
		checkDoctorCallbacks(ctx, cfg.InstanceName, opts.Version, callbacks, check)
		callbacks = nil // The registry closed these runtimes.
	}
	checkLivePluginErrors(configPath, cfg, daemonRunning, check)
	checkWebPort(cfg, daemonRunning, check)
	checkRemoteServers(ctx, cfg, check)

	fmt.Fprintln(w)
	switch {
	case hasFail:
		fmt.Fprintln(w, styleFail.Render("Some checks failed."))
		return fmt.Errorf("one or more checks failed")
	case warnings == 1:
		fmt.Fprintln(w, styleWarn.Render("All checks passed, with 1 warning."))
	case warnings > 1:
		fmt.Fprintln(w, styleWarn.Render(fmt.Sprintf("All checks passed, with %d warnings.", warnings)))
	default:
		fmt.Fprintln(w, styleOK.Render("All checks passed."))
	}
	return nil
}

// checkFunc records one check result under a level of "OK", "WARN" or "FAIL".
type checkFunc func(level, name, detail string)

func checkWorkflows(cfg *config.Config, descriptors config.Catalog, check checkFunc) {
	if cfg == nil {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Pipelines)) {
		graph := cfg.Pipelines[name].Graph
		if graph == nil {
			continue
		}
		label := fmt.Sprintf("Pipeline %q", name)
		result := pipeline.PreflightGraph(graph, descriptors, pipeline.GraphPreflightLimit)
		for _, diagnostic := range result.Diagnostics {
			if diagnostic.PausedInPlace {
				continue
			}
			var detail strings.Builder
			fmt.Fprintf(&detail, "node %q: %s\n", diagnostic.Node, diagnostic.Reason)
			writeSimulationWitness(&detail, graph.Entry, diagnostic.Path())
			check("WARN", label, strings.TrimSuffix(detail.String(), "\n"))
		}
		if result.Inconclusive {
			check("WARN", label, fmt.Sprintf("preflight inconclusive after %d interpreter steps", result.Explored))
		}
	}
}

// checkDaemon reports whether a daemon holds the lock beside the config, and
// returns that answer for the checks that read it. A stopped daemon is the
// usual reason a new ticket sits at todo and nothing happens, so it warns.
func checkDaemon(configPath string, check checkFunc) bool {
	running, err := daemonHoldsLock(filepath.Join(filepath.Dir(configPath), "lock"))
	switch {
	case err != nil:
		check("WARN", "Daemon", fmt.Sprintf("could not read the lock file: %v", err))
		return false
	case running:
		check("OK", "Daemon", "running")
		return true
	default:
		check("WARN", "Daemon", "not running. Run `kontora start` to pick up tickets.")
		return false
	}
}

// daemonHoldsLock reports whether another process holds the daemon's flock on
// lockPath. A daemon removes the file on exit, so a missing file means no
// daemon; a file nothing locks is left over from a kill.
//
// It never removes the file, because it runs beside a live daemon. A daemon
// that has created its lock file but not yet taken the flock reads as stale in
// that instant.
func daemonHoldsLock(lockPath string) (bool, error) {
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0o644)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}

// checkDirs reports the three working directories. They are warn-only: the
// daemon creates them on first use.
func checkDirs(cfg *config.Config, ticketsDirEnv, ticketsDirFile string, check checkFunc) {
	if cfg == nil {
		return
	}
	ticketsDetail := ""
	if ticketsDirEnv != "" {
		ticketsDetail = fmt.Sprintf(" (from $%s, overriding config)", ticketsDirEnv)
	}
	for _, dir := range []struct {
		name   string
		path   string
		detail string
	}{
		{"Tickets dir", config.ExpandTilde(cfg.TicketsDir), ticketsDetail},
		{"Logs dir", config.ExpandTilde(cfg.LogsDir), ""},
		{"Worktrees dir", config.ExpandTilde(cfg.WorktreesDir), ""},
	} {
		if info, err := os.Stat(dir.path); err == nil && info.IsDir() {
			check("OK", dir.name, dir.path+dir.detail)
		} else {
			check("WARN", dir.name, fmt.Sprintf("%s%s (will be auto-created)", dir.path, dir.detail))
		}
	}
	if ticketsDirEnv != "" && ticketsDirFile != config.ExpandTilde(cfg.TicketsDir) {
		check("WARN", "Tickets dir conflict", fmt.Sprintf(
			"$%s points at %s, but the config says %s. Every command reads the first; a daemon that cannot see the variable reads the second.",
			ticketsDirEnv, config.ExpandTilde(cfg.TicketsDir), ticketsDirFile))
	}
}

func checkBoardSources(cfg *config.Config, check checkFunc) {
	if cfg == nil {
		return
	}
	if _, err := cfg.SecondarySources(); err != nil {
		check("FAIL", "Secondary tickets dirs", err.Error())
	}
	// Discover without opening the authority store: even valid authority
	// prevents daemon startup, and doctor need not acquire locks or recover it.
	authority, err := controlstore.Discover(config.ExpandTilde(cfg.TicketsDir))
	switch {
	case err == nil:
		check("FAIL", "Board authority", fmt.Sprintf("board %s has durable orchestrator authority; managed execution is disabled", authority.BoardID))
	case !errors.Is(err, os.ErrNotExist):
		check("FAIL", "Board authority", err.Error())
	}
}

// checkTools reports the binaries kontora cannot run without.
func checkTools(check checkFunc) {
	for _, tool := range []string{"git", "tmux"} {
		if _, err := exec.LookPath(tool); err != nil {
			check("FAIL", tool, "not found on PATH")
		} else {
			check("OK", tool, "found")
		}
	}
}

// checkAgents reports each configured agent binary.
func checkAgents(cfg *config.Config, check checkFunc) {
	if cfg == nil {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Agents)) {
		agent := cfg.Agents[name]
		label := fmt.Sprintf("Agent %q (%s)", name, agent.Binary)
		resolved, err := process.LookupBinary(agent.Binary)
		if err != nil {
			check("FAIL", label, err.Error())
		} else {
			check("OK", label, resolved)
		}
	}
}

// checkProjects reports each project repository. A path that is not a git
// worktree cannot have a branch cut from it, so every ticket for that project
// pauses at pickup. With nothing to select a pipeline from, a new ticket also
// runs no pipeline at all.
func checkProjects(cfg *config.Config, check checkFunc) {
	if cfg == nil {
		return
	}
	if noPipelineDefault(cfg) {
		check("WARN", "Pipeline defaults", "no default_pipeline, and no project sets one, so a new ticket runs one agent on its description rather than a pipeline")
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Projects)) {
		path := config.ExpandTilde(cfg.Projects[name].Path)
		label := fmt.Sprintf("Project %q", name)
		switch info, err := os.Stat(path); {
		case err != nil:
			check("FAIL", label, fmt.Sprintf("%s does not exist", path))
		case !info.IsDir():
			check("FAIL", label, fmt.Sprintf("%s is not a directory", path))
		case !isGitRepo(path):
			check("FAIL", label, fmt.Sprintf("%s is not a git repository", path))
		default:
			check("OK", label, path)
		}
	}
}

// noPipelineDefault reports whether nothing in the config can give a new ticket
// a pipeline. A project that sets one still leaves paths outside it bare, but
// the user has said what they want, so it stays quiet.
func noPipelineDefault(cfg *config.Config) bool {
	if cfg.DefaultPipeline != "" {
		return false
	}
	for _, project := range cfg.Projects {
		if project.Pipeline != "" {
			return false
		}
	}
	return true
}

// checkPlannotator is warn-only: plannotator is needed for `review` and
// `annotate`, not for running agents.
func checkPlannotator(cfg *config.Config, check checkFunc) {
	if cfg == nil || cfg.Plannotator.Binary == "" {
		return
	}
	label := fmt.Sprintf("Plannotator (%s)", cfg.Plannotator.Binary)
	if resolved, err := process.LookupBinary(cfg.Plannotator.Binary); err != nil {
		check("WARN", label, "not found on PATH (only needed for review/annotate)")
	} else {
		check("OK", label, resolved)
	}
}

// checkNotifications reports whether each channel would build, by resolving
// its credential exactly the way the daemon does. It is warn-only: a channel
// that cannot be built is dropped at startup and the daemon runs on without it.
//
// It prints the channel name, its type and the source of the secret, never the
// secret, and never a webhook URL: for a Slack-style incoming webhook that URL
// is the credential. That is the whole point of the check: a token in `kontora
// doctor` output would be a token in every pasted bug report.
func checkNotifications(cfg *config.Config, check checkFunc) {
	if cfg == nil {
		return
	}
	// Enabled defaults to true, so only an explicit false disables it. Reported
	// rather than skipped: a configured channel and no notifications is exactly
	// what somebody runs doctor to explain.
	if cfg.Notifications.Enabled != nil && !*cfg.Notifications.Enabled && len(cfg.Notifications.Channels) > 0 {
		check("WARN", "Notifications", "disabled by notifications.enabled: false; no channel is built")
		return
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Notifications.Channels)) {
		ch := cfg.Notifications.Channels[name]
		label := fmt.Sprintf("Notify %q (%s)", name, ch.Type)
		if _, err := ch.ResolveSecret(); err != nil {
			check("WARN", label, err.Error())
			continue
		}
		if ch.SecretFile != "" {
			if warning, ok := secretFileMode(config.ExpandTilde(ch.SecretFile)); ok {
				check("WARN", label, warning)
				continue
			}
		}
		check("OK", label, ch.SecretSource())
	}
}

func resolveDoctorPlugins(ctx context.Context, cfg *config.Config, runDoctor bool, stateDir string, check checkFunc) (config.Catalog, map[string]registry.Spec, error) {
	specs := make(map[string]registry.Spec, len(cfg.Plugins))
	defer func() {
		for _, spec := range specs {
			_ = spec.Runtime.Close(ctx)
		}
	}()
	loaded := *cfg
	loaded.Plugins = make(map[string]config.Plugin, len(cfg.Plugins))
	for i, name := range slices.Sorted(maps.Keys(cfg.Plugins)) {
		dir := ""
		if stateDir != "" {
			dir = filepath.Join(stateDir, strconv.Itoa(i))
		}
		if spec, ok := checkPluginScript(ctx, cfg, name, dir, check); ok {
			specs[name] = spec
			loaded.Plugins[name] = cfg.Plugins[name]
		}
	}
	resolve := catalog.Resolver(ctx, func(_ context.Context, name, _ string) (pluginwire.Descriptor, error) {
		return specs[name].Descriptor, nil
	})
	descriptors, err := resolve(&loaded)
	if err != nil {
		return nil, nil, err
	}
	resolved := doctorCatalog{Catalog: descriptors, loaded: loaded.Plugins}

	callbacks := make(map[string]registry.Spec)
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[name]
		settings, err := descriptors.PluginSettings(name)
		if err == nil {
			err = settings.Validate(spec.With)
		}
		if err != nil {
			check("FAIL", fmt.Sprintf("Plugin %q settings", name), err.Error())
			continue
		}
		check("OK", fmt.Sprintf("Plugin %q settings", name), "valid")
		if !slices.Contains(spec.Descriptor.Capabilities, "doctor") {
			continue
		}
		if !runDoctor {
			check("OK", fmt.Sprintf("Plugin %q doctor", name), "skipped (use --run-plugin-doctor for trusted scripts)")
			continue
		}
		if stateDir != "" {
			callbacks[name] = spec
			delete(specs, name)
		}
	}
	return resolved, callbacks, nil
}

func checkDoctorCallbacks(ctx context.Context, instance, version string, callbacks map[string]registry.Spec, check checkFunc) {
	r := registry.New(ctx, instance, version, "", nil, nil)
	r.Replace(callbacks)
	defer func() { _ = r.Close(ctx) }()
	for _, name := range slices.Sorted(maps.Keys(callbacks)) {
		rows, err := r.Doctor(ctx, name)
		label := fmt.Sprintf("Plugin %q doctor", name)
		if err != nil {
			check("FAIL", label, err.Error())
			continue
		}
		for _, row := range rows {
			check(strings.ToUpper(row.Level), fmt.Sprintf("Plugin %q: %s", name, row.Name), row.Detail)
		}
	}
}

func checkPluginScript(ctx context.Context, cfg *config.Config, name, stateDir string, check checkFunc) (registry.Spec, bool) {
	label := fmt.Sprintf("Plugin %q", name)
	path, err := catalog.ConfiguredScriptPath(cfg, name)
	if err == nil && path == "" {
		_, _, err = bundled.Lookup(name)
	}
	if err != nil {
		check("FAIL", label+" script", err.Error())
		return registry.Spec{}, false
	}
	plugin, err := configload.LoadConfigured(ctx, name, path, cfg.Plugins[name], lua.Options{StateDir: stateDir})
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		check("FAIL", label+" script", err.Error())
		return registry.Spec{}, false
	}
	if path == "" {
		check("OK", label+" script", "bundled")
	} else {
		check("OK", label+" script", path)
	}
	if err != nil && !errors.Is(err, lua.ErrInvalidDescriptor) {
		check("FAIL", label+" load", err.Error())
		return registry.Spec{}, false
	}
	check("OK", label+" load", "loaded")
	if err != nil {
		check("FAIL", label+" descriptor", err.Error())
		return registry.Spec{}, false
	}
	check("OK", label+" descriptor", "valid")
	checkPluginProviders(label, plugin.Providers, check)
	return registry.Spec{
		Path: path, Descriptor: plugin.Descriptor, Runtime: plugin.Runtime,
		With: cfg.Plugins[name].With, Grants: plugin.Grants, Providers: plugin.Providers,
	}, true
}

// The daemon can have a different environment, so missing local prerequisites are warnings.
func checkPluginProviders(label string, providers pluginwire.ProviderPolicy, check checkFunc) {
	for _, name := range slices.Sorted(maps.Keys(providers.HTTP)) {
		binding := providers.HTTP[name]
		key := label + " provider.http:" + name
		if binding.Credential != "" && os.Getenv(binding.Credential) == "" {
			check("WARN", key, "configured credential is missing or empty")
			continue
		}
		check("OK", key, "allowed methods: "+strings.Join(binding.Methods, ", "))
	}
	for _, name := range slices.Sorted(maps.Keys(providers.Exec)) {
		profile := providers.Exec[name]
		key := label + " provider.exec:" + name
		if _, err := exec.LookPath(profile.Binary); err != nil {
			check("WARN", key, "configured binary is missing or not executable")
			continue
		}
		check("OK", key, fmt.Sprintf("allowed argument forms: %d", len(profile.Args)))
	}
}

// doctorCatalog defers descriptor checks only where doctor has already
// diagnosed the missing descriptor or will check the settings independently.
type doctorCatalog struct {
	config.Catalog
	loaded map[string]config.Plugin
}

func (c doctorCatalog) PluginSettings(string) (*config.PluginSettings, error) { return nil, nil }

func (c doctorCatalog) ChannelType(name string) (*config.PluginChannelType, error) {
	key, _, _ := strings.Cut(name, "/")
	if _, ok := c.loaded[key]; !ok {
		return nil, nil
	}
	return c.Catalog.ChannelType(name)
}

func (c doctorCatalog) WaitMode(name string) (*config.PluginWaitMode, error) {
	key, _, _ := strings.Cut(name, "/")
	if _, ok := c.loaded[key]; !ok {
		return nil, nil
	}
	return c.Catalog.WaitMode(name)
}

func (c doctorCatalog) ActionMode(name string) (*config.PluginActionMode, error) {
	key, _, _ := strings.Cut(name, "/")
	if _, ok := c.loaded[key]; !ok {
		return nil, nil
	}
	return c.Catalog.ActionMode(name)
}

func checkLivePluginErrors(configPath string, cfg *config.Config, daemonRunning bool, check checkFunc) {
	if cfg == nil {
		// An invalid draft can be why the live registry has a reload error.
		var err error
		cfg, err = configload.LoadDaemonConnection(configPath)
		if err != nil {
			return
		}
		cfg.ApplyEnvOverrides()
	}
	if cfg.Web.Enabled != nil && !*cfg.Web.Enabled {
		return
	}
	client, err := LocalClient(cfg)
	if err != nil {
		if daemonRunning {
			check("WARN", "Daemon plugins", fmt.Sprintf("live status unavailable: %v", err))
		}
		return
	}
	statuses, err := client.ListPlugins()
	if err != nil {
		check("WARN", "Daemon plugins", fmt.Sprintf("live status unavailable: %v", err))
		return
	}
	for _, status := range statuses {
		if status.LastError != "" {
			// The daemon may still be serving its last good runtime.
			check("WARN", fmt.Sprintf("Plugin %q daemon", status.Name), "last_error: "+status.LastError)
		}
	}
}

// secretFileMode reports a credential file whose mode lets anyone but the owner
// read it. Readability and emptiness are ResolveSecret's answer to give.
func secretFileMode(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm()&0o077 == 0 {
		return "", false
	}
	return fmt.Sprintf("%s is readable by group or other (mode %04o)", path, info.Mode().Perm()), true
}

// checkRemoteServers is warn-only: a server may be a laptop that is asleep.
func checkRemoteServers(ctx context.Context, cfg *config.Config, check checkFunc) {
	if cfg == nil || len(cfg.RemoteServers) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	results := make([]error, len(cfg.RemoteServers))
	var probes sync.WaitGroup
	for i, server := range cfg.RemoteServers {
		probes.Go(func() { results[i] = web.ProbeServer(ctx, server) })
	}
	probes.Wait()
	for i, server := range cfg.RemoteServers {
		label := fmt.Sprintf("Server %q", server.Name)
		if warning, ok := secretFileMode(config.ExpandTilde(server.TokenFile)); ok {
			check("WARN", label, warning)
		}
		if err := results[i]; err != nil {
			check("WARN", label, err.Error())
			continue
		}
		check("OK", label, server.URL+" accepts this board")
	}
}

// checkWebPort is warn-only: a port the dashboard answers on is its own, not a
// conflict. A running daemon is not proof of that on its own, because the
// daemon carries on and retries when it cannot bind an address, so each address
// is asked directly.
func checkWebPort(cfg *config.Config, daemonRunning bool, check checkFunc) {
	if cfg == nil || cfg.Web.Enabled == nil || !*cfg.Web.Enabled {
		return
	}
	for _, host := range cfg.Web.BindHosts() {
		addr := net.JoinHostPort(web.UnbracketHost(host), strconv.Itoa(cfg.Web.Port))
		checkWebAddress(addr, daemonRunning, check)
	}
}

func checkWebAddress(addr string, daemonRunning bool, check checkFunc) {
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		ln.Close()
		check("OK", "Web port", fmt.Sprintf("%s is available", addr))
		return
	}
	detail := fmt.Sprintf("cannot listen on %s (%v)", addr, err)
	if errors.Is(err, syscall.EADDRINUSE) {
		if servesDashboard(addr) {
			check("OK", "Web port", fmt.Sprintf("%s is serving the kontora dashboard", addr))
			return
		}
		detail = fmt.Sprintf("%s is taken by another process (%v)", addr, err)
	}
	if daemonRunning {
		detail += ", so the running daemon is not serving this address; it keeps retrying"
	}
	check("WARN", "Web port", detail)
}

// servesDashboard reports whether whatever holds addr answers the dashboard's
// /health with a 200. That endpoint takes no token, so the probe also works
// against a daemon configured with one.
func servesDashboard(addr string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// isGitRepo reports whether path is inside a git working tree.
func isGitRepo(path string) bool {
	cmd := exec.Command("git", "-C", path, "rev-parse", "--is-inside-work-tree")
	return cmd.Run() == nil
}

func printCheck(w io.Writer, level, name, detail string) {
	var symbol string
	switch level {
	case "OK":
		symbol = styleOK.Render("✓")
	case "WARN":
		symbol = styleWarn.Render("!")
	case "FAIL":
		symbol = styleFail.Render("✗")
	}
	fmt.Fprintf(w, "  %s %-30s %s\n", symbol, name, styleFaint.Render(detail))
}
