package bundled

import (
	"fmt"
	"io/fs"
	"path"

	"github.com/worksonmyai/kontora/plugins"
)

func Names() []string {
	entries, _ := plugins.Scripts.ReadDir(".")
	var names []string
	for _, entry := range entries {
		if _, _, err := Lookup(entry.Name()); err == nil {
			names = append(names, entry.Name())
		}
	}
	return names
}

func Lookup(name string) (fs.FS, string, error) {
	if fs.ValidPath(name) && name != "." && path.Base(name) == name {
		file := path.Join(name, "plugin.lua")
		if _, err := fs.Stat(plugins.Scripts, file); err == nil {
			return plugins.Scripts, file, nil
		}
	}
	return nil, "", fmt.Errorf("unknown bundled plugin %q", name)
}
