package config

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadPeerToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(ServerTokenEnvVar, "web-login")
	t.Setenv("KONTORA_TOKEN", "cli-login")
	path := filepath.Join(home, "peer")
	for _, tc := range []struct{ name, path, data, wantErr string }{
		{"absolute", path, "peer-secret", ""},
		{"home", "~/peer", " \tpeer-secret\r\n", ""},
		{"relative", "peer", "peer-secret", "absolute"},
		{"missing", "~/missing", "", "no such file"},
		{"directory", home, "", "regular file"},
		{"empty", path, "\n", "empty"},
		{"two lines", path, "peer-secret\nsecond", "printable ASCII"},
		{"oversized", path, strings.Repeat("a", maxWebTokenFileSize+1), "8 KiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, []byte(tc.data), 0o600))
			got, err := ReadPeerToken(tc.path)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.NotContains(t, err.Error(), "peer-secret")
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "peer-secret", got)
		})
	}
}

func TestResolveWebToken(t *testing.T) {
	for _, tc := range []struct {
		name, fixture, data, override, want, wantErr string
		disabled                                     bool
	}{
		{name: "literal", want: "literal-token"},
		{name: "trimmed file", fixture: "regular", data: " \tfile-token\r\n", want: "file-token"},
		{name: "maximum size", fixture: "regular", data: strings.Repeat("a", maxWebTokenFileSize), want: strings.Repeat("a", maxWebTokenFileSize)},
		{name: "oversized", fixture: "regular", data: strings.Repeat("a", maxWebTokenFileSize+1), wantErr: "at most 8 KiB"},
		{name: "empty", fixture: "regular", wantErr: "is empty"},
		{name: "whitespace only", fixture: "regular", data: "\t\r\n ", wantErr: "is empty"},
		{name: "space", fixture: "regular", data: "file-token with space", wantErr: "printable ASCII"},
		{name: "newline", fixture: "regular", data: "file-token\ncontinued", wantErr: "printable ASCII"},
		{name: "invalid byte", fixture: "regular", data: "file-token\xff", wantErr: "printable ASCII"},
		{name: "non-ASCII", fixture: "regular", data: "file-tokené", wantErr: "printable ASCII"},
		{name: "missing", fixture: "missing", wantErr: "no such file"},
		{name: "not traversable", fixture: "blocked", wantErr: "not a directory"},
		{name: "unreadable", fixture: "unreadable", wantErr: "permission denied"},
		{name: "directory", fixture: "directory", wantErr: "regular file"},
		{name: "FIFO", fixture: "fifo", wantErr: "regular file"},
		{name: "symlink", fixture: "symlink", data: "file-token", want: "file-token"},
		{name: "symlink to FIFO", fixture: "symlink-to-fifo", wantErr: "regular file"},
		{name: "override skips file", fixture: "missing", override: "env-token", want: "env-token"},
		{name: "invalid override", fixture: "missing", override: "env-token\nsecret", wantErr: ServerTokenEnvVar + " contains an invalid HTTP header character"},
		{name: "disabled listener skips file", fixture: "missing", disabled: true},
		{name: "nonabsolute home", fixture: "relative", wantErr: "path must resolve to an absolute path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := WebTokenSource{Literal: "literal-token"}
			if tc.fixture != "" {
				home := t.TempDir()
				t.Setenv("HOME", home)
				path := filepath.Join(home, "secret")
				source = WebTokenSource{File: "~/secret"}
				switch tc.fixture {
				case "regular":
					require.NoError(t, os.WriteFile(path, []byte(tc.data), 0o600))
				case "blocked":
					require.NoError(t, os.WriteFile(path, nil, 0o600))
					source.File += "/token"
				case "unreadable":
					if os.Geteuid() == 0 {
						t.Skip("root can read files regardless of mode")
					}
					require.NoError(t, os.WriteFile(path, []byte("file-token"), 0))
				case "directory":
					require.NoError(t, os.Mkdir(path, 0o700))
				case "fifo":
					require.NoError(t, syscall.Mkfifo(path, 0o600))
				case "symlink", "symlink-to-fifo":
					target := filepath.Join(t.TempDir(), "mounted-secret")
					if tc.fixture == "symlink" {
						require.NoError(t, os.WriteFile(target, []byte(tc.data), 0o600))
					} else {
						require.NoError(t, syscall.Mkfifo(target, 0o600))
					}
					require.NoError(t, os.Symlink(target, path))
				case "relative":
					t.Setenv("HOME", "relative-home")
				}
			}
			got, err := (Web{Enabled: new(!tc.disabled), Token: source}).ResolveToken(tc.override)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.NotContains(t, err.Error(), "file-token")
				assert.NotContains(t, err.Error(), "env-token")
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
