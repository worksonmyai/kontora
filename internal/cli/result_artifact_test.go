package cli

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/session"
)

func TestReportResultArtifact(t *testing.T) {
	inv := session.Invocation{Version: session.GraphResultVersion, ID: "inv-1", TicketID: "kon-test", Stage: "walkthrough",
		ResultPath: filepath.Join(t.TempDir(), "result.json"), Worktree: t.TempDir(), AllowOutputs: true}
	inv.ArtifactDir = inv.ResultPath + ".artifact"
	inv.ArtifactTitle = "Walkthrough"
	require.NoError(t, os.Mkdir(inv.ArtifactDir, 0o700))
	env := inv.Env()
	getenv := func(k string) string { return env[k] }
	var ack bytes.Buffer
	submit := func(raw string) error {
		ack.Reset()
		return ReportResult(inv.TicketID, "", strings.NewReader(raw), &ack, getenv)
	}
	const page = "<html>first</html>"
	const other = "<html>other</html>"
	payload := func(body string) string {
		return fmt.Sprintf(`{"outcome":"complete","summary":"Ready","outputs":{"documents":[{"title":"Walkthrough","path":"page.html","kind":"kontora-page-v1","sha256":"%x"}]}}`, sha256.Sum256([]byte(body)))
	}
	good := payload(page)
	checkout := filepath.Join(inv.Worktree, "page.html")
	scratch := filepath.Join(inv.ArtifactDir, "page.html")
	require.NoError(t, os.WriteFile(checkout, []byte(page), 0o600))
	require.ErrorContains(t, submit(good), "page.html", "must not fall back to the checkout")
	require.NoError(t, os.Symlink(checkout, scratch))
	require.ErrorContains(t, submit(good), "regular file")
	require.NoError(t, os.Remove(scratch))
	require.NoError(t, os.WriteFile(scratch, nil, 0o600))
	require.ErrorContains(t, submit(payload("")), "nonempty")
	require.NoError(t, os.Truncate(scratch, session.MaxCaptureBytes+1))
	require.ErrorContains(t, submit(good), "at most")
	require.NoError(t, os.WriteFile(scratch, []byte(page), 0o600))
	require.ErrorIs(t, submit(payload(other)), session.ErrCaptureMismatch)
	require.ErrorContains(t, submit(strings.Replace(good, "Walkthrough", "Other", 1)), "title")
	require.NoFileExists(t, inv.ResultPath)
	require.NoDirExists(t, session.CaptureDir(inv.ResultPath))
	require.Empty(t, ack.String())

	env[session.ArtifactDirEnvVar] = ""
	require.ErrorContains(t, submit(good), session.ArtifactTitleEnvVar)
	env[session.ArtifactTitleEnvVar] = ""
	require.ErrorContains(t, submit(good), "reserved")
	env[session.ArtifactDirEnvVar] = inv.ArtifactDir
	require.ErrorContains(t, submit(good), session.ArtifactTitleEnvVar)
	env[session.ArtifactTitleEnvVar] = inv.ArtifactTitle
	require.NoError(t, submit(good))
	require.Contains(t, ack.String(), `"captured_files":1`)
	result, err := session.ReadResult(inv.ResultPath, inv.Version)
	require.NoError(t, err)
	saved := filepath.Join(session.CaptureDir(inv.ResultPath), "documents-0")
	before, err := os.Stat(saved)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(scratch, []byte(other), 0o600))
	require.Error(t, submit(payload(other)))
	require.ErrorContains(t, submit(strings.Replace(good, "Ready", "Changed", 1)), "conflicting")
	require.NoError(t, os.RemoveAll(inv.ArtifactDir))
	require.NoError(t, submit(good), "replay must not need scratch files")
	after, err := os.Stat(saved)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after))
	files, err := session.VerifyArtifact(inv, result.Outputs)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, result.Outputs.Documents[0].SHA256, files[0].SHA256)
	require.Equal(t, int64(len(page)), files[0].Size)

	require.NoError(t, os.RemoveAll(session.CaptureDir(inv.ResultPath)))
	require.NoError(t, os.Mkdir(inv.ArtifactDir, 0o700))
	require.NoError(t, os.WriteFile(scratch, []byte(page), 0o600))
	require.Error(t, submit(good), "cannot replace a lost published capture")
	require.NoDirExists(t, session.CaptureDir(inv.ResultPath))
}
