package packagefs

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const sharedLua = `return "shared"`

func pin(target, path, source string) string {
	return fmt.Sprintf(`%q:{"path":%q,"sha256":"%x"}`, target, path, sha256.Sum256([]byte(source)))
}

func libraries(pins ...string) string {
	return `{"libraries":{` + strings.Join(pins, ",") + `}}`
}

func TestPinnedDependenciesLifecycle(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	manifest := libraries(pin("lib/ci/check.lua", "deps/shared.lua", sharedLua), pin("lib/value.lua", "deps/v1/value.lua", "return 1")) + "\n"
	put(t, source, "dependencies.json", manifest)
	put(t, source, "plugin.lua", `return require('ci.check')`)
	put(t, source, "deps/shared.lua", sharedLua)
	put(t, source, "deps/v1/value.lua", "return 1")
	put(t, source, "lib/local.lua", "return 2")
	before, err := Load(source)
	require.NoError(t, err)
	require.Equal(t, map[string][]byte{
		"plugin.lua": []byte(`return require('ci.check')`), "dependencies.json": []byte(manifest),
		"lib/ci/check.lua": []byte(sharedLua), "lib/value.lua": []byte("return 1"), "lib/local.lua": []byte("return 2"),
	}, before.Files)
	archive := filepath.Join(dir, "ci.tar")
	digest, err := Pack(source, archive)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("%x", before.Digest), digest)
	require.NoFileExists(t, filepath.Join(source, "lib/ci/check.lua"))
	put(t, source, "deps/shared.lua", "return false")
	_, err = Load(source)
	require.ErrorContains(t, err, "SHA-256 mismatch")
	verified, err := Verify(archive, digest)
	require.NoError(t, err)
	require.Equal(t, digest, verified)
	path, err := Install(archive, digest, dir)
	require.NoError(t, err)
	installed := filepath.Join(dir, path)
	after, err := Load(installed)
	require.NoError(t, err)
	require.Equal(t, before, after)
	again, err := Pack(installed, filepath.Join(dir, "repacked.tar"))
	require.NoError(t, err)
	require.Equal(t, digest, again)
}

func TestRejectedDependencyManifest(t *testing.T) {
	first := pin("lib/a.lua", "deps/in.lua", sharedLua)
	valid := libraries(first)
	for _, tc := range []struct{ name, manifest, extra, want string }{
		{"missing manifest", "", "", "unlisted"},
		{"missing libraries", `{}`, "", "libraries"},
		{"null libraries", `{"libraries":null}`, "", "libraries"},
		{"wrong shape", `{"libraries":[]}`, "", "libraries"},
		{"empty", libraries(), "", "libraries"},
		{"extra field", strings.Replace(valid, `"path":`, `"url":"file:///outside","path":`, 1), "", "url"},
		{"wrong case", strings.Replace(valid, `"path"`, `"Path"`, 1), "", "Path"},
		{"trailing data", valid + `{}`, "", "dependencies.json"},
		{"duplicate member", strings.Replace(valid, `"path":`, `"p\u0061th":"deps/in.lua","path":`, 1), "", "duplicate"},
		{"duplicate library", libraries(first, first), "", "duplicate"},
		{"duplicate input", libraries(first, pin("lib/b.lua", "deps/in.lua", sharedLua)), "", "duplicate"},
		{"case alias", libraries(first, pin("lib/A.lua", "deps/other.lua", sharedLua)), "deps/other.lua", "duplicate"},
		{"unlisted", valid, "deps/other.lua", "unlisted"},
		{"missing", libraries(pin("lib/a.lua", "deps/other.lua", sharedLua)), "", "missing"},
		{"changed", libraries(pin("lib/a.lua", "deps/in.lua", "return 0")), "", "SHA-256 mismatch"},
		{"invalid digest", libraries(`"lib/a.lua":{"path":"deps/in.lua","sha256":"xyz"}`), "", "SHA-256"},
		{"missing digest", libraries(`"lib/a.lua":{"path":"deps/in.lua"}`), "", "SHA-256"},
		{"collision", valid, "lib/a.lua", "duplicate"},
		{"case collision", valid, "lib/A.lua", "duplicate"},
		{"directory collision", valid, "lib/a.lua/b.lua", "duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := t.TempDir()
			put(t, source, "plugin.lua", "return {}")
			put(t, source, "deps/in.lua", sharedLua)
			if tc.manifest != "" {
				put(t, source, "dependencies.json", tc.manifest)
			}
			if tc.extra != "" {
				put(t, source, tc.extra, sharedLua)
			}
			rejectDependency(t, source, tc.want)
		})
	}
}

func rejectDependency(t *testing.T, source, want string) {
	t.Helper()
	_, err := Load(source)
	require.ErrorContains(t, err, want)
	archive := filepath.Join(t.TempDir(), "failed.tar")
	_, err = Pack(source, archive)
	require.ErrorContains(t, err, want)
	require.NoFileExists(t, archive)
}

func TestDependencyPaths(t *testing.T) {
	source := t.TempDir()
	put(t, source, "plugin.lua", "return {}")
	put(t, source, "deps/in.lua", sharedLua)
	for _, path := range []string{"../outside.lua", "/deps/in.lua", `deps\in.lua`, "deps/../in.lua", "deps//in.lua", "deps/module.so", "lib/in.lua", "https://example.org/in.lua"} {
		put(t, source, "dependencies.json", libraries(pin("lib/a.lua", path, sharedLua)))
		rejectDependency(t, source, "invalid dependency path")
	}
	for _, target := range []string{"plugin.lua", "deps/out.lua", "tests/out.lua", "lib/../out.lua", "lib/out.so", "lib/kontora.lua", "lib/a.b.lua", "lib/" + strings.Repeat("a", 97) + ".lua"} {
		put(t, source, "dependencies.json", libraries(pin(target, "deps/in.lua", sharedLua)))
		rejectDependency(t, source, "invalid library target")
	}
}

func TestDependencyFileTypes(t *testing.T) {
	for _, name := range []string{"dependencies.json", "deps", "deps/in.lua"} {
		t.Run(name, func(t *testing.T) {
			source := t.TempDir()
			put(t, source, "plugin.lua", "return {}")
			put(t, source, "deps/in.lua", sharedLua)
			put(t, source, "dependencies.json", libraries(pin("lib/a.lua", "deps/in.lua", sharedLua)))
			path := filepath.Join(source, name)
			outside := filepath.Join(t.TempDir(), "outside")
			require.NoError(t, os.Rename(path, outside))
			require.NoError(t, os.Symlink(outside, path))
			rejectDependency(t, source, "symlink")
			require.NoError(t, os.Remove(path))
			if name != "deps" {
				require.NoError(t, os.Link(outside, path))
				rejectDependency(t, source, "hard link")
				require.NoError(t, os.Remove(path))
			}
			require.NoError(t, unix.Mkfifo(path, 0o600))
			rejectDependency(t, source, "regular file")
		})
	}
}

func TestPackedDependencyValidation(t *testing.T) {
	first := pin("lib/a.lua", "deps/in.lua", sharedLua)
	for _, tc := range []struct{ name, manifest, file, want string }{
		{"tampered module", libraries(pin("lib/a.lua", "deps/in.lua", "return false")), "lib/a.lua", "SHA-256 mismatch"},
		{"missing module", libraries(first), "", "missing dependency"},
		{"directory collision", libraries(first), "lib/a.lua/nested.lua", "duplicate package path"},
		{"unresolved", libraries(first), "deps/in.lua", "missing dependency"},
		{"unlisted input", "", "deps/in.lua", "dependency input"},
		{"duplicate input", libraries(first, pin("lib/b.lua", "deps/IN.lua", sharedLua)), "lib/a.lua", "duplicate"},
		{"unsafe input", libraries(pin("lib/a.lua", "../in.lua", sharedLua)), "lib/a.lua", "invalid dependency path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string][]byte{"plugin.lua": []byte("return {}")}
			if tc.manifest != "" {
				files["dependencies.json"] = []byte(tc.manifest)
			}
			if tc.file != "" {
				files[tc.file] = []byte(sharedLua)
			}
			var archive bytes.Buffer
			require.NoError(t, writeArchive(&archive, files))
			digest := fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))
			dir := t.TempDir()
			path := put(t, dir, "bad.tar", archive.String())
			_, err := Verify(path, digest)
			require.ErrorContains(t, err, tc.want)
			_, err = Install(path, digest, dir)
			require.ErrorContains(t, err, tc.want)
			require.NoDirExists(t, filepath.Join(dir, "packages"))
			installed := put(t, dir, "packages/"+digest, archive.String())
			_, err = Load(installed)
			require.ErrorContains(t, err, tc.want)
		})
	}
}
