package session

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/runoutput"
)

func artifactResultFixture(t *testing.T) (Invocation, Result) {
	t.Helper()
	inv := Invocation{Version: GraphResultVersion, ID: "inv-1", TicketID: "kon-test", Stage: "walkthrough",
		ResultPath: filepath.Join(t.TempDir(), "result.json"), Worktree: t.TempDir(), AllowOutputs: true}
	inv.ArtifactDir = inv.ResultPath + ".artifact"
	inv.ArtifactTitle = "Walkthrough"
	require.NoError(t, os.Mkdir(inv.ArtifactDir, 0o700))
	page := []byte("<html>page</html>")
	require.NoError(t, os.WriteFile(filepath.Join(inv.ArtifactDir, "page.html"), page, 0o600))
	doc := runoutput.Document{Title: "Walkthrough", Kind: "kontora-page-v1", Path: "page.html", SHA256: fmt.Sprintf("%x", sha256.Sum256(page))}
	return inv, Result{Outcome: "complete", Summary: "Ready", Outputs: &runoutput.Outputs{Documents: []runoutput.Document{doc}}}
}

func TestArtifactResultContract(t *testing.T) {
	inv, result := artifactResultFixture(t)
	env := inv.Env()
	read := func() (Invocation, error) { return InvocationFromEnv(func(k string) string { return env[k] }) }
	got, err := read()
	require.NoError(t, err)
	require.Equal(t, inv.Worktree, got.Worktree)
	require.Equal(t, inv.ArtifactDir, got.ArtifactDir)
	require.Equal(t, inv.ArtifactTitle, got.ArtifactTitle)
	require.NoError(t, ValidateInvocationResult(result, got))
	for _, bad := range []string{"", " ", " leading", "two\nlines", "nul\x00", "\xff"} {
		env[ArtifactTitleEnvVar] = bad
		_, err := read()
		require.ErrorContains(t, err, ArtifactTitleEnvVar)
	}
	env[ArtifactTitleEnvVar] = inv.ArtifactTitle
	for _, bad := range []string{"relative", inv.Worktree, inv.ResultPath + ".other"} {
		env[ArtifactDirEnvVar] = bad
		_, err := read()
		require.ErrorContains(t, err, ArtifactDirEnvVar)
	}
	for name, change := range map[string]func(*Invocation, *Result){
		"version":    func(i *Invocation, _ *Result) { i.Version = WaitResultVersion },
		"exit code":  func(i *Invocation, _ *Result) { i.ExitCodeCompletion = true },
		"no outputs": func(_ *Invocation, r *Result) { r.Outputs = nil },
		"extra delivery": func(_ *Invocation, r *Result) {
			r.Outputs.Issues = []runoutput.Issue{{Title: "issue", URL: "https://example.test/1"}}
		},
		"second page": func(_ *Invocation, r *Result) {
			r.Outputs.Documents = append(r.Outputs.Documents, r.Outputs.Documents[0])
		},
		"wrong title":    func(_ *Invocation, r *Result) { r.Outputs.Documents[0].Title = "walkthrough" },
		"missing title":  func(i *Invocation, _ *Result) { i.ArtifactTitle = "" },
		"wrong kind":     func(_ *Invocation, r *Result) { r.Outputs.Documents[0].Kind = "review" },
		"wrong path":     func(_ *Invocation, r *Result) { r.Outputs.Documents[0].Path = "other.html" },
		"missing digest": func(_ *Invocation, r *Result) { r.Outputs.Documents[0].SHA256 = "" },
		"invalid digest": func(_ *Invocation, r *Result) { r.Outputs.Documents[0].SHA256 = strings.Repeat("z", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			i, r := inv, result
			r.Outputs = result.Outputs.Clone()
			change(&i, &r)
			require.Error(t, ValidateInvocationResult(r, i))
		})
	}
}

func TestArtifactCaptureConcurrentSubmissions(t *testing.T) {
	inv, result := artifactResultFixture(t)
	start := make(chan struct{})
	winners := make(chan *runoutput.Outputs, 8)
	for i := range cap(winners) {
		go func() {
			out := result.Outputs.Clone()
			// Use distinct spellings of the same digest, all valid for this title.
			sum := out.Documents[0].SHA256
			out.Documents[0].SHA256 = strings.ToUpper(sum[:i*8]) + sum[i*8:]
			<-start
			if _, err := CaptureOutputs(inv, out); err != nil {
				out = nil
			}
			winners <- out
		}()
	}
	close(start)
	var accepted []*runoutput.Outputs
	for range cap(winners) {
		if out := <-winners; out != nil {
			accepted = append(accepted, out)
		}
	}
	require.Len(t, accepted, 1)
	_, err := VerifyArtifact(inv, accepted[0])
	require.NoError(t, err)
}

func TestVerifyArtifactReplay(t *testing.T) {
	inv, result := artifactResultFixture(t)
	out := result.Outputs
	_, err := VerifyArtifact(inv, out)
	require.Error(t, err)
	_, err = CaptureOutputs(inv, out)
	require.NoError(t, err)
	// Simulate an interruption after installing the capture but before linking the result.
	other := out.Clone()
	other.Documents[0].Title = "Different"
	_, err = CaptureOutputs(inv, other)
	require.Error(t, err)
	require.NoError(t, os.RemoveAll(inv.ArtifactDir))
	_, err = CaptureOutputs(inv, out)
	require.NoError(t, err)
	wrong := inv
	wrong.ArtifactTitle = "Other"
	_, err = VerifyArtifact(wrong, out)
	require.ErrorContains(t, err, "title")
	wrong = inv
	wrong.ID = "inv-2"
	_, err = VerifyArtifact(wrong, out)
	require.Error(t, err)
	dir := CaptureDir(inv.ResultPath)
	manifest, err := readCaptureManifest(dir)
	require.NoError(t, err)
	file := filepath.Join(dir, manifest.Files[0].ID)
	require.NoError(t, os.WriteFile(file, []byte("<html>fake</html>"), 0o600))
	_, err = VerifyArtifact(inv, out)
	require.Error(t, err)
	// A matching forged file/manifest pair still contradicts the report digest.
	manifest.Files[0].SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("<html>fake</html>")))
	require.NoError(t, os.Remove(filepath.Join(dir, captureManifestName)))
	require.NoError(t, writeCaptureManifest(dir, manifest))
	_, err = VerifyArtifact(inv, out)
	require.Error(t, err)
	require.NoError(t, os.Remove(file))
	require.NoError(t, os.WriteFile(file, []byte("<html>page</html>"), 0o600))
	manifest.Files[0].SHA256 = out.Documents[0].SHA256
	manifest.Files[0].Size++
	require.NoError(t, os.Remove(filepath.Join(dir, captureManifestName)))
	require.NoError(t, writeCaptureManifest(dir, manifest))
	_, err = VerifyArtifact(inv, out)
	require.Error(t, err)
}
