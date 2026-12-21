package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadReviewStage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review.json")
	_, err := ReadReviewStage(path)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, (ReviewStage{Markdown: "review.md"}).Write(path))
	out, ref, err := ReadReviewStageWithRef(path)
	require.NoError(t, err)
	require.Nil(t, ref)
	require.Empty(t, out.Artifacts)
	inv := Invocation{ID: "launch", ResultPath: path, Worktree: t.TempDir()}
	require.NoError(t, os.WriteFile(filepath.Join(inv.Worktree, "review.md"), []byte("# Final report"), 0o600))
	n, err := CaptureOutputs(inv, out)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	accepted, err := ReadReviewStage(path)
	require.NoError(t, err)
	captures, err := ReadCaptures(inv, accepted)
	require.NoError(t, err)
	require.Len(t, captures, 1)
	require.Equal(t, "documents-0", captures[0].ID)
}

func TestReadReviewStageRejectsInvalidManifest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review.json")
	for _, data := range []string{
		`{}`, `{"markdown":"../outside"}`, `{"markdown":"review.md","images":["/escape.png"]}`,
		`{"markdown":"review.md","images":["a","b","c","d","e"]}`,
		`{"markdown":"review.md","external":{"repo":"https://github.com/x/y","pr":1}}`,
		`{"markdown":"review.md","external":{"repo":"x/y"}}`,
		`{"markdown":"review.md","pull_request":{}}`, `{"markdown":"a","markdown":"b"}`,
		`{"markdown":"review.md"}{}`, `{"markdown":"review.md"}` + strings.Repeat(" ", maxReviewManifestBytes),
	} {
		require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
		out, ref, err := ReadReviewStageWithRef(path)
		require.Error(t, err, data)
		require.Nil(t, out)
		require.Nil(t, ref)
	}
	link := path + ".link"
	require.NoError(t, os.Symlink(path, link))
	_, err := ReadReviewStage(link)
	require.ErrorContains(t, err, "not a regular file")
}
