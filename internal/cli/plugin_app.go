package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/catalog"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/plugin/worker"
)

type PluginAppOptions struct {
	Instance, Prefix, Project, Agent, Digest string
	Automations                              bool
}

var appName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,63}$`)

// App repeats the entire review under the offline lock. Neither the preview
// nor a previous invocation's candidate is trusted as input to publication.
func (m PluginMaintenance) App(opts PluginAppOptions) (string, error) {
	if len(m.Configs) != 1 || opts.Instance == "" || !appName.MatchString(opts.Prefix) || opts.Project == "" || opts.Agent == "" {
		return "", fmt.Errorf("plugin app requires one config, instance, valid name prefix, project and agent")
	}
	if m.Apply != (opts.Digest != "") {
		return "", fmt.Errorf("apply requires the reviewed preview digest")
	}
	var result string
	err := m.locked(func(m PluginMaintenance, inv PluginInventory, originals map[string][]byte, _ []string) error {
		path := m.Configs[0]
		before := originals[path]
		cfg, err := configload.LoadRemoteDraft(bytes.NewReader(before))
		if err != nil {
			return err
		}
		project, ok := cfg.Projects[opts.Project]
		if !ok || project.Path == "" {
			return fmt.Errorf("unknown project or missing project path: %q", opts.Project)
		}
		if _, ok := cfg.Agents[opts.Agent]; !ok {
			return fmt.Errorf("unknown agent %q", opts.Agent)
		}
		source, err := appPackagePath(inv, cfg, opts.Instance)
		if err != nil {
			return err
		}
		snapshot, release, err := packagefs.LoadLeased(source)
		if err != nil {
			return err
		}
		if release == nil {
			return fmt.Errorf("expected a digest-pinned archive for %q", opts.Instance)
		}
		defer release()
		additions, err := opts.contributions(snapshot, cfg)
		if err != nil {
			return fmt.Errorf("app.yaml: %w", err)
		}
		candidate, err := addAppYAML(before, additions)
		if err != nil {
			return err
		}
		if _, err := configload.LoadReader(bytes.NewReader(candidate)); err != nil {
			return fmt.Errorf("invalid app configuration: %w", err)
		}
		preview, err := opts.preview(path, source, snapshot, additions)
		if err != nil {
			return err
		}
		// Bind even comment-only drift and selections producing identical YAML.
		h := sha256.New()
		fmt.Fprintf(h, "plugin app v1\n%x\n%x\n%s", sha256.Sum256(before), sha256.Sum256(candidate), preview)
		digest := fmt.Sprintf("%x", h.Sum(nil))
		if m.Apply && opts.Digest != digest {
			return fmt.Errorf("preview digest mismatch; review the current configuration, package and selection again")
		}
		backup, err := m.replaceConfig(originals, candidate)
		if err != nil {
			return err
		}
		if m.Apply {
			result = fmt.Sprintf("Applied %s to %q. Backup: %q. Daemon not started.", digest, path, backup)
		} else {
			result = preview + "Preview digest: " + digest
		}
		return nil
	})
	return result, err
}

func appPackagePath(inv PluginInventory, cfg *config.Config, name string) (string, error) {
	for _, d := range inv.Instances {
		if d.Name != name || d.Source != "installed" || cfg.Plugins[name].Package == "" {
			continue
		}
		path, err := catalog.ConfiguredScriptPath(cfg, name)
		if err != nil {
			return "", err
		}
		if strings.EqualFold(filepath.Base(path), d.Digest) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%q must be an explicitly configured, digest-pinned API 2 package", name)
}

func (o PluginAppOptions) preview(path, source string, snapshot packagefs.Snapshot, additions []byte) (string, error) {
	// Use the very same verified files for disclosure. No operator credentials,
	// grants, settings or provider bindings are needed to describe the package.
	ctx := context.Background()
	p, desc, err := worker.Load(ctx, snapshot, lua.Options{Name: o.Instance, SourcePath: source}, nil)
	if err != nil {
		return "", err
	}
	defer p.Close(ctx)
	// YAML quotes terminal escapes, but can leave directional controls raw.
	if bytes.ContainsFunc(additions, func(r rune) bool {
		return unicode.Is(unicode.Bidi_Control, r) || unicode.IsControl(r) && r != '\n' && r != '\t'
	}) {
		return "", fmt.Errorf("cannot safely display control characters in app additions")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Config: %q\nInstance: %q (package SHA-256: %x)\n", path, o.Instance, snapshot.Digest)
	fmt.Fprintf(&b, "Prefix: %q  Project: %q  Agent: %q  Include automations: %t\n", o.Prefix, o.Project, o.Agent, o.Automations)
	fmt.Fprintf(&b, "Requested permissions: %q\nCapabilities: %q\nRequired features: %q\n", desc.Permissions, desc.Capabilities, desc.RequiredFeatures)
	b.WriteString("No grants, providers, hooks or board defaults will be added.\n")
	b.WriteString("Review all executable steps, commands, tools and prompts below. Existing tickets naming new pipelines may start when the daemon runs.\n")
	if o.Automations {
		b.WriteString("Automations are imported disabled for automatic starts. Manual and plugin starts remain possible.\n")
	}
	b.WriteString("Additions (operator-owned YAML):\n")
	b.Write(additions)
	return b.String(), nil
}
