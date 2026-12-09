package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadPocketIDRejectsExtendedACL(t *testing.T) {
	for _, source := range []string{"YAML", "client_id", "client_secret"} {
		t.Run(source, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "pocket-id.yaml")
			aclPath := path
			id, secret := "id", "secret"
			if source != "YAML" {
				aclPath = filepath.Join(dir, "credential")
				require.NoError(t, os.WriteFile(aclPath, []byte("credential"), 0o600))
				ref := fmt.Sprintf("{file: %q}", aclPath)
				if source == "client_id" {
					id = ref
				} else {
					secret = ref
				}
			}
			data := fmt.Sprintf("issuer_url: https://id.example.test\nclient_id: %s\nclient_secret: %s\n", id, secret)
			require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
			output, err := exec.Command("/bin/chmod", "+a", "everyone deny write", aclPath).CombinedOutput()
			require.NoError(t, err, "%s", output)
			info, err := os.Stat(aclPath)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

			got, err := LoadPocketID(path)
			require.ErrorContains(t, err, "must not have an extended ACL")
			require.Zero(t, got)
		})
	}
}
