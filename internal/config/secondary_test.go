package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestSecondarySourcesDefaultsAndYAML(t *testing.T) {
	for _, list := range []string{"", "secondary_tickets_dirs: []\n", "secondary_tickets_dirs: null\n"} {
		cfg, err := LoadReader(strings.NewReader("agents:\n  claude:\n    binary: claude\n" + list))
		require.NoError(t, err)
		assert.Empty(t, cfg.SecondaryTicketsDirs)
		sources, err := cfg.SecondarySources()
		require.NoError(t, err)
		assert.Empty(t, sources)
	}

	primary := t.TempDir()
	secondary := filepath.Join(t.TempDir(), "unavailable")
	other := filepath.Join(t.TempDir(), "other")
	for _, tc := range []struct {
		name, list, loadErr string
		entries             []SecondaryTicketsDir
		names, colors       []string
		encoded             []any
	}{
		{name: "string", list: fmt.Sprintf("[%q]", secondary), entries: secondaryDirs(secondary), names: []string{""}, encoded: []any{secondary}},
		{name: "named mapping", list: fmt.Sprintf(`[{path: %q, name: " studio "}]`, secondary), entries: []SecondaryTicketsDir{{Path: secondary, Name: " studio "}}, names: []string{"studio"}, encoded: []any{map[string]any{"path": secondary, "name": " studio "}}},
		{name: "color without name", list: fmt.Sprintf(`[{path: %q, color: mauve}]`, secondary), entries: []SecondaryTicketsDir{{Path: secondary, Color: "mauve"}}, names: []string{""}, colors: []string{"mauve"}, encoded: []any{map[string]any{"path": secondary, "color": "mauve"}}},
		{name: "unknown color", list: fmt.Sprintf(`[{path: %q, color: blue}]`, secondary), loadErr: `color: "blue" must be one of`},
		{name: "non-string color", list: fmt.Sprintf(`[{path: %q, color: 1}]`, secondary), loadErr: "color must be a string"},
		{name: "unnamed mapping", list: fmt.Sprintf("[{path: %q}]", secondary), entries: secondaryDirs(secondary), names: []string{""}, encoded: []any{secondary}},
		{name: "mixed", list: fmt.Sprintf("[%q, {path: %q, name: studio}]", secondary, other), entries: []SecondaryTicketsDir{{Path: secondary}, {Path: other, Name: "studio"}}, names: []string{"", "studio"}, encoded: []any{secondary, map[string]any{"path": other, "name": "studio"}}},
		{name: "alias into mapping", list: fmt.Sprintf("[{path: &folder %q}, {path: *folder, name: studio}]", primary), entries: []SecondaryTicketsDir{{Path: primary}, {Path: primary, Name: "studio"}}, names: []string{}, encoded: []any{primary, map[string]any{"path": primary, "name": "studio"}}},
		{name: "merge into mapping", list: fmt.Sprintf("[&entry {path: %q, name: studio}, {<<: *entry, path: %q}]", primary, other), entries: []SecondaryTicketsDir{{Path: primary, Name: "studio"}, {Path: other, Name: "studio"}}, names: []string{"studio"}, encoded: []any{map[string]any{"path": primary, "name": "studio"}, map[string]any{"path": other, "name": "studio"}}},
		{name: "unknown key", list: fmt.Sprintf("\n  - path: %q\n    label: studio", secondary), loadErr: "line 7: field label not found"},
		{name: "duplicate key", list: fmt.Sprintf("\n  - path: %q\n    name: studio\n    name: frost", secondary), loadErr: `line 8: mapping key "name" already defined at line 7`},
		{name: "missing path", list: "[{name: studio}]", loadErr: "path must be a string"},
		{name: "tagged collection path", list: "[{path: !!str [folder]}]", loadErr: "path must be a string"},
		{name: "tagged collection name", list: fmt.Sprintf("[{path: %q, name: !!str [studio]}]", secondary), loadErr: "name must be a string"},
		{name: "null name", list: fmt.Sprintf("[{path: %q, name: null}]", secondary), loadErr: "name must be a string"},
		{name: "empty name", list: fmt.Sprintf(`[{path: %q, name: ""}]`, secondary), loadErr: "name must not be blank or contain a newline"},
		{name: "blank name", list: fmt.Sprintf(`[{path: %q, name: "  "}]`, secondary), loadErr: "name must not be blank or contain a newline"},
		{name: "newline in name", list: fmt.Sprintf(`[{path: %q, name: "studio\n"}]`, secondary), loadErr: "name must not be blank or contain a newline"},
		{name: "NEL in name", list: fmt.Sprintf(`[{path: %q, name: "studio\Nfrost"}]`, secondary), loadErr: "name must not be blank or contain a newline"},
		{name: "line separator in name", list: fmt.Sprintf(`[{path: %q, name: "studio\Lfrost"}]`, secondary), loadErr: "name must not be blank or contain a newline"},
		{name: "paragraph separator in name", list: fmt.Sprintf(`[{path: %q, name: "studio\Pfrost"}]`, secondary), loadErr: "name must not be blank or contain a newline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := fmt.Sprintf("agents:\n  claude:\n    binary: claude\ntickets_dir: %q\nsecondary_tickets_dirs: %s\n", primary, tc.list)
			cfg, err := LoadReader(strings.NewReader(input))
			if tc.loadErr != "" {
				require.ErrorContains(t, err, tc.loadErr)
				return
			}
			require.NoError(t, err)
			sources, err := cfg.SecondarySources()
			require.NoError(t, err)
			assert.Equal(t, tc.entries, cfg.SecondaryTicketsDirs)
			require.Len(t, sources, len(tc.names))
			for i, name := range tc.names {
				assert.Equal(t, name, sources[i].Name)
				if tc.colors != nil {
					assert.Equal(t, tc.colors[i], sources[i].Color)
				}
				assert.True(t, filepath.IsAbs(sources[i].Path))
				_, err := os.Stat(sources[i].Path)
				assert.ErrorIs(t, err, os.ErrNotExist)
			}
			encoded, err := yaml.Marshal(cfg)
			require.NoError(t, err)
			var raw struct {
				Entries []any `yaml:"secondary_tickets_dirs"`
			}
			require.NoError(t, yaml.Unmarshal(encoded, &raw))
			assert.Equal(t, tc.encoded, raw.Entries)
			again, err := LoadReader(strings.NewReader(string(encoded)))
			require.NoError(t, err)
			assert.Equal(t, cfg.SecondaryTicketsDirs, again.SecondaryTicketsDirs)
		})
	}
}

func secondaryDirs(paths ...string) []SecondaryTicketsDir {
	entries := make([]SecondaryTicketsDir, len(paths))
	for i, path := range paths {
		entries[i].Path = path
	}
	return entries
}

func TestSecondarySourcesAliases(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", root)
	primary := filepath.Join(root, "primary")
	secondary := filepath.Join(root, "secondary")
	for _, dir := range []string{primary, secondary} {
		require.NoError(t, os.Mkdir(dir, 0o755))
	}
	primaryLink := filepath.Join(root, "primary-link")
	secondaryLink := filepath.Join(root, "secondary-link")
	require.NoError(t, os.Symlink(primary, primaryLink))
	require.NoError(t, os.Symlink(secondary, secondaryLink))
	missing := filepath.Join(root, "missing")
	missingLink := filepath.Join(root, "missing-link")
	require.NoError(t, os.Symlink("missing", missingLink))

	for _, tc := range []struct {
		name      string
		primary   string
		secondary []string
		want      string
	}{
		{"primary exact", primary, []string{primary}, ""},
		{"primary relative", primary, []string{"./primary"}, ""},
		{"primary tilde", primary, []string{"~/primary"}, ""},
		{"primary symlink", primary, []string{primaryLink}, ""},
		{"primary is symlink", primaryLink, []string{primary}, ""},
		{"repeated primary", primary, []string{primary, "./primary", primaryLink}, ""},
		{"secondary exact", primary, []string{secondary, secondary}, "aliases secondary_tickets_dirs[0]"},
		{"secondary symlink", primary, []string{secondary, secondaryLink}, "aliases secondary_tickets_dirs[0]"},
		{"missing primary", missing, []string{missing, missingLink}, ""},
		{"missing secondary", primary, []string{missing, "./missing"}, "aliases secondary_tickets_dirs[0]"},
		{"missing symlink", primary, []string{missing, missingLink}, "aliases secondary_tickets_dirs[0]"},
		{"missing symlink child", primary, []string{missing + "/child", missingLink + "/child"}, "aliases secondary_tickets_dirs[0]"},
		{"empty entry", primary, []string{""}, "secondary_tickets_dirs[0]: directory path is empty"},
		{"duplicate after primary", primary, []string{primary, secondary, primaryLink, secondaryLink}, "secondary_tickets_dirs[3]: \"" + secondaryLink + "\" aliases secondary_tickets_dirs[1]"},
		{"empty after primary", primary, []string{primary, secondary, ""}, "secondary_tickets_dirs[2]: directory path is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{TicketsDir: tc.primary, SecondaryTicketsDirs: secondaryDirs(tc.secondary...)}
			sources, err := cfg.SecondarySources()
			if tc.want == "" {
				require.NoError(t, err)
				assert.Empty(t, sources)
				if tc.primary == missing {
					_, err = os.Stat(missing)
					assert.ErrorIs(t, err, os.ErrNotExist)
				}
			} else {
				require.ErrorContains(t, err, tc.want)
				assert.Nil(t, sources, "invalid lists must not return partial sources")
			}
		})
	}
}

func TestSecondarySourcesStableIdentities(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", root)
	primary := t.TempDir()
	secondary := filepath.Join(root, "secondary")
	require.NoError(t, os.Mkdir(secondary, 0o755))
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink("secondary", link))
	physical, err := DirectoryIdentity(secondary)
	require.NoError(t, err)

	var first TicketSource
	for _, path := range []string{secondary, "secondary", "~/secondary", link, link + "/../secondary"} {
		paths := []string{primary, path, primary}
		cfg := &Config{TicketsDir: primary, SecondaryTicketsDirs: secondaryDirs(paths...)}
		sources, err := cfg.SecondarySources()
		require.NoError(t, err)
		require.Len(t, sources, 1)
		assert.Equal(t, physical, sources[0].Path)
		assert.Equal(t, secondaryDirs(paths...), cfg.SecondaryTicketsDirs, "resolution must not rewrite YAML paths")
		if first.ID == "" {
			first = sources[0]
		} else {
			assert.Equal(t, first, sources[0])
		}
	}

	other := t.TempDir()
	cfg := &Config{TicketsDir: primary, SecondaryTicketsDirs: secondaryDirs(secondary, other)}
	sources, err := cfg.SecondarySources()
	require.NoError(t, err)
	require.Len(t, sources, 2)
	assert.NotEqual(t, sources[0].ID, sources[1].ID)
	assert.Equal(t, first, sources[0], "filtering must not change retained source IDs")
	paths := []string{primary, other, primary, secondary, primary}
	cfg.SecondaryTicketsDirs = secondaryDirs(paths...)
	reordered, err := cfg.SecondarySources()
	require.NoError(t, err)
	require.Len(t, reordered, 2)
	assert.Equal(t, sources[0], reordered[1])
	assert.Equal(t, sources[1], reordered[0])
	assert.Equal(t, secondaryDirs(paths...), cfg.SecondaryTicketsDirs)
	assert.Equal(t, primary, cfg.TicketsDir)
}

func TestSecondarySourcesUnavailable(t *testing.T) {
	root := t.TempDir()
	physicalRoot, err := DirectoryIdentity(root)
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "root-link")
	require.NoError(t, os.Symlink(root, link))
	missing := filepath.Join(link, "missing", "nested")
	file := filepath.Join(root, "regular-file")
	require.NoError(t, os.WriteFile(file, []byte("unchanged"), 0o644))
	cfg := &Config{TicketsDir: filepath.Join(root, "missing-primary"), SecondaryTicketsDirs: secondaryDirs(filepath.Join(root, "missing-primary"), missing, file)}
	sources, err := cfg.SecondarySources()
	require.NoError(t, err)
	require.Len(t, sources, 2)
	assert.Equal(t, filepath.Join(physicalRoot, "missing", "nested"), sources[0].Path)
	_, err = os.Stat(filepath.Join(root, "missing"))
	assert.ErrorIs(t, err, os.ErrNotExist, "source resolution must not create directories")
	_, err = os.Stat(cfg.TicketsDir)
	assert.ErrorIs(t, err, os.ErrNotExist)
	contents, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "unchanged", string(contents))

	require.NoError(t, os.MkdirAll(missing, 0o755))
	available, err := cfg.SecondarySources()
	require.NoError(t, err)
	assert.Equal(t, sources, available, "creating a missing directory must not change its source ID")
}

func TestSecondarySourcesUnreadable(t *testing.T) {
	unreadable := filepath.Join(t.TempDir(), "unreadable")
	require.NoError(t, os.Mkdir(unreadable, 0o700))
	require.NoError(t, os.Chmod(unreadable, 0))
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o700) })
	if _, err := os.ReadDir(unreadable); err == nil {
		t.Skip("the current user can read directories without permission bits")
	}
	cfg := &Config{TicketsDir: t.TempDir(), SecondaryTicketsDirs: secondaryDirs(unreadable)}
	sources, err := cfg.SecondarySources()
	require.NoError(t, err)
	require.Len(t, sources, 1)
	assert.True(t, filepath.IsAbs(sources[0].Path))
	_, err = os.ReadDir(unreadable)
	assert.Error(t, err, "source resolution must not change permissions")
}

func TestSecondarySourcesAfterPrimaryOverrides(t *testing.T) {
	for _, env := range []string{TicketsDirEnvVar, LegacyTicketsDirEnvVar} {
		for _, initiallyAliases := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/initial-alias=%t", env, initiallyAliases), func(t *testing.T) {
				t.Setenv(TicketsDirEnvVar, "")
				t.Setenv(LegacyTicketsDirEnvVar, "")
				primary := t.TempDir()
				secondary := t.TempDir()
				filePrimary, envPrimary := primary, secondary
				if initiallyAliases {
					filePrimary, envPrimary = secondary, primary
				}
				input := fmt.Sprintf("agents:\n  claude:\n    binary: claude\ntickets_dir: %q\nsecondary_tickets_dirs: [%q]\n", filePrimary, secondary)
				cfg, err := LoadReader(strings.NewReader(input))
				require.NoError(t, err, "loading must defer alias validation until after overrides")
				t.Setenv(env, envPrimary)
				assert.Equal(t, env, cfg.ApplyEnvOverrides())
				sources, err := cfg.SecondarySources()
				require.NoError(t, err)
				if initiallyAliases {
					require.Len(t, sources, 1, "the environment removed the alias")
					identity, err := DirectoryIdentity(secondary)
					require.NoError(t, err)
					assert.Equal(t, identity, sources[0].Path)
				} else {
					assert.Empty(t, sources, "the displaced primary must not become a secondary")
				}

				cfg.SetTicketsDir(secondary)
				sources, err = cfg.SecondarySources()
				require.NoError(t, err, "the command-line override wins")
				assert.Empty(t, sources)
				cfg.SetTicketsDir(primary)
				sources, err = cfg.SecondarySources()
				require.NoError(t, err)
				require.Len(t, sources, 1)
				identity, err := DirectoryIdentity(secondary)
				require.NoError(t, err)
				assert.Equal(t, identity, sources[0].Path)
			})
		}
	}
}

func TestSecondarySourcesPrimaryEnvironmentPrecedence(t *testing.T) {
	primary, secondary := t.TempDir(), t.TempDir()
	cfg := &Config{TicketsDir: secondary, SecondaryTicketsDirs: secondaryDirs(secondary)}
	t.Setenv(LegacyTicketsDirEnvVar, secondary)
	t.Setenv(TicketsDirEnvVar, primary)
	assert.Equal(t, TicketsDirEnvVar, cfg.ApplyEnvOverrides())
	sources, err := cfg.SecondarySources()
	require.NoError(t, err, "KONTORA_TICKETS_DIR must beat TICKETS_DIR")
	require.Len(t, sources, 1)
	identity, err := DirectoryIdentity(secondary)
	require.NoError(t, err)
	assert.Equal(t, identity, sources[0].Path)
	cfg.SetTicketsDir(secondary)
	sources, err = cfg.SecondarySources()
	require.NoError(t, err, "the flag must beat both environment variables")
	assert.Empty(t, sources)
}

func TestSecondarySourcesSymlinkParentTraversal(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "real", "child")
	require.NoError(t, os.MkdirAll(child, 0o755))
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(child, link))
	primary := filepath.Join(root, "real")
	cfg := &Config{TicketsDir: primary, SecondaryTicketsDirs: secondaryDirs(link + "/..")}
	sources, err := cfg.SecondarySources()
	require.NoError(t, err)
	assert.Empty(t, sources)

	cfg.SecondaryTicketsDirs = secondaryDirs(link+"/../missing", filepath.Join(primary, "missing"))
	_, err = cfg.SecondarySources()
	require.ErrorContains(t, err, "aliases secondary_tickets_dirs[0]")
}
