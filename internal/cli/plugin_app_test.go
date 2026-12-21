package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
)

const appTestManifest = `version: 1
templates:
  draft: {name: Release, title: Prepare, pipeline: ship}
pipelines:
  ship:
    version: 2
    entry: ready
    nodes:
      - {id: ready, type: wait, mode: self/readiness, timeout: 1h}
      - {id: inspect, type: agent, stage: review, bindings: {explain: {node: ready, port: pass}}}
      - {id: check, type: check, command: 'echo reviewed', timeout: 1m}
      - {id: report, type: action, mode: self/report}
      - {id: finish, type: end, status: done}
    edges:
      - {from: {node: ready, port: pass}, to: inspect}
      - {from: {node: ready, port: timeout}, to: finish}
      - {from: {node: inspect, port: complete}, to: check}
      - {from: {node: check, port: pass}, to: report}
      - {from: {node: report, port: done}, to: finish}
stages:
  review: {prompt_file: prompts/review.md, plugin_tools: {explain: self/explain}}
automations:
  daily:
    name: Daily
    enabled: true
    prompt: Check daily
    on: [{event: ticket_created}]
`

const appPrompt = "Inspect {{ file \"not-a-real-file\" }}\nBe careful.\n"

func appFixture(t *testing.T, manifest string) (PluginMaintenance, PluginAppOptions, []byte, string) {
	t.Helper()
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	require.NoError(t, os.MkdirAll(filepath.Join(source, "prompts"), 0700))
	for name, text := range map[string]string{
		"plugin.lua": `local function unused() error('must not run') end
local contract = {version=1,fields={{name='commit',type='string',required=true}}}
return require('kontora').plugin{name='demo',api_version=2,permissions={'tickets.read'},
  required_features={'workflow_bindings','plugin_tools'},
  waits={{mode='readiness',ports={'pass'},default_poll='1m',produces={pass=contract},probe=unused}},
  tools={{id='explain',label='Explain',description='Review checks',snapshot=contract,run=unused}},
  actions={{name='report',ports={'done'},run=unused}}}`,
		"app.yaml": manifest, "prompts/review.md": appPrompt,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(source, name), []byte(text), 0600))
	}
	archive, store := filepath.Join(dir, "package.tar"), filepath.Join(dir, "plugins")
	digest, err := packagefs.Pack(source, archive)
	require.NoError(t, err)
	rel, err := packagefs.Install(archive, digest, store)
	require.NoError(t, err)
	path := filepath.Join(dir, "config.yaml")
	before := fmt.Appendf(nil, `# Configuration
plugins_dir: %q
plugins:
  release: {package: %s} # pinned
projects: {repo: {path: %q}}
agents: {reviewer: {binary: pi}}
environment: {SECRET: "private-value"} # preserve exactly
stages:
  existing: {prompt: 'existing text'} # retain
`, store, rel, dir)
	require.NoError(t, os.WriteFile(path, before, 0600))
	return PluginMaintenance{Configs: []string{path}}, PluginAppOptions{Instance: "release", Prefix: "rc", Project: "repo", Agent: "reviewer"}, before, filepath.Join(store, rel)
}

func appReview(t *testing.T, m PluginMaintenance, opts PluginAppOptions) (string, string) {
	t.Helper()
	preview, err := m.App(opts)
	require.NoError(t, err)
	_, digest, ok := strings.Cut(preview, "Preview digest: ")
	require.True(t, ok)
	require.Len(t, digest, 64)
	return preview, digest
}

func TestPluginAppReviewedAdditions(t *testing.T) {
	m, opts, before, _ := appFixture(t, appTestManifest)
	path := m.Configs[0]
	preview, digest := appReview(t, m, opts)
	for _, want := range []string{"rc-review", "rc-ship", "rc-draft", "release/report", "echo reviewed", "Existing tickets", "tickets.read", "not-a-real-file", "Be careful.", "reviewer", "repo"} {
		require.Contains(t, preview, want)
	}
	for _, secret := range []string{"private-value", "existing text", "Check daily", "rc-daily"} {
		require.NotContains(t, preview, secret)
	}
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, got)
	m.Apply, opts.Digest = true, digest
	message, err := m.App(opts)
	require.NoError(t, err)
	backups, err := filepath.Glob(path + ".backup-*")
	require.NoError(t, err)
	require.Len(t, backups, 1)
	require.Contains(t, message, backups[0])
	saved, err := os.ReadFile(backups[0])
	require.NoError(t, err)
	require.Equal(t, before, saved)
	for _, file := range []string{path, backups[0]} {
		info, err := os.Stat(file)
		require.NoError(t, err)
		require.Zero(t, info.Mode().Perm()&0077)
	}
	got, err = os.ReadFile(path)
	require.NoError(t, err)
	for line := range strings.SplitSeq(string(before), "\n") {
		require.Contains(t, string(got), line+"\n")
	}
	cfg, err := configload.Load(path)
	require.NoError(t, err)
	require.Equal(t, []string{"repo"}, cfg.Templates["rc-draft"].Projects)
	require.Equal(t, "rc-ship", cfg.Templates["rc-draft"].Pipeline)
	node := cfg.Pipelines["rc-ship"].Graph.Nodes[1]
	require.Equal(t, "reviewer", node.Agent)
	require.Equal(t, "rc-review", node.Stage)
	require.Equal(t, appPrompt, cfg.Stages[node.Stage].Prompt)
	require.Empty(t, cfg.Automations)
	require.Empty(t, cfg.Plugins["release"].Grants)
	inv, err := InstalledPlugins("", m.Configs)
	require.NoError(t, err)
	require.Empty(t, inv.Gaps)
	require.Equal(t, []string{"pipelines.rc-ship.ready: release/readiness", "pipelines.rc-ship.report: release/report", "stages.rc-review.plugin_tools.explain: release/explain"}, inv.Instances[0].Consumers)
	_, err = m.App(opts)
	require.ErrorContains(t, err, "already exists")
}

func TestPluginAppAutomationOptIn(t *testing.T) {
	m, opts, _, _ := appFixture(t, appTestManifest)
	opts.Automations = true
	preview, digest := appReview(t, m, opts)
	require.Contains(t, preview, "Manual and plugin starts remain possible")
	require.Contains(t, preview, "enabled: false")
	m.Apply, opts.Digest = true, digest
	_, err := m.App(opts)
	require.NoError(t, err)
	cfg, err := configload.Load(m.Configs[0])
	require.NoError(t, err)
	a := cfg.Automations["rc-daily"]
	require.False(t, a.Enabled)
	require.Equal(t, "reviewer", a.Agent)
	require.Equal(t, cfg.Projects["repo"].Path, a.Path)
	require.Equal(t, "repo", a.On[0].Project)
}

func TestPluginAppReviewDrift(t *testing.T) {
	m, opts, before, archive := appFixture(t, appTestManifest)
	path := m.Configs[0]
	_, digest := appReview(t, m, opts)
	m.Apply, opts.Digest = true, digest
	require.NoError(t, withDaemonLock(config.DaemonLockPathForConfig(path), func(active bool) error {
		require.False(t, active)
		_, err := m.App(opts)
		require.ErrorContains(t, err, "stop daemon")
		return nil
	}))
	for _, change := range []func(*PluginAppOptions){
		func(o *PluginAppOptions) { o.Automations = true },
		func(o *PluginAppOptions) { o.Prefix = "alternate" },
		func(o *PluginAppOptions) { o.Digest = "" },
	} {
		updated := opts
		change(&updated)
		_, err := m.App(updated)
		require.Error(t, err)
	}
	edited := append(bytes.Clone(before), []byte("# edited\n")...)
	require.NoError(t, os.WriteFile(path, edited, 0600))
	_, err := m.App(opts)
	require.ErrorContains(t, err, "digest mismatch")
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, edited, got)
	require.NoError(t, os.WriteFile(path, before, 0600))
	require.NoError(t, os.Chmod(archive, 0600))
	require.NoError(t, os.WriteFile(archive, []byte("changed"), 0600))
	_, err = m.App(opts)
	require.Error(t, err)
	got, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, got)
	backups, err := filepath.Glob(path + ".backup-*")
	require.NoError(t, err)
	require.Empty(t, backups)
}

func TestPluginAppRejectsUnreviewableManifest(t *testing.T) {
	opts := PluginAppOptions{Instance: "demo", Prefix: "rc", Project: "repo", Agent: "operator", Automations: true}
	base := "version: 1\nstages: {review: {prompt: hello}}\n"
	for name, text := range map[string]string{
		"version":            "version: 2\nstages: {review: {prompt: hello}}\n",
		"missing selection":  "version: 1\n",
		"duplicate":          base + "stages: {}\n",
		"document":           base + "---\nplugins: {}\n",
		"alias":              base + "pipelines: &p {}\n",
		"merge":              base + "<<: {plugins: {}}\n",
		"tag":                base + "templates: !!null {}\n",
		"grants":             base + "plugins: {demo: {grants: [jobs.run]}}\n",
		"hooks":              base + "hooks: {}\n",
		"providers":          base + "providers: {}\n",
		"defaults":           base + "default_pipeline: other\n",
		"traversal":          strings.Replace(base, "prompt: hello", "prompt_file: prompts/../other.md", 1),
		"missing":            strings.Replace(base, "prompt: hello", "prompt_file: prompts/missing.md", 1),
		"double prompt":      strings.Replace(base, "prompt: hello", "prompt: hello, prompt_file: prompts/review.md", 1),
		"parse":              strings.Replace(base, "prompt: hello", `prompt: '{{ invalidFunction }}'`, 1),
		"external tool":      strings.Replace(base, "prompt: hello", "prompt: hello, plugin_tools: {read: other/read}", 1),
		"external pipeline":  strings.Replace(appTestManifest, "pipeline: ship", "pipeline: existing", 1),
		"external stage":     strings.Replace(appTestManifest, "stage: review", "stage: existing", 1),
		"external action":    strings.Replace(appTestManifest, "self/report", "other/report", 1),
		"legacy pipeline":    base + "pipelines: {ship: [{stage: review}]}\n",
		"project":            strings.Replace(appTestManifest, "pipeline: ship", "pipeline: ship, projects: [other]", 1),
		"agent":              strings.Replace(appTestManifest, "stage: review", "stage: review, agent: other", 1),
		"bot":                strings.Replace(appTestManifest, "enabled: true", "bot_id: existing", 1),
		"automation path":    strings.Replace(appTestManifest, "enabled: true", "path: /tmp", 1),
		"automation project": strings.Replace(appTestManifest, "event: ticket_created", "event: ticket_created, project: other", 1),
	} {
		t.Run(name, func(t *testing.T) {
			snapshot := packagefs.Snapshot{Files: map[string][]byte{"app.yaml": []byte(text), "prompts/review.md": []byte(appPrompt)}}
			_, err := opts.contributions(snapshot, &config.Config{})
			require.Error(t, err)
		})
	}
}

func TestPluginAppRequiresConfiguredArchiveAndValidCandidate(t *testing.T) {
	m, opts, before, archive := appFixture(t, strings.Replace(appTestManifest, "self/report", "self/missing", 1))
	_, err := m.App(opts)
	require.ErrorContains(t, err, "invalid app configuration")
	for _, change := range []func(*PluginAppOptions){
		func(o *PluginAppOptions) { o.Instance = "absent" },
		func(o *PluginAppOptions) { o.Project = "absent" },
		func(o *PluginAppOptions) { o.Agent = "absent" },
		func(o *PluginAppOptions) { o.Prefix = "../" },
	} {
		o := opts
		change(&o)
		_, err := m.App(o)
		require.Error(t, err)
	}
	path := m.Configs[0]
	development := bytes.Replace(before, []byte("packages/"+filepath.Base(archive)), []byte(filepath.Join(filepath.Dir(path), "source")), 1)
	require.NoError(t, os.WriteFile(path, development, 0600))
	_, err = m.App(opts)
	require.ErrorContains(t, err, "digest-pinned")
}

func TestPluginAppAdditiveYAML(t *testing.T) {
	add := []byte("stages:\n  new:\n    prompt: |\n      one\n      two\ntemplates:\n  release: {name: Release}\n")
	for _, before := range []string{
		"stages: {} # comment\n",
		"stages: {old: {prompt: 'existing'}} # comment\n",
		"{name: résumé, stages: {old: {prompt: 'existing'}}} # comment\n",
		"---\r\nstages: # comment\r\n    old: {prompt: 'existing'}\r\n...\r\n",
	} {
		got, err := addAppYAML([]byte(before), add)
		require.NoError(t, err, before)
		require.Contains(t, string(got), "# comment")
		if strings.Contains(before, "existing") {
			require.Contains(t, string(got), "old: {prompt: 'existing'}")
		}
	}
	for _, ambiguous := range []string{"stages: &shared {}", "stages: {}\nstages: {}", "stages: {}\n---\nplugins: {}", "stages: null"} {
		_, err := addAppYAML([]byte(ambiguous), add)
		require.Error(t, err)
	}
}

func TestPluginAppKeepsLeadingKeyComments(t *testing.T) {
	before := "---\n# Operator settings\n# Keep private\nplugins_dir: /private\nstages: # stages\n # Existing stage\n  # Do not change\n  old: original\n"
	add := "stages:\n  new: imported\ntemplates:\n  draft: imported\n"
	want := "---\ntemplates:\n    draft: imported\n# Operator settings\n# Keep private\nplugins_dir: /private\nstages: # stages\n  new: imported\n # Existing stage\n  # Do not change\n  old: original\n"
	for _, newline := range []string{"\n", "\r\n"} {
		got, err := addAppYAML([]byte(strings.ReplaceAll(before, "\n", newline)), []byte(add))
		require.NoError(t, err)
		require.Equal(t, strings.ReplaceAll(want, "\n", newline), string(got))
	}
}

func TestPluginAppPinsConfigParent(t *testing.T) {
	m, opts, before, _ := appFixture(t, appTestManifest)
	path := m.Configs[0]
	other := filepath.Join(t.TempDir(), filepath.Base(path))
	require.NoError(t, os.WriteFile(other, before, 0600))
	alias := filepath.Join(t.TempDir(), "current")
	require.NoError(t, os.Symlink(filepath.Dir(path), alias))
	m.Configs[0] = filepath.Join(alias, filepath.Base(path))
	preview, digest := appReview(t, m, opts)
	canonical, err := filepath.EvalSymlinks(path)
	require.NoError(t, err)
	require.Contains(t, preview, fmt.Sprintf("Config: %q", canonical))
	m.Apply, opts.Digest = true, digest
	// Redirect the alias after taking the lock but before publication.
	err = m.locked(func(locked PluginMaintenance, inv PluginInventory, originals map[string][]byte, locks []string) error {
		require.Equal(t, canonical, inv.Instances[0].Config)
		require.Equal(t, []string{config.DaemonLockPathForConfig(canonical)}, locks)
		require.NoError(t, os.Remove(alias))
		require.NoError(t, os.Symlink(filepath.Dir(other), alias))
		backup, err := locked.replaceConfig(originals, []byte("replacement"))
		require.NoError(t, err)
		require.Equal(t, filepath.Dir(canonical), filepath.Dir(backup))
		return nil
	})
	require.NoError(t, err)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "replacement", string(got))
	// A new invocation resolves the alias again and must require a new review.
	_, err = m.App(opts)
	require.ErrorContains(t, err, "digest mismatch")
	got, err = os.ReadFile(other)
	require.NoError(t, err)
	require.Equal(t, before, got)
}

func TestPluginAppFailedPublication(t *testing.T) {
	m, opts, before, _ := appFixture(t, appTestManifest)
	// The config fits in NAME_MAX, but the private backup name cannot.
	path := filepath.Join(filepath.Dir(m.Configs[0]), strings.Repeat("a", 250))
	require.NoError(t, os.Rename(m.Configs[0], path))
	m.Configs[0] = path
	_, digest := appReview(t, m, opts)
	m.Apply, opts.Digest = true, digest
	_, err := m.App(opts)
	require.Error(t, err)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, got)
}

func TestPluginAppConcurrentEdit(t *testing.T) {
	m, _, before, _ := appFixture(t, appTestManifest)
	path := m.Configs[0]
	m.Apply = true
	edited := append(bytes.Clone(before), []byte("# intervening edit\n")...)
	require.NoError(t, os.WriteFile(path, edited, 0600))
	backup, err := m.replaceConfig(map[string][]byte{path: before}, []byte("should not publish"))
	require.ErrorContains(t, err, "changed during maintenance")
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, edited, got)
	saved, err := os.ReadFile(backup)
	require.NoError(t, err)
	require.Equal(t, before, saved)
	temps, err := filepath.Glob(path + ".new-*")
	require.NoError(t, err)
	require.Empty(t, temps)
	// The same bytes via a newly substituted symlink are not the reviewed file.
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Symlink(backup, path))
	require.ErrorContains(t, unchangedConfigs(map[string][]byte{path: before}), "regular file")
}

func TestPluginAppOperatorEditsSurviveDisable(t *testing.T) {
	t.Setenv(config.TicketsDirEnvVar, "")
	t.Setenv(config.LegacyTicketsDirEnvVar, "")
	m, opts, _, _ := appFixture(t, "version: 1\nstages: {draft: {prompt: Original}}\n")
	_, digest := appReview(t, m, opts)
	m.Apply, opts.Digest = true, digest
	// Even a selection change producing identical additions requires review.
	opts.Automations = true
	_, err := m.App(opts)
	require.ErrorContains(t, err, "digest mismatch")
	opts.Automations = false
	_, err = m.App(opts)
	require.NoError(t, err)
	path := m.Configs[0]
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, bytes.Replace(data, []byte("Original"), []byte("Edited"), 1), 0600))
	m.Recovery = func(*config.Config, string, string) ([]string, error) { return nil, nil }
	_, err = m.Disable(opts.Instance)
	require.NoError(t, err)
	cfg, err := configload.Load(path)
	require.NoError(t, err)
	require.Empty(t, cfg.Plugins)
	require.Equal(t, "Edited", cfg.Stages["rc-draft"].Prompt)
}
