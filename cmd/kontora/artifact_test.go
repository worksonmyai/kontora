package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/artifact"
)

func TestArtifactAuthoringOffline(t *testing.T) {
	checkout, dir := t.TempDir(), t.TempDir()
	env := []string{"KONTORA_ARTIFACT_DIR=" + dir, "KONTORA_URL=http://127.0.0.1:1", "KONTORA_TICKET_ID=tst-running"}
	run := func(args ...string) string {
		t.Helper()
		out, err := runCLIInDir(t, checkout, env, nil, append([]string{"artifact"}, args...)...)
		require.NoError(t, err, out)
		return out
	}
	index := run("list")
	for _, want := range []string{"feature-overview", "change-review", "scenario-simulator", "Specialized examples:", "Formats: page (default), presentation-deck", "blueprint", "Components:", "Motion:"} {
		require.Contains(t, index, want)
	}
	require.Contains(t, index, artifact.Recipes["change-review"].Use)
	require.NotContains(t, index, "feature-review")
	require.Contains(t, run("list", "feature-review"), artifact.Recipes["change-review"].Use)
	require.Contains(t, run("list", "blueprint"), artifact.StyleDirection("blueprint"))
	library := run("list", "library")
	require.Contains(t, library, "KontoraMotion.play(")
	require.Contains(t, library, "from '@kontora/artifacts'")
	recipe := run("list", "feature-review")
	for _, want := range []string{"Try:", "Expect:", "Keyboard:", "Narrow:"} {
		require.Contains(t, recipe, want)
	}
	require.Contains(t, run("init", "feature-review"), filepath.Join(dir, "source.html"))
	entry := run("build", "--style", "blueprint", "--title", "Review")
	page, err := os.ReadFile(filepath.Join(dir, "page.html"))
	require.NoError(t, err)
	digest := fmt.Sprintf("%x", sha256.Sum256(page))
	require.JSONEq(t, `{"title":"Review","kind":"kontora-page-v1","path":"page.html","sha256":"`+digest+`"}`, entry)
	report := run("check", "--style", "blueprint")
	for _, want := range []string{digest, "Compilation: passed", "Type checking: not run", "Browser interaction: unavailable", "Visual inspection: unavailable"} {
		require.Contains(t, report, want)
	}
	require.Contains(t, run("gallery"), filepath.Join(dir, "gallery.html"))
	gallery, err := os.ReadFile(filepath.Join(dir, "gallery.html"))
	require.NoError(t, err)
	require.Contains(t, string(gallery), "feature-overview")
	files, err := os.ReadDir(checkout)
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestArtifactBuildUsesBoundTitle(t *testing.T) {
	dir := t.TempDir()
	env := []string{"KONTORA_ARTIFACT_DIR=" + dir, "KONTORA_ARTIFACT_TITLE=Review – API"}
	out, err := runCLI(t, env, "artifact", "init", "feature-review")
	require.NoError(t, err, out)
	out, err = runCLI(t, env, "artifact", "build", "--title", "Review")
	require.Error(t, err, out)
	require.NoFileExists(t, filepath.Join(dir, "page.html"))
	out, err = runCLI(t, env, "artifact", "build")
	require.NoError(t, err, out)
	require.Contains(t, out, `"title":"Review – API"`)
}

func TestArtifactRejectsInvalidCommands(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"unknown"}, {"list", "missing"}, {"init"}, {"init", "missing"},
		{"gallery", "unexpected"}, {"check", "--browser", "custom-script"},
	} {
		out, err := runCLI(t, []string{"KONTORA_ARTIFACT_DIR=" + dir}, append([]string{"artifact"}, args...)...)
		require.Error(t, err, "%v: %s", args, out)
	}
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestArtifactReactSourceAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "mock.tsx")
	require.NoError(t, os.WriteFile(source, []byte(`export default function App() { return <button>Try it</button> }`), 0o600))
	for _, sub := range []string{"build", "check"} {
		out, err := runCLI(t, nil, "artifact", sub, source, "--runtime", "react", "--dir", dir)
		require.NoError(t, err, out)
	}
	require.NoError(t, os.WriteFile(source, []byte(`export default function App( {`), 0o600))
	out, diagnostics, err := runCLISeparated(t, nil, nil, "artifact", "build", "--runtime", "react", source, "--dir", dir)
	require.Error(t, err)
	require.Empty(t, out)
	require.Contains(t, diagnostics, source)
}
