package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/session"
)

func TestReportResultCapturesReportedFiles(t *testing.T) {
	var shot bytes.Buffer
	require.NoError(t, png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	sum := sha256.Sum256(shot.Bytes())
	digest := hex.EncodeToString(sum[:])
	outside := filepath.Join(t.TempDir(), "secret.txt")
	require.NoError(t, os.WriteFile(outside, []byte("not in the worktree"), 0o600))
	for _, tc := range []struct {
		name     string
		outputs  string
		worktree bool
		captured []string
		err      string
	}{
		{"artifact and document", `{"artifacts":[{"name":"Shot","path":"out/shot.png","sha256":"` + digest + `"}],"documents":[{"title":"Report","path":"docs/report.md"}]}`, true, []string{"artifacts-0", "documents-0"}, ""},
		{"graph review preserves output indexes", `{"artifacts":[{"name":"Remote","url":"https://example.test/remote"},{"name":"Before","path":"out/shot.png","media_type":"image/png"},{"name":"After","path":"out/after.png","media_type":"image/png"}],"documents":[{"title":"Review","kind":"review","path":"docs/report.md"}]}`, true, []string{"artifacts-1", "artifacts-2", "documents-0"}, ""},
		{"URL is never read", `{"documents":[{"title":"Remote","url":"https://docs.example.test/report"}]}`, true, nil, ""},
		{"missing and directory stay references", `{"documents":[{"title":"Gone","path":"docs/gone.md"},{"title":"Dir","path":"docs"}]}`, true, nil, ""},
		{"symlink out of the worktree", `{"documents":[{"title":"Link","path":"escape.txt"}]}`, true, nil, ""},
		{"declared digest mismatch refuses the result", `{"artifacts":[{"name":"Shot","path":"out/shot.png","sha256":"` + strings.Repeat("0", 64) + `"}]}`, true, nil, "does not match"},
		{"no worktree from an older daemon", `{"documents":[{"title":"Report","path":"docs/report.md"}]}`, false, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wt := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(wt, "out"), 0o700))
			require.NoError(t, os.MkdirAll(filepath.Join(wt, "docs"), 0o700))
			for _, name := range []string{"shot.png", "after.png"} {
				require.NoError(t, os.WriteFile(filepath.Join(wt, "out", name), shot.Bytes(), 0o600))
			}
			require.NoError(t, os.WriteFile(filepath.Join(wt, "docs", "report.md"), []byte("# Report\n"), 0o600))
			require.NoError(t, os.Symlink(outside, filepath.Join(wt, "escape.txt")))
			inv := waitInvocation(t)
			inv.Version, inv.AllowOutputs = session.GraphResultVersion, true
			if tc.worktree {
				inv.Worktree = wt
			}
			env := inv.Env()
			getenv := func(k string) string { return env[k] }
			payload := `{"outcome":"complete","summary":"Done","outputs":` + tc.outputs + `}`
			var out bytes.Buffer
			err := ReportResult(inv.TicketID, "", strings.NewReader(payload), &out, getenv)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				assert.NoFileExists(t, inv.ResultPath)
				return
			}
			require.NoError(t, err)
			result, err := session.ReadResult(inv.ResultPath, inv.Version)
			require.NoError(t, err)
			// The worktree disappears before the daemon reads the result.
			require.NoError(t, os.RemoveAll(wt))
			captures, err := session.ReadCaptures(inv, result.Outputs)
			require.NoError(t, err)
			var ids []string
			for _, c := range captures {
				ids = append(ids, c.ID)
				p, err := session.CapturePath(inv.ResultPath, c)
				require.NoError(t, err)
				assert.NotContains(t, p, wt)
			}
			assert.Equal(t, tc.captured, ids)
			if len(tc.captured) > 0 {
				markdown, images, err := session.ReviewFiles(inv.ResultPath, result.Outputs, captures)
				require.NoError(t, err)
				assert.Equal(t, "documents-0", markdown)
				assert.Equal(t, tc.captured[:len(tc.captured)-1], images)
				assert.Equal(t, digest, captures[0].SHA256)
				assert.Equal(t, "image/png", captures[0].MediaType)
				assert.Contains(t, out.String(), fmt.Sprintf(`"captured_files":%d`, len(tc.captured)))
				// Changed bytes after acceptance are never returned.
				require.NoError(t, os.WriteFile(filepath.Join(session.CaptureDir(inv.ResultPath), "documents-0"), []byte("# Edited\n"), 0o600))
				_, err = session.ReadCaptures(inv, result.Outputs)
				require.Error(t, err)
			}
		})
	}
}

func TestReportResultResubmissionKeepsTheFirstCapture(t *testing.T) {
	wt := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(wt, "report.md"), []byte("first"), 0o600))
	inv := waitInvocation(t)
	inv.Version, inv.AllowOutputs, inv.Worktree = session.GraphResultVersion, true, wt
	env := inv.Env()
	getenv := func(k string) string { return env[k] }
	payload := `{"outcome":"complete","summary":"Done","outputs":{"documents":[{"title":"Report","path":"report.md"}]}}`
	require.NoError(t, ReportResult(inv.TicketID, "", strings.NewReader(payload), &bytes.Buffer{}, getenv))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "report.md"), []byte("second"), 0o600))
	require.NoError(t, ReportResult(inv.TicketID, "", strings.NewReader(payload), &bytes.Buffer{}, getenv))
	result, err := session.ReadResult(inv.ResultPath, inv.Version)
	require.NoError(t, err)
	captures, err := session.ReadCaptures(inv, result.Outputs)
	require.NoError(t, err)
	require.Len(t, captures, 1)
	data, err := os.ReadFile(filepath.Join(session.CaptureDir(inv.ResultPath), captures[0].ID))
	require.NoError(t, err)
	assert.Equal(t, "first", string(data), "the accepted capture keeps the reported bytes")

	other := inv
	other.ID = "inv-other"
	_, err = session.ReadCaptures(other, result.Outputs)
	require.Error(t, err, "a capture belongs to one invocation")
}
