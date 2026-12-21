package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/daemon"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
)

func cmdPluginPackage(fs *flag.FlagSet, sub string) {
	usesStore := sub == "install" || sub == "rollback"
	var output, digest, pluginsDir string
	if sub == "pack" {
		fs.StringVar(&output, "output", "", "check dependencies.json if present and write the package to a new `file` (required)")
	}
	if sub == "verify" || sub == "install" {
		fs.StringVar(&digest, "sha256", "", "expected SHA-256 `digest` from a trusted source (required for install)")
	}
	if usesStore {
		fs.StringVar(&pluginsDir, "plugins-dir", config.DefaultPluginsDir, "local `directory` matching plugins_dir in the daemon config")
	}
	args := parseArgs(fs, os.Args[3:], 1)
	if len(args) != 1 {
		fs.Usage()
		os.Exit(1)
	}
	if usesStore {
		checkPluginStoreMode(fs, sub)
		pluginsDir = config.ExpandTilde(pluginsDir)
		if !filepath.IsAbs(pluginsDir) {
			log.Fatal("--plugins-dir must be an absolute path")
		}
	}
	var result string
	var err error
	switch sub {
	case "pack":
		if output == "" {
			log.Fatal("plugin pack requires --output FILE")
		}
		result, err = packagefs.Pack(args[0], output)
	case "verify":
		result, err = packagefs.Verify(args[0], digest)
	case "install":
		if digest == "" {
			log.Fatal("plugin install requires --sha256 DIGEST from an independent source")
		}
		result, err = packagefs.Install(args[0], digest, pluginsDir)
	case "rollback":
		result, err = packagefs.Rollback(pluginsDir, args[0])
	}
	if err != nil {
		log.Fatal(err)
	}
	if usesStore {
		fmt.Printf("package: %s\n", result)
		fmt.Fprintln(os.Stderr, "Config unchanged. To activate this version, set package on the plugin and reload the daemon config.")
		return
	}
	fmt.Println(result)
}

func checkPluginStoreMode(fs *flag.FlagSet, sub string) {
	rejectInRemoteMode(fs.Name())
	switch sub {
	case "app", "install", "disable", "uninstall", "export", "import":
		if os.Getenv(config.TicketEnvVar) != "" {
			log.Fatalf("a stage agent cannot use plugin %s", sub)
		}
	}
}

func cmdPluginStore(fs *flag.FlagSet, sub string) error {
	m := cli.PluginMaintenance{Recovery: daemon.PluginRecoveryBlockers}
	var asJSON bool
	var output, archives, hash string
	count := 1
	if sub == "installed" || sub == "export" {
		count = 0
	}
	if sub != "import" {
		usage := "saved config file (repeat for shared stores)"
		if sub == "export" {
			usage = "one saved config file (required)"
		}
		fs.Func("config", usage, func(path string) error { m.Configs = append(m.Configs, config.ExpandTilde(path)); return nil })
	}
	if sub == "installed" || sub == "uninstall" || sub == "import" {
		fs.StringVar(&m.PluginsDir, "plugins-dir", "", "absolute store directory")
	}
	switch sub {
	case "installed", "dependencies":
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	case "disable", "uninstall":
		fs.BoolVar(&m.Apply, "apply", false, "apply removal after checking consumers")
		if sub == "uninstall" {
			fs.BoolVar(&m.Exclusive, "exclusive", false, "confirm all consumers are stopped and all configs supplied")
			fs.StringVar(&m.Backup, "backup", "", "new archive backup outside store")
		}
	case "export":
		fs.StringVar(&output, "output", "", "new installation manifest file")
	case "import":
		fs.StringVar(&archives, "archives-dir", "", "directory of digest-named archives")
		fs.StringVar(&hash, "sha256", "", "independently trusted manifest digest")
	}
	args := parseArgs(fs, os.Args[3:], count)
	checkPluginStoreMode(fs, sub)
	if len(args) != count {
		return fmt.Errorf("plugin %s requires a positional argument", sub)
	}
	m.PluginsDir = config.ExpandTilde(m.PluginsDir)
	if m.PluginsDir != "" && !filepath.IsAbs(m.PluginsDir) {
		return fmt.Errorf("--plugins-dir must be an absolute path")
	}
	switch sub {
	case "installed", "dependencies":
		return printPluginInventory(m, args, asJSON)
	case "disable", "uninstall":
		return removePlugin(m, sub, args[0])
	}
	return transferPlugins(m, sub, args, output, archives, hash)
}

func printPluginInventory(m cli.PluginMaintenance, args []string, asJSON bool) error {
	inv, err := cli.InstalledPlugins(m.PluginsDir, m.Configs)
	if err != nil {
		return err
	}
	if len(args) > 0 {
		var selected []cli.PluginDependency
		for _, d := range inv.Instances {
			if d.Name == args[0] {
				selected = append(selected, d)
			}
		}
		if len(selected) == 0 {
			return fmt.Errorf("no configured instance %q; inspection gaps: %v", args[0], inv.Gaps)
		}
		inv.Instances = selected
		inv.Archives = nil
		inv.Unused = nil
	}
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(inv)
	}
	for _, a := range inv.Archives {
		fmt.Printf("%s  %d bytes  version unavailable\n", a.Digest, a.Size)
	}
	for _, name := range inv.Damaged {
		fmt.Printf("damaged: %q\n", name)
	}
	for _, d := range inv.Instances {
		fmt.Printf("%s:%s  %s %s\n  packaged libraries: %v\n  configured provider bindings: %v (runtime requirements unavailable offline)\n  siblings: %v\n  consumers: %v\n", d.Config, d.Name, d.Source, d.Digest, d.Libraries, d.Providers, d.Siblings, d.Consumers)
	}
	for _, gap := range inv.Gaps {
		fmt.Printf("incomplete: %s\n", gap)
	}
	for _, digest := range inv.Unused {
		fmt.Printf("unused by the supplied configs: %s\n", digest)
	}
	return nil
}

func transferPlugins(m cli.PluginMaintenance, sub string, args []string, output, archives, hash string) error {
	switch sub {
	case "export":
		if output == "" || len(m.Configs) != 1 {
			return fmt.Errorf("export requires one --config and --output")
		}
		digest, err := cli.ExportPlugins(m.Configs[0], output)
		if err != nil {
			return err
		}
		fmt.Println(digest)
	case "import":
		selection, err := cli.ImportPlugins(args[0], archives, m.PluginsDir, hash)
		if err != nil {
			return err
		}
		for _, p := range selection.Instances {
			if p.Manual != "" {
				fmt.Printf("%s: set up %s source manually\n", p.Name, p.Manual)
			} else {
				fmt.Printf("%s: package: packages/%s\n", p.Name, p.Digest)
			}
			fmt.Printf("  provider bindings: %v; dependencies: %v\n", p.Providers, p.Requires)
		}
		fmt.Println("Config unchanged. Set local settings, credentials, grants, routes and webhooks before activating. Verify with plugin inspect.")
	}
	return nil
}

func removePlugin(m cli.PluginMaintenance, sub, target string) error {
	if sub == "disable" {
		backup, err := m.Disable(target)
		if backup != "" {
			fmt.Printf("config backup: %s\n", backup)
		}
		if err != nil {
			return err
		}
	} else if err := m.Uninstall(target); err != nil {
		return err
	}
	if m.Apply {
		fmt.Printf("applied: %s %s\n", sub, target)
	} else {
		fmt.Printf("preview: %s %s; no changes applied\n", sub, target)
	}
	return nil
}
