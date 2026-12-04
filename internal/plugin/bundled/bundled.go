package bundled

import (
	"fmt"
	"io/fs"
	"path"
)

var scripts fs.FS

func Names() []string {
	if scripts == nil {
		return nil
	}
	entries, _ := fs.ReadDir(scripts, ".")
	var names []string
	for _, entry := range entries {
		if _, _, err := Lookup(entry.Name()); err == nil {
			names = append(names, entry.Name())
		}
	}
	return names
}

func Lookup(name string) (fs.FS, string, error) {
	if scripts != nil && fs.ValidPath(name) && name != "." && path.Base(name) == name {
		file := path.Join(name, "plugin.lua")
		if _, err := fs.Stat(scripts, file); err == nil {
			return scripts, file, nil
		}
	}
	return nil, "", fmt.Errorf("unknown bundled plugin %q", name)
}
