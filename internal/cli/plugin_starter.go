package cli

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
)

//go:embed plugin_template/package
var packageStarters embed.FS

var PluginTemplates = []string{"action", "application", "channel", "command", "hook", "schedule", "subscription", "view", "wait"}

func NewPluginPackage(dir, kind string) error {
	if !slices.Contains(PluginTemplates, kind) {
		return fmt.Errorf("unknown package template %q; choose %s", kind, strings.Join(PluginTemplates, ", "))
	}
	starter, err := fs.Sub(packageStarters, "plugin_template/package/"+kind)
	if err != nil {
		return err
	}
	dir = config.ExpandTilde(dir)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	return os.CopyFS(dir, starter)
}
