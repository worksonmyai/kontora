package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadPocketID(t *testing.T) {
	dir := t.TempDir()
	idFile, secretFile := filepath.Join(dir, "id"), filepath.Join(dir, "secret")
	require.NoError(t, os.WriteFile(idFile, []byte("client-id\r\n"), 0o400))
	require.NoError(t, os.WriteFile(secretFile, []byte("client-secret\n"), 0o600))
	const issuer = "https://id.example.test:8443/path"
	for _, tc := range []struct{ name, id, secret string }{
		{"scalars", `"client-id"`, `"client-secret"`},
		{"two files", fmt.Sprintf("{file: %q}", idFile), fmt.Sprintf("{file: %q}", secretFile)},
		{"mixed", `"client-id"`, fmt.Sprintf("{file: %q}", secretFile)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pocket-id.yaml")
			data := fmt.Sprintf("issuer_url: %s\nclient_id: %s\nclient_secret: %s\n", issuer, tc.id, tc.secret)
			require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
			got, err := LoadPocketID(path)
			require.NoError(t, err)
			require.Equal(t, PocketID{IssuerURL: issuer, ClientID: "client-id", ClientSecret: "client-secret"}, got)
		})
	}
}

func TestLoadPocketIDInvalidYAML(t *testing.T) {
	const marker = "PRIVATE-CONTENT-DO-NOT-LOG"
	const prefix = "issuer_url: https://id.example.test\nclient_id: " + marker + "\n"
	for _, tc := range []struct{ name, yaml, want string }{
		{"empty", "", "YAML mapping"},
		{"syntax", marker + ": [\n", "YAML mapping"},
		{"sequence", "- " + marker, "YAML mapping"},
		{"trailing document", prefix + "client_secret: " + marker + "\n---\n{}\n", "one YAML document"},
		{"unknown field", prefix + "client_secret: s\n" + marker + ": s\n", "unknown field"},
		{"duplicate field", prefix + "client_secret: s\nclient_id: " + marker + "\n", "duplicate client_id"},
		{"missing field", prefix, "set issuer_url, client_id and client_secret"},
		{"invalid issuer", "issuer_url: https://[" + marker + "\n" + "client_id: i\nclient_secret: s\n", "HTTPS URL"},
		{"http issuer", "issuer_url: http://" + marker + "\nclient_id: i\nclient_secret: s\n", "HTTPS URL"},
		{"issuer user info", "issuer_url: https://" + marker + "@id.example.test\nclient_id: i\nclient_secret: s\n", "HTTPS URL"},
		{"issuer query", "issuer_url: https://id.example.test?" + marker + "\nclient_id: i\nclient_secret: s\n", "HTTPS URL"},
		{"issuer fragment", "issuer_url: https://id.example.test#" + marker + "\nclient_id: i\nclient_secret: s\n", "HTTPS URL"},
		{"empty credential", prefix + "client_secret: ' '\n", "one nonempty line"},
		{"null credential", prefix + "client_secret: null\n", "expected a string"},
		{"multiline credential", prefix + `client_secret: "first\nsecond"` + "\n", "one nonempty line"},
		{"Unicode line separator", prefix + `client_secret: "first\u2028second"` + "\n", "one nonempty line"},
		{"duplicate file key", prefix + "client_secret: {file: /a, file: /b}\n", "one file key"},
		{"unknown file key", prefix + "client_secret: {" + marker + ": /a}\n", "one file key"},
		{"relative reference", prefix + "client_secret: {file: " + marker + "}\n", "path must be absolute"},
		{"credential alias", "issuer_url: https://id.example.test\nclient_id: &cred " + marker + "\nclient_secret: *cred\n", "expected a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pocket-id.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.yaml), 0o600))
			got, err := LoadPocketID(path)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), marker)
			require.Zero(t, got)
		})
	}
}

func TestLoadPocketIDFileChecks(t *testing.T) {
	const marker = "PRIVATE-CONTENT-DO-NOT-LOG"
	for _, tc := range []struct {
		name, want string
		create     func(*testing.T, string)
	}{
		{"missing", "could not read file", func(*testing.T, string) {}},
		{"directory", "regular file", func(t *testing.T, p string) { require.NoError(t, os.Mkdir(p, 0o700)) }},
		{"symlink", "regular file", func(t *testing.T, p string) {
			target := filepath.Join(t.TempDir(), "target")
			require.NoError(t, os.WriteFile(target, []byte(marker), 0o600))
			require.NoError(t, os.Symlink(target, p))
		}},
		{"FIFO", "regular file", func(t *testing.T, p string) { require.NoError(t, syscall.Mkfifo(p, 0o600)) }},
		{"group-readable", "no group or other permissions", func(t *testing.T, p string) {
			require.NoError(t, os.WriteFile(p, []byte(marker), 0o600))
			require.NoError(t, os.Chmod(p, 0o640))
		}},
		{"other-readable", "no group or other permissions", func(t *testing.T, p string) {
			require.NoError(t, os.WriteFile(p, []byte(marker), 0o600))
			require.NoError(t, os.Chmod(p, 0o604))
		}},
		{"owner-unreadable", "owner-readable", func(t *testing.T, p string) {
			require.NoError(t, os.WriteFile(p, []byte(marker), 0o200))
		}},
		{"oversized", "at most", func(t *testing.T, p string) {
			require.NoError(t, os.WriteFile(p, []byte(strings.Repeat(marker, 3000)), 0o600))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), marker)
			tc.create(t, path)
			got, err := LoadPocketID(path)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), marker)
			require.Zero(t, got)

			configPath := filepath.Join(t.TempDir(), "pocket-id.yaml")
			data := fmt.Sprintf("issuer_url: https://id.example.test\nclient_id: id\nclient_secret: {file: %q}\n", path)
			require.NoError(t, os.WriteFile(configPath, []byte(data), 0o600))
			got, err = LoadPocketID(configPath)
			require.ErrorContains(t, err, "client_secret")
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), marker)
			require.Zero(t, got)
		})
	}
	_, err := LoadPocketID("relative.yaml")
	require.ErrorContains(t, err, "path must be absolute")
}

func TestLoadPocketIDCredentialFileLine(t *testing.T) {
	dir := t.TempDir()
	path, secret := filepath.Join(dir, "pocket-id.yaml"), filepath.Join(dir, "secret")
	data := fmt.Sprintf("issuer_url: https://id.example.test\nclient_id: id\nclient_secret: {file: %q}\n", secret)
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	for _, tc := range []struct {
		name, value, want string
	}{
		{"no final newline", "private", "private"},
		{"preserve spaces", " private \n", " private "},
		{"blank", "  \r\n", ""},
		{"extra newline", "private\n\n", ""},
		{"two lines", "private\nsecond", ""},
		{"control byte", "private\x00", ""},
		{"Unicode paragraph separator", "private\u2029second", ""},
		{"invalid UTF-8", "private\xff", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(secret, []byte(tc.value), 0o600))
			got, err := LoadPocketID(path)
			if tc.want == "" {
				require.ErrorContains(t, err, "one nonempty line")
				require.NotContains(t, err.Error(), "private")
				require.Zero(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got.ClientSecret)
		})
	}
}
