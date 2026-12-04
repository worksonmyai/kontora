package daemon

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/ticket"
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
	// Serializes reloads from the different triggers: SIGHUP, the config file
	// watcher, and the config mutation endpoints.
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()

	if d.configPath == "" {
		return nil, errNoConfigPath
	}

	next, err := d.configLoader().Load(d.configPath)
	if err != nil {
		return nil, err
	}
	// Same order as startup: the file, then the environment, then the
	// command-line overrides. The environment runs before the restart-only pin
	// below, so the pin still compares like with like.
	next.ApplyEnvOverrides()
	next.ApplyServerEnvOverrides()
	if d.configOverride != nil {
		d.configOverride(next)
	}
	if _, err := next.SecondarySources(); err != nil {
		return nil, err
	}

	cur := d.config()
	pinRestartOnly(cur, next, d.configuredTicketsDir, d.log)
	// Clock adjustments must not move revisions backwards within a daemon.
	next.RuntimeRevision = max(d.configRevision(cur)+1, time.Now().UnixMicro())
	if err := d.publishAutomationConfig(next); err != nil {
		return nil, err
	}
	d.applyNotifications(next)
	d.mu.Lock()
	d.resizePoolsLocked(next.MaxConcurrentAgents, next.MaxConcurrentEpicSupervisors)
	d.cfg.Store(next)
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
	d.wakeCompanion()
	d.automationChanged()
	d.signalWorkflowWait()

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
	return next, nil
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
func pinRestartOnly(cur, next *config.Config, configuredTicketsDir string, log *slog.Logger) {
	warn := func(field string, running, onDisk any) {
		log.Warn("config field needs a daemon restart, keeping the running value",
			"field", field, "running", running, "on_disk", onDisk)
	}
	warnRedacted := func(field string) {
		log.Warn("config field needs a daemon restart, keeping the running value", "field", field)
	}

	if next.TicketsDir != configuredTicketsDir {
		warn("tickets_dir", cur.TicketsDir, next.TicketsDir)
	}
	next.TicketsDir = cur.TicketsDir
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
	if next.Web.Port != cur.Web.Port {
		warn("web.port", cur.Web.Port, next.Web.Port)
	}
	if next.Web.Token != cur.Web.Token {
		warnRedacted("web.token")
	}
	if !slices.Equal(next.Web.AllowedHosts, cur.Web.AllowedHosts) {
		warn("web.allowed_hosts", cur.Web.AllowedHosts, next.Web.AllowedHosts)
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

// configWatchDirs returns the directories to watch for changes to configPath.
// That is the config file's own directory, plus the directory holding the
// symlink target when configPath is a symlink pointing elsewhere. The second
// entry is what makes an edit through a dotfiles symlink reload on Linux,
// where inotify watches the directory itself and never sees a write to a
// target in another directory.
func configWatchDirs(configPath string) (dirs []string, paths []string) {
	if configPath == "" {
		return nil, nil
	}
	abs, err := filepath.Abs(configPath)
	if err != nil {
		abs = configPath
	}
	dirs = make([]string, 0, 2)
	dirs = append(dirs, filepath.Dir(abs))
	paths = make([]string, 0, 2)
	paths = append(paths, abs)

	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil || resolved == abs {
		return dirs, paths
	}
	paths = append(paths, resolved)

	// Only add the target's directory when it is a genuinely different
	// directory. Comparing resolved forms keeps a symlinked *parent* (a temp
	// dir on macOS, say) from producing two watchers on the same directory.
	targetDir := filepath.Dir(resolved)
	configDir, err := filepath.EvalSymlinks(dirs[0])
	if err != nil {
		configDir = dirs[0]
	}
	if targetDir != configDir {
		dirs = append(dirs, targetDir)
	}
	return dirs, paths
}

// reloadAndLog reloads the config and reports a failure. Used by the triggers
// that have no caller to return the error to.
func (d *Daemon) reloadAndLog() {
	if err := d.reloadConfig(); err != nil {
		d.log.Error("config reload failed, keeping the running config", "err", err)
	}
}

// startReloadTriggers starts the two reload triggers the daemon owns: the
// SIGHUP consumer, and one watcher per directory holding the config file.
// Config mutation endpoints call reloadConfig directly.
// Run registers hup before anything that can fail, and passes it in here. The
// returned function closes the watchers.
func (d *Daemon) startReloadTriggers(ctx context.Context, wg *sync.WaitGroup, hup <-chan os.Signal) func() {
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
	return d.startConfigWatchers(ctx, wg)
}

// startConfigWatchers watches the config file (and its symlink target) for
// changes and reloads on every matching event, whatever the op: an editor
// writing in place and an atomic rename both mean "the file changed". It
// returns a function that closes the watchers.
func (d *Daemon) startConfigWatchers(ctx context.Context, wg *sync.WaitGroup) func() {
	dirs, paths := configWatchDirs(d.configPath)
	if len(dirs) == 0 {
		return func() {}
	}

	filter := watcher.PathSet(paths...)
	var watchers []*watcher.Watcher
	for _, dir := range dirs {
		w, err := watcher.New(dir, d.debounce, filter)
		if err != nil {
			d.log.Warn("config watcher failed to start, continuing without it", "dir", dir, "err", err)
			continue
		}
		watchers = append(watchers, w)
		wg.Go(func() {
			for {
				select {
				case _, ok := <-w.Events():
					if !ok {
						return
					}
					d.reloadAndLog()
				case err, ok := <-w.Errors():
					if !ok {
						return
					}
					d.log.Error("config watcher error", "err", err)
				case <-ctx.Done():
					return
				}
			}
		})
	}
	if len(watchers) > 0 {
		d.log.Info("watching config for changes", "paths", paths)
	}

	return func() {
		for _, w := range watchers {
			_ = w.Close()
		}
	}
}
