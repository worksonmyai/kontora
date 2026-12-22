package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/watcher"
	"github.com/worksonmyai/kontora/internal/web"
)

// errNoConfigPath is returned when a reload is requested but the daemon was
// started without WithConfigPath, so there is no file to re-read.
var errNoConfigPath = errors.New("no config path set")

// reloadConfig re-reads the config file, validates it in full, pins the
// restart-only settings to the values the daemon started with, and publishes
// the result. A parse or validation failure leaves the running config in place
// and returns the error; nothing is applied piecemeal.
//
// Agents already running keep the prompt, arguments, timeout, and binary they
// started with. A reload affects the next stage that starts.
func (d *Daemon) reloadConfig() error {
	_, err := d.reloadConfigSnapshot()
	return err
}

func (d *Daemon) configLoader() configload.Loader {
	return configload.Loader{PluginsDir: d.config().PluginsDir}
}

func (d *Daemon) reloadConfigSnapshot() (*config.Config, error) {
	// Config saves take the same lock before validation and call reloadConfigLocked.
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()
	return d.reloadConfigLocked()
}

func (d *Daemon) applyConfigOverrides(next *config.Config) {
	next.ApplyEnvOverrides()
	if d.configOverride != nil {
		d.configOverride(next)
	}
}

// Compare effective definitions, not cursors or YAML syntax. Even an unused
// name (or one with matching legacy stage and graph entry) cannot change kind.
func validateLivePipelineKinds(cur, next *config.Config) error {
	for _, name := range slices.Sorted(maps.Keys(cur.Pipelines)) {
		before := cur.Pipelines[name]
		after, ok := next.Pipelines[name]
		if !ok || before.IsGraph() == after.IsGraph() {
			continue
		}
		from, to := "legacy list", "graph"
		if before.IsGraph() {
			from, to = to, from
		}
		return fmt.Errorf("pipeline %q cannot change format on live reload (%s to %s); keep the old definition and add the new format under a new pipeline name. If this change is already on disk, restore the previous definition before restarting", name, from, to)
	}
	return nil
}

func validateRemoteMutation(cur, next *config.Config) error {
	if !slices.Equal(cur.RemoteServers, next.RemoteServers) {
		return errors.New("edit remote_servers in the config file and restart the daemon")
	}
	if cur.RemoteAccess.ID != next.RemoteAccess.ID || !slices.Equal(cur.RemoteAccess.Clients, next.RemoteAccess.Clients) {
		return errors.New("edit remote_access in the config file and restart the daemon")
	}
	return nil
}

func (d *Daemon) reloadContext() context.Context {
	if d.reloadCtx != nil {
		return d.reloadCtx
	}
	return context.Background()
}

func (d *Daemon) reloadConfigLocked() (_ *config.Config, err error) {
	if d.configPath == "" {
		return nil, errNoConfigPath
	}

	ctx := d.reloadContext()
	started := time.Now()
	loader := d.configLoader()
	loader.WatchScripts = func(paths []string) { d.refreshConfigWatch(paths, true) }
	defer func() {
		if err != nil && ctx.Err() == nil {
			d.pluginReloadFailed(started, err)
		}
	}()
	d.refreshConfigWatch(nil, false)
	next, plugins, err := loader.LoadPlugins(ctx, d.configPath)
	if err != nil {
		return nil, err
	}
	defer func() { plugins.Close() }()
	d.applyConfigOverrides(next)
	cur := d.config()
	if err := validateLivePipelineKinds(cur, next); err != nil {
		return nil, err
	}
	if err := next.Web.ValidateConnection(); err != nil {
		return nil, err
	}
	if _, err := next.SecondarySources(); err != nil {
		return nil, err
	}

	if err := validateRemoteMutation(cur, next); err != nil {
		return nil, err
	}
	if err := d.validatePocketIDMutation(cur, next); err != nil {
		return nil, err
	}
	d.pinRestartOnly(cur, next)
	// Clock adjustments must not move revisions backwards within a daemon.
	next.RuntimeRevision = max(d.configRevision(cur)+1, time.Now().UnixMicro())
	var specs map[string]registry.Spec
	var previous []pluginwire.PluginDiagnostics
	if r := d.pluginRuntime.Load(); r != nil {
		specs = pluginSpecs(next, plugins)
		previous = r.Diagnostics()
	}
	var pluginsChanged bool
	// Plugin wait probes must select and validate against the same published config and runtime.
	workflowEventsMu.Lock()
	err = d.publishReloadConfig(next, specs, func() {
		// Linearize generation replacement with job claims and checkpoint commits.
		d.pluginJobs.mu.Lock()
		pluginsChanged = d.applyNotifications(next, specs)
		if pluginsChanged {
			d.pluginJobs.signal()
		}
		d.pluginJobs.mu.Unlock()
		d.pluginSubscriptions.Store(d.installedSubscriptions())
		d.applyEventConsumers(next)
		d.scriptPaths = scriptPaths(plugins)
		if specs != nil {
			plugins = nil
		}
	})
	if err != nil {
		workflowEventsMu.Unlock()
		return nil, err
	}
	d.mu.Lock()
	if !*cur.AutoPickUp && *next.AutoPickUp {
		for _, ts := range d.tickets {
			if ts.ticket.Status == ticket.StatusTodo {
				d.enqueueAutomatic(ts.ticket)
			}
		}
	}
	for _, ts := range d.tickets {
		d.warnUnmatchedNotifyLocked(next, ts.ticket)
	}
	d.queueCond.Broadcast()
	d.mu.Unlock()
	workflowEventsMu.Unlock()
	d.refreshConfigWatch(nil, true)
	d.wakeCompanion()
	d.automationChanged()
	d.signalSchedule()
	d.signalWorkflowWait()
	// The observer resolves project names and agents from the config.
	for _, source := range d.ListTicketSources() {
		if source.Available {
			d.requestSecondaryObservation(source.ID)
		}
	}

	d.log.Info("config reloaded",
		"agents", len(next.Agents),
		"stages", len(next.Stages),
		"pipelines", len(next.Pipelines))

	// The open dashboard holds its own copies of the resolved config — the
	// board's /api/config cache and the assistant pane's /api/assistant payload
	// — and nothing else would tell it either one went stale.
	if d.broker != nil {
		d.broker.Broadcast(web.TicketEvent{Type: "config_reloaded"})
	}
	if pluginsChanged {
		d.recordPluginReload(started, previous)
		d.pluginCatalogChanged()
	}
	return next, nil
}

// InitializePluginState serializes only the first rename with publication.
// A legacy call can finish after retirement, and a cancelled worker may still
// have a write pending. Neither may establish an incompatible on-disk version.
func (h *pluginHost) InitializePluginState(ctx context.Context, version int, commit func() error) error {
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if r := h.d.pluginRuntime.Load(); r != nil {
		active := 0 // Legacy scripts have no state_version.
		for _, plugin := range r.Interactive() {
			if plugin.Name == h.name {
				active = plugin.Descriptor.StateVersion
				break
			}
		}
		if active != version {
			return fmt.Errorf("plugin %q state version changed from %d to %d during reload", h.name, version, active)
		}
	}
	return commit()
}

func (d *Daemon) applyReloadConfig(next *config.Config) error {
	return d.publishReloadConfig(next, nil, nil)
}

// Keep the runtime snapshot and automation admission in step while validating
// the candidate. A rejected automation change must not retire any live bot IDs,
// and a retired ID must be rejected before we change any automation definitions.
func (d *Daemon) publishReloadConfig(next *config.Config, specs map[string]registry.Spec, installPlugins func()) (err error) {
	if err := d.reconcileBotProfiles(next, true); err != nil {
		return err
	}
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if installPlugins != nil {
		// Exclude record commits from the check through publication, but read
		// the snapshots before taking the scheduler lock.
		d.pluginRecords.publication.Lock()
		defer d.pluginRecords.publication.Unlock()
		if err := d.checkRecordSnapshots(specs); err != nil {
			return err
		}
	}
	// Ticket observers must use the same routes from reconciliation through publication.
	d.mu.Lock()
	defer d.mu.Unlock()
	if installPlugins != nil {
		// Check before any durable changes. InitializePluginState holds this
		// same lock for the rename that establishes a file's version.
		if err := configload.CheckPluginStates(d.reloadContext(), next.PluginsDir, specs); err != nil {
			return err
		}
		finish, prepareErr := d.prepareSubscriptionReload(specs)
		if prepareErr != nil {
			return fmt.Errorf("reconciling plugin subscriptions; repair storage and restart: %w", prepareErr)
		}
		if finish != nil {
			defer func() { err = errors.Join(err, finish(err == nil)) }()
		}
	}
	if d.automationStore != nil && d.automationErr == nil {
		if err := d.reconcileAutomationConfigLocked(next); err != nil {
			if !errors.Is(err, automation.ErrUnavailable) {
				return err
			}
			d.automationErr = err
			d.automationEventRoutes.Store(nil)
			d.log.Error("automations unavailable", "err", err)
		}
	}
	if err := d.reconcileBotProfiles(next, false); errors.Is(err, bot.ErrNotDurable) {
		// The replacement is visible. Publish the matching config instead of
		// leaving live profiles paired with a registry that has retired them.
		d.log.Warn("bot profiles applied but durability could not be confirmed", "err", err)
	} else if err != nil {
		if d.automationStore != nil && d.automationErr == nil {
			// The automation store may already contain the candidate. Do not
			// dispatch it against the previous config if the bot write failed.
			d.automationErr = errors.Join(automation.ErrUnavailable, err)
			d.automationEventRoutes.Store(nil)
			d.log.Error("automations unavailable after failed bot profile save", "err", err)
		}
		return err
	}
	cur := d.config()
	d.resizePoolsLocked(next.MaxConcurrentAgents, next.MaxConcurrentEpicSupervisors)
	if installPlugins != nil {
		installPlugins()
	}
	d.pluginViews.publication.Lock()
	d.cfg.Store(next)
	d.pluginViews.publication.Unlock()
	d.retirePluginTools()
	for _, ts := range d.tickets {
		t := ts.ticket
		d.warnWorkflowMismatch(t, app.WorkflowAssignmentMismatch(cur, t), app.WorkflowAssignmentMismatch(next, t))
	}
	return nil
}

func (d *Daemon) recordPluginReload(started time.Time, previous []pluginwire.PluginDiagnostics) {
	old := make(map[string]pluginwire.PluginDiagnostics, len(previous))
	for _, p := range previous {
		old[p.Name] = p
	}
	for _, p := range d.pluginRuntime.Load().Diagnostics() {
		if old[p.Name].InstallID != p.InstallID {
			d.pluginHistory.Reload(started, p.Name, p.InstallID, p.Version, pluginwire.Applied)
		}
		delete(old, p.Name)
	}
	for _, p := range old {
		d.pluginHistory.Reload(started, p.Name, p.InstallID, p.Version, pluginwire.Removed)
	}
}

func (d *Daemon) pluginReloadFailed(started time.Time, err error) {
	r := d.pluginRuntime.Load()
	if r == nil {
		return
	}
	var changed bool
	var name string
	if failure, ok := errors.AsType[*catalog.ScriptError](err); ok {
		name = failure.Name
		changed = r.ReloadFailed(name, failure.Path, err)
	} else if candidate, ok := errors.AsType[*config.PluginCandidateError](err); ok {
		name = candidate.Name
		changed = r.CandidateValidationFailed(name, candidate.Path, err)
	} else {
		changed = r.ReloadFailed("", "", err)
	}
	var installID, version string
	if name != "" {
		for _, p := range r.Diagnostics() {
			if p.Name == name {
				installID, version = p.InstallID, p.Version
				break
			}
		}
	}
	d.pluginHistory.Reload(started, name, installID, version, pluginwire.Failed)
	if changed {
		d.pluginCatalogChanged()
	}
}

func (d *Daemon) pluginCatalogChanged() {
	d.pluginViews.invalidate()
	if d.broker != nil {
		d.broker.Broadcast(web.TicketEvent{Type: "plugins_updated"})
	}
}

// pinRestartOnly copies the settings a live reload cannot apply from the
// running config into next, and warns once per field whose on-disk value
// differs. These are the values the daemon freezes at construction or in Run:
// the worktree manager root, the instance name used for ticket claims, the tmux
// session holding every running agent's window, the web listener, the metric
// exporter, and the directories used by the watcher, initial scan, and plugins.
// Config saves and reloads resolve relative plugin paths against the running
// plugins_dir. The log directory is pinned for a different reason: nothing
// freezes it, but `kontora logs` reads it live, so a
// change would strand every existing log file. Applying half of one of these
// settings, writing new tickets to a directory nothing watches for example, is
// worse than ignoring it.
func (d *Daemon) pinRestartOnly(cur, next *config.Config) {
	warn := func(field string, running, onDisk any) {
		d.log.Warn("config field needs a daemon restart, keeping the running value",
			"field", field, "running", running, "on_disk", onDisk)
	}
	warnRedacted := func(field string) {
		d.log.Warn("config field needs a daemon restart, keeping the running value", "field", field)
	}

	if next.TicketsDir != d.configuredTicketsDir {
		warn("tickets_dir", cur.TicketsDir, next.TicketsDir)
	}
	next.SetEffectiveTicketsDir(cur.TicketsDir)
	if !slices.Equal(next.SecondaryTicketsDirs, cur.SecondaryTicketsDirs) {
		warn("secondary_tickets_dirs", cur.SecondaryTicketsDirs, next.SecondaryTicketsDirs)
	}
	next.SecondaryTicketsDirs = slices.Clone(cur.SecondaryTicketsDirs)
	if next.WorktreesDir != cur.WorktreesDir {
		warn("worktrees_dir", cur.WorktreesDir, next.WorktreesDir)
		next.WorktreesDir = cur.WorktreesDir
	}
	if next.LogsDir != cur.LogsDir {
		warn("logs_dir", cur.LogsDir, next.LogsDir)
		next.LogsDir = cur.LogsDir
	}
	// A change would strand every attached file, like logs_dir.
	if next.AttachmentsDir != cur.AttachmentsDir {
		warn("attachments_dir", cur.AttachmentsDir, next.AttachmentsDir)
		next.AttachmentsDir = cur.AttachmentsDir
	}
	if next.PluginsDir != cur.PluginsDir {
		warn("plugins_dir", cur.PluginsDir, next.PluginsDir)
		next.PluginsDir = cur.PluginsDir
	}
	if next.InstanceName != cur.InstanceName {
		warn("instance_name", cur.InstanceName, next.InstanceName)
		next.InstanceName = cur.InstanceName
	}
	if next.TmuxSession != cur.TmuxSession {
		warn("tmux_session", cur.TmuxSession, next.TmuxSession)
		next.TmuxSession = cur.TmuxSession
	}
	if next.Plannotator.ReviewsDir != cur.Plannotator.ReviewsDir {
		warn("plannotator.reviews_dir", cur.Plannotator.ReviewsDir, next.Plannotator.ReviewsDir)
		next.Plannotator.ReviewsDir = cur.Plannotator.ReviewsDir
	}

	// One warning per differing restart-only web field, so "port changed" doesn't read as
	// "the whole web block changed". The token value is never logged.
	if !reflect.DeepEqual(next.Web.Enabled, cur.Web.Enabled) {
		warn("web.enabled", derefBool(cur.Web.Enabled), derefBool(next.Web.Enabled))
	}
	if next.Web.Host != cur.Web.Host {
		warn("web.host", cur.Web.Host, next.Web.Host)
	}
	if !slices.Equal(next.Web.ListenHosts, cur.Web.ListenHosts) {
		warn("web.listen_hosts", cur.Web.ListenHosts, next.Web.ListenHosts)
	}
	if next.Web.Port != cur.Web.Port {
		warn("web.port", cur.Web.Port, next.Web.Port)
	}
	if d.webTokenOverride == "" && next.Web.Token != cur.Web.Token {
		warnRedacted("web.token")
	}
	if !slices.Equal(next.Web.AllowedHosts, cur.Web.AllowedHosts) {
		warn("web.allowed_hosts", cur.Web.AllowedHosts, next.Web.AllowedHosts)
	}
	if next.Web.BBOrigin != cur.Web.BBOrigin {
		warn("web.bb_origin", cur.Web.BBOrigin, next.Web.BBOrigin)
	}
	if next.Web.TrustLoopback != cur.Web.TrustLoopback {
		warn("web.trust_loopback", cur.Web.TrustLoopback, next.Web.TrustLoopback)
	}
	theme := next.Web.Theme
	next.Web = cur.Web
	next.Web.Theme = theme

	// The meter provider and its exporter are built once in Run, so every
	// metrics field is frozen with them. Header values can carry an API token,
	// so only the fact that the map changed is logged.
	if !reflect.DeepEqual(next.Metrics.Enabled, cur.Metrics.Enabled) {
		warn("metrics.enabled", derefBool(cur.Metrics.Enabled), derefBool(next.Metrics.Enabled))
	}
	if next.Metrics.Endpoint != cur.Metrics.Endpoint {
		warn("metrics.endpoint", cur.Metrics.Endpoint, next.Metrics.Endpoint)
	}
	if !maps.Equal(next.Metrics.Headers, cur.Metrics.Headers) {
		warnRedacted("metrics.headers")
	}
	if next.Metrics.Interval != cur.Metrics.Interval {
		warn("metrics.interval", cur.Metrics.Interval, next.Metrics.Interval)
	}
	if next.Metrics.Insecure != cur.Metrics.Insecure {
		warn("metrics.insecure", cur.Metrics.Insecure, next.Metrics.Insecure)
	}
	next.Metrics = cur.Metrics
}

func derefBool(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}

// Follow symlinks before processing '..' so the watch resolves the same path as an open.
func configWatchPaths(path string) []string {
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return nil
		}
		path = wd + "/" + path
	}
	var paths []string
	dir := "/"
	parts := strings.Split(path, "/")
	links := 0
	for len(parts) != 0 {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		entry := filepath.Join(dir, part)
		info, err := os.Lstat(entry)
		switch {
		case err != nil:
			return append(paths, entry)
		case info.Mode()&os.ModeSymlink != 0:
			paths = append(paths, entry)
			links++
			target, err := os.Readlink(entry)
			if err != nil || links > 255 {
				return paths
			}
			if filepath.IsAbs(target) {
				dir = "/"
			}
			parts = append(strings.Split(target, "/"), parts...)
		case !info.IsDir() || len(parts) == 0:
			return append(paths, entry)
		default:
			dir = entry
		}
	}
	return append(paths, dir)
}

// reloadAndLog reloads the config and reports a failure. Used by the triggers
// that have no caller to return the error to.
func (d *Daemon) reloadAndLog() {
	if err := d.reloadConfig(); err != nil {
		d.log.Error("config reload failed, keeping the running config", "err", err)
	}
}

// Config mutation endpoints call reloadConfig directly.
func (d *Daemon) startReloadTriggers(ctx context.Context, wg *sync.WaitGroup, hup <-chan os.Signal, startupScripts []scriptSnapshot) {
	// SIGHUP reloads the config. SIGINT/SIGTERM stay with the caller's context.
	wg.Go(func() {
		for {
			select {
			case <-hup:
				d.reloadAndLog()
			case <-ctx.Done():
				return
			}
		}
	})
	d.runConfigWatcher(ctx, wg, startupScripts)
}

type configWatcher struct {
	watcher *watcher.Watcher
	filter  atomic.Pointer[configWatchPlan]
	dirs    map[string]os.FileInfo
	sources []string
	plan    configWatchPlan
}

func (d *Daemon) openConfigWatcher() func() {
	if d.configPath == "" {
		return func() {}
	}
	watch := &configWatcher{}
	match := func(path string) bool {
		plan := watch.filter.Load()
		path = configWatchPathKey(path)
		return plan != nil && (plan.paths[path] || plan.packageDirs[filepath.Dir(path)])
	}
	w, err := watcher.NewBatch(d.debounce, match)
	if err != nil {
		d.log.Warn("config watcher failed to start, continuing without it", "err", err)
		return func() {}
	}
	watch.watcher = w
	d.reloadMu.Lock()
	d.configWatch = watch
	d.refreshConfigWatch(nil, false)
	dirs := w.Dirs()
	slices.Sort(dirs)
	d.log.Info("watching directories for config and plugin reloads", "dirs", dirs)
	d.reloadMu.Unlock()
	return func() {
		d.reloadMu.Lock()
		d.configWatch = nil
		d.reloadMu.Unlock()
		_ = w.Close()
	}
}

func (d *Daemon) runConfigWatcher(ctx context.Context, wg *sync.WaitGroup, startupScripts []scriptSnapshot) {
	watch := d.configWatch
	if watch == nil {
		return
	}
	w := watch.watcher
	wg.Go(func() {
		// Confirm the scripts read before startup still match after attaching the watches.
		for _, script := range startupScripts {
			if ctx.Err() == nil && script.changed(ctx) {
				w.Signal()
				break
			}
		}
		// kqueue may miss a symlink replaced under the same name: it watches the target.
		topology := time.NewTicker(time.Second)
		defer topology.Stop()
		for {
			select {
			case <-w.Events():
				d.reloadAndLog()
			case <-topology.C:
				d.reloadMu.Lock()
				next := planConfigWatch(watch.sources)
				moved := !watch.plan.same(next)
				if d.installConfigWatchPlan(watch, next) || moved {
					w.Signal()
				}
				d.reloadMu.Unlock()
			case err := <-w.Errors():
				d.log.Error("config watcher error", "err", err)
			case <-ctx.Done():
				return
			}
		}
	})
}

type configWatchPlan struct {
	paths       map[string]bool
	packageDirs map[string]bool
	targets     map[string]string
	dirs        map[string]os.FileInfo
}

func configWatchPathKey(path string) string {
	// On case-insensitive macOS volumes, fsnotify reports the directory entry spelling.
	if runtime.GOOS == "darwin" {
		return strings.ToLower(path)
	}
	return path
}

func planConfigWatch(sources []string) configWatchPlan {
	plan := configWatchPlan{
		paths: make(map[string]bool), packageDirs: make(map[string]bool),
		targets: make(map[string]string), dirs: make(map[string]os.FileInfo),
	}
	for i, source := range sources {
		paths := configWatchPaths(source)
		if len(paths) == 0 {
			continue
		}
		for _, path := range paths {
			plan.paths[configWatchPathKey(path)] = true
		}
		target := paths[len(paths)-1]
		plan.targets[source] = target
		if i > 0 && !plan.packageDirs[configWatchPathKey(target)] {
			if info, err := os.Lstat(source); err == nil && info.IsDir() {
				plan.addPackage(target, info)
			}
		}
		dir := filepath.Dir(target)
		plan.paths[configWatchPathKey(dir)] = true // The watched directory itself can move or disappear.
		if _, ok := plan.dirs[dir]; !ok {
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				plan.dirs[dir] = info
			}
		}
	}
	return plan
}

// Watch directories even when a missing or invalid module prevents the package from loading.
func (p configWatchPlan) addPackage(root string, info os.FileInfo) {
	for path, dir := range watcher.PackageDirs(root, info) {
		p.dirs[path] = dir
		p.packageDirs[configWatchPathKey(path)] = true
	}
}

func (p configWatchPlan) same(next configWatchPlan) bool {
	return maps.Equal(p.targets, next.targets) && maps.Equal(p.paths, next.paths) && maps.Equal(p.packageDirs, next.packageDirs) && maps.EqualFunc(p.dirs, next.dirs, os.SameFile)
}

func (p configWatchPlan) retainedMoved(next configWatchPlan) bool {
	for source, old := range p.targets {
		target, retained := next.targets[source]
		if !retained {
			continue
		}
		dir := filepath.Dir(target)
		if target != old || !sameWatchDir(p.dirs[dir], next.dirs[dir]) {
			return true
		}
	}
	// A package directory can be replaced without moving its parent or changing its name.
	for dir, info := range p.dirs {
		if next.packageDirs[configWatchPathKey(dir)] && !sameWatchDir(info, next.dirs[dir]) {
			return true
		}
	}
	return false
}

func sameWatchDir(a, b os.FileInfo) bool { return a == nil && b == nil || os.SameFile(a, b) }

// Called with reloadMu held. Retry if a source moved after the reload started reading.
func (d *Daemon) refreshConfigWatch(attempted []string, duringLoad bool) {
	watch := d.configWatch
	if watch == nil {
		return
	}
	watch.sources = slices.Concat([]string{d.configPath}, d.scriptPaths, attempted)
	plan := planConfigWatch(watch.sources)
	moved := duringLoad && watch.plan.retainedMoved(plan)
	restored := d.installConfigWatchPlan(watch, plan)
	if moved || duringLoad && restored {
		watch.watcher.Signal()
	}
}

func (d *Daemon) installConfigWatchPlan(watch *configWatcher, plan configWatchPlan) bool {
	watch.plan = plan
	watch.filter.Store(&plan)

	registered := make(map[string]os.FileInfo)
	for _, dir := range watch.watcher.Dirs() {
		if old, next := watch.dirs[dir], plan.dirs[dir]; old != nil && next != nil && os.SameFile(old, next) {
			registered[dir] = next
		} else if err := watch.watcher.Remove(dir); err != nil {
			d.log.Warn("stopping config watch", "dir", dir, "err", err)
		}
	}
	restored := false
	for dir, info := range plan.dirs {
		if registered[dir] != nil {
			continue
		}
		prior, known := watch.dirs[dir]
		if err := watch.watcher.Add(dir); err != nil {
			if !known || prior != nil {
				d.log.Warn("watching config directory", "dir", dir, "err", err)
			}
			// Some backends can register the directory and then fail while adding its children.
			_ = watch.watcher.Remove(dir)
			registered[dir] = nil
			continue
		}
		registered[dir] = info
		restored = restored || known
	}
	watch.dirs = registered
	return restored
}
