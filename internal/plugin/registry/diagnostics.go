package registry

import (
	"maps"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func (s Spec) effectiveGrants() []string {
	var grants []string
	for _, grant := range s.Grants {
		if slices.Contains(s.Descriptor.Permissions, grant) {
			grants = append(grants, grant)
		}
	}
	return grants
}

// Keep a small, independent activity log. Never copy text from the plugin's
// own log, its settings or errors: even a message without fields can be a secret.
const recentLogLimit = 32

func (c *counters) log(message string) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	if len(c.logs) == recentLogLimit {
		c.logs = slices.Delete(c.logs, 0, 1)
	}
	c.logs = append(c.logs, pluginwire.DiagnosticLog{At: time.Now().UTC(), Message: message})
}

// Diagnostics reads permissions and identity from the same applied generation.
// As with List, counters survive a replacement but not a removal.
func (r *Registry) Diagnostics() []pluginwire.PluginDiagnostics {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := make([]pluginwire.PluginDiagnostics, 0, len(r.entries))
	for _, name := range slices.Sorted(maps.Keys(r.entries)) {
		e := r.entries[name]
		c := e.counts
		row := pluginwire.PluginDiagnostics{
			Name: name, Status: "loaded", DeclaredName: pluginwire.DiagnosticID(e.identity.Name),
			Version: pluginwire.DiagnosticID(e.identity.Version), APIVersion: e.identity.APIVersion,
			InstallID: e.identity.InstallID, SourceSHA256: e.identity.SourceSHA256,
			Permissions: slices.Clone(e.Descriptor.Permissions), Grants: e.effectiveGrants(),
			Calls: c.calls.Load(), Errors: c.errors.Load(), Timeouts: c.timeouts.Load(),
			WorkerResets: c.workerResets.Load(), Retries: c.retries.Load(),
			UncertainCommands: c.uncertainCommands.Load(), ViewFailures: c.viewFailures.Load(),
		}
		status := Status{Name: name}
		status.SetTypes(e.Descriptor)
		row.Events = status.Events
		for _, sub := range status.Subscriptions {
			row.Subscriptions = append(row.Subscriptions, pluginwire.DiagnosticSubscription(sub))
		}
		if !e.Providers.Empty() {
			row.Providers = make(map[string]pluginwire.ProviderDiagnostic)
			for key, h := range e.Providers.HTTP {
				row.Providers["provider.http:"+key] = pluginwire.ProviderDiagnostic{Methods: slices.Clone(h.Methods), Authenticated: h.Credential != ""}
			}
			for key, profile := range e.Providers.Exec {
				row.Providers["provider.exec:"+key] = pluginwire.ProviderDiagnostic{ArgumentForms: len(profile.Args)}
			}
		}
		if failure := r.failures[name].ReloadError; failure != nil {
			row.Status = "error"
			row.ReloadErrorScope = failure.Scope
		}
		c.logMu.Lock()
		row.Logs = slices.Clone(c.logs)
		c.logMu.Unlock()
		rows = append(rows, row)
	}
	return rows
}

func (r *Registry) pluginCounters(name string) *counters {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.entries[name]; e != nil {
		return e.counts
	}
	return nil
}

func (r *Registry) RecordDeliveryAttempt(name string, age time.Duration, attempt int) {
	r.metrics.PluginDeliveryAttempt(r.ctx, name, age, attempt > 1)
	if attempt > 1 {
		if c := r.pluginCounters(name); c != nil {
			c.retries.Add(1)
			c.log("retrying durable delivery")
		}
	}
}

func (r *Registry) RecordCommandUncertain(command string) {
	name, _ := splitPluginType(command)
	r.metrics.PluginCommandUncertain(r.ctx, name)
	if c := r.pluginCounters(name); c != nil {
		c.uncertainCommands.Add(1)
		c.log("command outcome uncertain")
	}
}

func (r *Registry) RecordViewFailure(name string) {
	r.metrics.PluginViewFailure(r.ctx, name)
	if c := r.pluginCounters(name); c != nil {
		c.viewFailures.Add(1)
		c.log("view projection failed")
	}
}
