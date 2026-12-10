package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDiskRepoResolveRefusesInvalidExactFile(t *testing.T) {
	for _, tc := range []struct{ name, content, wantError string }{
		{name: "malformed frontmatter", content: "---\nid: [\n---\n# Broken\n", wantError: "parsing frontmatter YAML"},
		{name: "wrong ID", content: "---\nid: tst-other\n---\n# Wrong\n", wantError: `has id "tst-other", want "tst"`},
		{name: "missing ID", content: "---\nstatus: todo\n---\n# Missing ID\n", wantError: `has id "", want "tst"`},
		{name: "directory", wantError: "is not a regular file"},
		{name: "dangling link", wantError: "reading ticket tst"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestTicket(t, dir, "tst-longer", "---\nid: tst-longer\nstatus: todo\n---\n# Longer match\n")
			path := filepath.Join(dir, "tst.md")
			switch tc.name {
			case "directory":
				require.NoError(t, os.Mkdir(path, 0o755))
			case "dangling link":
				require.NoError(t, os.Symlink(filepath.Join(dir, "missing.md"), path))
			default:
				writeTestTicket(t, dir, "tst", tc.content)
			}

			id, err := NewDiskRepo(dir).Resolve("tst")
			require.ErrorContains(t, err, tc.wantError)
			require.ErrorContains(t, err, path)
			require.Empty(t, id)
		})
	}
}
