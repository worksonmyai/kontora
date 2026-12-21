package session

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/runoutput"
)

func TestReviewFiles(t *testing.T) {
	var img bytes.Buffer
	require.NoError(t, png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 1, 1))))
	for _, tc := range []struct {
		name          string
		text, picture []byte
		count         int
		valid         bool
	}{
		{"at limits", bytes.Repeat([]byte("x"), MaxReviewMarkdown), img.Bytes(), 4, true},
		{"large document", bytes.Repeat([]byte("x"), MaxReviewMarkdown+1), nil, 0, false},
		{"missing image", []byte("text"), nil, 1, false},
		{"fake PNG", []byte("text"), []byte("html"), 1, false},
		{"too many", []byte("text"), img.Bytes(), 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv := Invocation{ID: "launch", Worktree: t.TempDir(), ResultPath: filepath.Join(t.TempDir(), "result.json")}
			require.NoError(t, os.WriteFile(filepath.Join(inv.Worktree, "report.md"), tc.text, 0600))
			if tc.picture != nil {
				require.NoError(t, os.WriteFile(filepath.Join(inv.Worktree, "shot.png"), tc.picture, 0600))
			}
			out := &runoutput.Outputs{Documents: []runoutput.Document{{Path: "report.md", Title: "Report"}}}
			for range tc.count {
				out.Artifacts = append(out.Artifacts, runoutput.Artifact{Name: "shot", Path: "shot.png"})
			}
			_, err := CaptureOutputs(inv, out)
			require.NoError(t, err)
			caps, err := ReadCaptures(inv, out)
			require.NoError(t, err)
			id, images, err := ReviewFiles(inv.ResultPath, out, caps)
			if !tc.valid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "documents-0", id)
			require.Equal(t, []string{"artifacts-0", "artifacts-1", "artifacts-2", "artifacts-3"}, images)
		})
	}
}
