package packagefs

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func put(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func TestPackageLifecycle(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "ci")
	plugins := filepath.Join(dir, "plugins")
	put(t, source, "tests/pending.json", `{"status":"pending"}`)
	mod := put(t, source, "lib/provider/status.lua", "return 'pending'")
	put(t, source, "plugin.lua", "return require('provider.status')")
	before, err := Load(source)
	require.NoError(t, err)
	require.Len(t, before.Files, 3)
	pack := func(name string) (string, string) {
		t.Helper()
		path := filepath.Join(dir, name)
		digest, err := Pack(source, path)
		require.NoError(t, err)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(data)), digest)
		return path, digest
	}
	first, digest := pack("first.tar")
	require.Equal(t, fmt.Sprintf("%x", before.Digest), digest)
	require.NoError(t, os.Chmod(mod, 0o700))
	require.NoError(t, os.Chtimes(mod, time.Unix(42, 0), time.Unix(42, 0)))
	_, again := pack("again.tar")
	require.Equal(t, digest, again)
	verified, err := Verify(first, digest)
	require.NoError(t, err)
	require.Equal(t, digest, verified)
	for _, bad := range []string{"", "../plugins", strings.Repeat("z", 64), strings.Repeat("0", 64)} {
		_, err := Install(first, bad, plugins)
		require.Error(t, err)
		require.NoDirExists(t, plugins)
	}
	path, err := Install(first, digest, plugins)
	require.NoError(t, err)
	require.Equal(t, "packages/"+digest, path)
	installedPath := filepath.Join(plugins, path)
	info, err := os.Stat(installedPath)
	require.NoError(t, err)
	require.Zero(t, info.Mode().Perm()&0o222)
	put(t, source, "lib/provider/status.lua", "return 'done'")
	second, next := pack("second.tar")
	require.NotEqual(t, digest, next)
	_, err = Install(second, next, plugins)
	require.NoError(t, err)
	put(t, plugins, "packages/broken", "invalid")
	archives, damaged, err := Inventory(plugins)
	require.NoError(t, err)
	require.Equal(t, []string{"broken"}, damaged)
	require.Len(t, archives, 2)
	require.Less(t, archives[0].Digest, archives[1].Digest)
	require.Equal(t, []string{"lib/provider/status.lua"}, archives[0].Libraries)
	old, err := Rollback(plugins, digest)
	require.NoError(t, err)
	require.Equal(t, path, old)
	restored, err := Load(filepath.Join(plugins, old))
	require.NoError(t, err)
	require.Equal(t, before, restored)

	// Substitution with a different, valid archive must fail on every read.
	require.NoError(t, os.Remove(installedPath))
	require.NoError(t, os.Link(second, installedPath))
	_, err = Load(installedPath)
	require.ErrorContains(t, err, "SHA-256 mismatch")
	_, err = Rollback(plugins, digest)
	require.ErrorContains(t, err, "SHA-256 mismatch")
	_, err = Install(first, digest, plugins)
	require.ErrorContains(t, err, "SHA-256 mismatch")
}

func TestApplicationSnapshot(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	plugins := filepath.Join(dir, "plugins")
	put(t, source, "plugin.lua", "return {}")
	put(t, source, "app.yaml", "version: 1\n")
	put(t, source, "prompts/review.md", "Review {{.Title}}\n")
	archive := filepath.Join(dir, "app.tar")
	digest, err := Pack(source, archive)
	require.NoError(t, err)
	path, err := Install(archive, digest, plugins)
	require.NoError(t, err)
	installed := filepath.Join(plugins, path)
	snapshot, err := Load(installed)
	require.NoError(t, err)
	require.Equal(t, digest, fmt.Sprintf("%x", snapshot.Digest))
	require.Equal(t, "version: 1\n", string(snapshot.Files["app.yaml"]))
	require.Equal(t, "Review {{.Title}}\n", string(snapshot.Files["prompts/review.md"]))

	for _, name := range []string{"app.yaml", "prompts/review.md"} {
		t.Run(name, func(t *testing.T) {
			put(t, source, name, "changed")
			defer put(t, source, name, string(snapshot.Files[name]))
			replacement := filepath.Join(t.TempDir(), "changed.tar")
			changed, err := Pack(source, replacement)
			require.NoError(t, err)
			require.NotEqual(t, digest, changed)
			require.NoError(t, os.Rename(replacement, installed))
			_, err = Load(installed)
			require.ErrorContains(t, err, "SHA-256 mismatch")
		})
	}
}

func TestApplicationPaths(t *testing.T) {
	for _, name := range []string{
		"app.yml", "app.yaml/file", "APP.yaml", "review.md", "prompts", "prompts/review.txt",
		"prompts/review.MD", "prompts/.hidden.md", "prompts/nested/review.md", `prompts/sub\review.md`,
	} {
		source := t.TempDir()
		put(t, source, "plugin.lua", "return {}")
		put(t, source, name, "unexpected")
		_, err := Load(source)
		require.Error(t, err, name)
	}
	for _, name := range []string{"app.yaml", "prompts/review.md"} {
		source := t.TempDir()
		put(t, source, "plugin.lua", "return {}")
		outside := put(t, t.TempDir(), "outside", "private")
		link := filepath.Join(source, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o700))
		require.NoError(t, os.Symlink(outside, link))
		_, err := Load(source)
		require.ErrorContains(t, err, "symlink")
		require.NoError(t, os.Remove(link))
		require.NoError(t, os.Link(outside, link))
		_, err = Load(source)
		require.ErrorContains(t, err, "hard link")
	}
}

func TestSingleScriptAndConcurrentInstall(t *testing.T) {
	dir := t.TempDir()
	file := put(t, dir, "example.lua", "return {}")
	snapshot, err := Load(file)
	require.NoError(t, err)
	require.Equal(t, map[string][]byte{"plugin.lua": []byte("return {}")}, snapshot.Files)
	_, err = Pack(file, file)
	require.ErrorIs(t, err, os.ErrExist)
	archive := filepath.Join(dir, "package.tar")
	digest, err := Pack(file, archive)
	require.NoError(t, err)
	var wg sync.WaitGroup
	plugins := filepath.Join(dir, "plugins")
	for range 8 {
		wg.Go(func() {
			path, err := Install(archive, digest, plugins)
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := Load(filepath.Join(plugins, path)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	entries, err := os.ReadDir(filepath.Join(plugins, "packages"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, digest, entries[0].Name())

	installed := filepath.Join(plugins, "packages", digest)
	backup := filepath.Join(dir, "backup.tar")
	_, release, err := LoadLeased(installed)
	require.NoError(t, err)
	defer release()
	for range 4 {
		wg.Go(func() {
			if _, err := Install(archive, digest, plugins); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			for _, dest := range []string{"", backup} {
				if err := Uninstall(plugins, digest, dest); !errors.Is(err, unix.EWOULDBLOCK) {
					t.Errorf("uninstall leased archive: %v", err)
				}
			}
		})
	}
	wg.Wait()
	require.NoFileExists(t, backup)
	release()
	require.NoError(t, Uninstall(plugins, digest, ""))
	require.FileExists(t, installed)

	// Either operation can win. Install must never see a half-removed entry.
	wg.Go(func() {
		if err := Uninstall(plugins, digest, backup); err != nil {
			t.Error(err)
		}
	})
	wg.Go(func() {
		if _, err := Install(archive, digest, plugins); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	info, err := os.Stat(backup)
	require.NoError(t, err)
	require.Zero(t, info.Mode().Perm()&0o077)
	_, err = Verify(backup, digest)
	require.NoError(t, err)
	if _, err := os.Stat(installed); err == nil {
		require.NoError(t, Uninstall(plugins, digest, filepath.Join(dir, "again.tar")))
	}
	require.NoFileExists(t, installed)
	_, err = Install(backup, digest, plugins)
	require.NoError(t, err)
	restored, err := Load(installed)
	require.NoError(t, err)
	require.Equal(t, snapshot, restored)
}

func TestInterruptedUninstall(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backup  bool
		replace bool
	}{
		{"backup truncated", true, false},
		{"archive truncated", false, false},
		{"backup replaced with identical bytes", true, true},
		{"archive replaced with identical bytes", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			plugins := filepath.Join(dir, "plugins")
			archive := filepath.Join(dir, "archive.tar")
			digest, err := Pack(put(t, dir, "example.lua", "return {}"), archive)
			require.NoError(t, err)
			path, err := Install(archive, digest, plugins)
			require.NoError(t, err)
			installed := filepath.Join(plugins, path)
			root, err := os.Open(plugins)
			require.NoError(t, err)
			defer root.Close()
			store, err := lockStore(root)
			require.NoError(t, err)
			defer store.Close()
			file, snapshot, err := leaseArchive(store, digest, unix.LOCK_EX)
			require.NoError(t, err)
			defer file.Close()
			_, _, err = LoadLeased(installed)
			require.ErrorIs(t, err, unix.EWOULDBLOCK)
			backup := filepath.Join(dir, "backup.tar")
			created, err := backupArchive(root, backup, snapshot)
			require.NoError(t, err)
			target := installed
			if tc.backup {
				target = backup
			}
			if tc.replace {
				require.NoError(t, os.Rename(archive, target))
			} else {
				require.NoError(t, os.Chmod(target, 0o600))
				require.NoError(t, os.Truncate(target, 1))
			}
			require.Error(t, removeLeased(store, file, backup, created))
			require.FileExists(t, installed)
			require.FileExists(t, backup)
		})
	}
}

func TestRejectUnsafePaths(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	put(t, source, "lib/provider.lua", "return 2")
	_, err := Load(source)
	require.ErrorContains(t, err, "missing plugin.lua")
	file := put(t, source, "plugin.lua", "return {}")
	for _, tc := range []struct{ name, target string }{
		{"root", source}, {"single", file}, {"source/lib/alias.lua", file}, {"source/tests", dir},
	} {
		link := filepath.Join(dir, tc.name)
		require.NoError(t, os.Symlink(tc.target, link))
		if strings.HasPrefix(tc.name, "source/") {
			_, err = Load(source)
		} else {
			_, err = Load(link)
		}
		require.Error(t, err, tc.name)
		require.NoError(t, os.Remove(link))
	}
	fifo := filepath.Join(dir, "fifo")
	require.NoError(t, unix.Mkfifo(fifo, 0o600))
	_, err = Load(fifo)
	require.ErrorContains(t, err, "regular file")
	archive := filepath.Join(dir, "ci.tar")
	digest, err := Pack(file, archive)
	require.NoError(t, err)
	outside := t.TempDir()
	store := filepath.Join(dir, "packages")
	require.NoError(t, os.Symlink(outside, store))
	_, err = Install(archive, digest, dir)
	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(outside, digest))
	require.NoError(t, os.Link(archive, filepath.Join(outside, digest)))
	require.Error(t, Uninstall(dir, digest, ""))
	require.NoError(t, os.Remove(store))
	require.NoError(t, os.Mkdir(store, 0o700))
	link := filepath.Join(store, digest)
	require.NoError(t, os.Symlink(archive, link))
	_, err = Install(archive, digest, dir)
	require.Error(t, err)
	_, err = Load(link)
	require.Error(t, err)
	backup := filepath.Join(outside, "backup.tar")
	require.Error(t, Uninstall(dir, digest, backup))
	require.NoFileExists(t, backup)
	require.NoError(t, os.Remove(link))
	_, err = Install(archive, digest, dir)
	require.NoError(t, err)
	alias := filepath.Join(outside, "alias")
	require.NoError(t, os.Symlink(dir, alias))
	existing := put(t, outside, "existing", "preserve me")
	require.NoError(t, os.Symlink(existing, backup))
	for _, dest := range []string{
		filepath.Join(dir, "backup"), filepath.Join(store, "backup"), filepath.Join(alias, "source", "backup"),
		filepath.Join(outside, "missing", "backup"), existing, backup,
	} {
		require.Error(t, Uninstall(dir, digest, dest), dest)
		require.NoError(t, Uninstall(dir, digest, ""))
	}
	data, err := os.ReadFile(existing)
	require.NoError(t, err)
	require.Equal(t, "preserve me", string(data))
	require.Error(t, Uninstall(dir, "../"+digest, ""))
	require.NoError(t, os.Remove(link))
	put(t, store, digest, "corrupt")
	require.ErrorContains(t, Uninstall(dir, digest, ""), "SHA-256 mismatch")
	require.ErrorContains(t, Uninstall(dir, digest, filepath.Join(outside, "new")), "SHA-256 mismatch")
	require.NoFileExists(t, filepath.Join(outside, "new"))
	require.FileExists(t, link)
}

func TestInvalidArchives(t *testing.T) {
	for _, tc := range []struct {
		name  string
		paths []string
		kind  byte
	}{
		{"traversal", []string{"lib/../../pwn.lua"}, tar.TypeReg},
		{"absolute", []string{"/lib/pwn.lua"}, tar.TypeReg},
		{"prompt traversal", []string{"prompts/../outside.md"}, tar.TypeReg},
		{"prompt subdirectory", []string{"prompts/sub/file.md"}, tar.TypeReg},
		{"prompt case alias", []string{"prompts/A.md", "prompts/a.md"}, tar.TypeReg},
		{"prompt symlink", []string{"prompts/file.md"}, tar.TypeSymlink},
		{"backslash", []string{`lib/..\pwn.lua`}, tar.TypeReg},
		{"symlink", []string{"lib/a.lua"}, tar.TypeSymlink},
		{"hardlink", []string{"lib/a.lua"}, tar.TypeLink},
		{"duplicate", []string{"plugin.lua"}, tar.TypeReg},
		{"case alias", []string{"lib/a.lua", "lib/A.lua"}, tar.TypeReg},
		{"unexpected file", []string{".env"}, tar.TypeReg},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data bytes.Buffer
			w := tar.NewWriter(&data)
			require.NoError(t, w.WriteHeader(&tar.Header{Name: "plugin.lua", Mode: 0o444, Typeflag: tar.TypeReg}))
			for _, name := range tc.paths {
				h := tar.Header{Name: name, Mode: 0o444, Typeflag: tc.kind}
				if tc.kind != tar.TypeReg {
					h.Linkname = "../../outside"
				}
				require.NoError(t, w.WriteHeader(&h))
			}
			require.NoError(t, w.Close())
			archive := put(t, t.TempDir(), "bad.tar", data.String())
			_, err := Verify(archive, fmt.Sprintf("%x", sha256.Sum256(data.Bytes())))
			require.Error(t, err)
		})
	}
}

func TestPackageLimits(t *testing.T) {
	dir := t.TempDir()
	file := put(t, dir, "plugin.lua", "")
	require.NoError(t, os.Truncate(file, maxBytes+1))
	_, err := Load(dir)
	require.ErrorContains(t, err, "bytes")
	require.NoError(t, os.Truncate(file, 1))
	for i := range maxFiles {
		put(t, dir, fmt.Sprintf("tests/%d.json", i), "")
	}
	_, err = Load(dir)
	require.ErrorContains(t, err, "files")
	archive := filepath.Join(t.TempDir(), "ci.tar")
	_, err = Pack(file, archive)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(archive, 0o600))
	info, err := os.Stat(archive)
	require.NoError(t, err)
	require.NoError(t, os.Truncate(archive, info.Size()+512))
	_, err = Verify(archive, "")
	require.ErrorContains(t, err, "trailing data")
	require.NoError(t, os.Truncate(archive, maxArchive+1))
	_, err = Verify(archive, "")
	require.ErrorContains(t, err, "at most")
}
