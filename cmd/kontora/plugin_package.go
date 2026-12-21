package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/worksonmyai/kontora/internal/config"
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
		rejectInRemoteMode(fs.Name())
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
