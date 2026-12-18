package packagefs

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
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
	require.NoError(t, os.Remove(store))
	require.NoError(t, os.Mkdir(store, 0o700))
	link := filepath.Join(store, digest)
	require.NoError(t, os.Symlink(archive, link))
	_, err = Install(archive, digest, dir)
	require.Error(t, err)
	_, err = Load(link)
	require.Error(t, err)
}

func TestInvalidArchives(t *testing.T) {
	for _, tc := range []struct {
		name  string
		paths []string
		kind  byte
	}{
		{"traversal", []string{"lib/../../pwn.lua"}, tar.TypeReg},
		{"absolute", []string{"/lib/pwn.lua"}, tar.TypeReg},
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
