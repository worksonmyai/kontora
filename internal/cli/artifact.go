package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/worksonmyai/kontora/internal/artifact"
	"github.com/worksonmyai/kontora/internal/session"
)

type ArtifactOptions struct {
	Dir, Runtime, Style, Title string
}

// Artifact runs entirely locally. Never default to writing in the inspected checkout.
func Artifact(sub string, args []string, opts ArtifactOptions, out io.Writer) error {
	if sub == "list" {
		return listArtifacts(args, out)
	}
	if opts.Dir == "" {
		opts.Dir = os.Getenv(session.ArtifactDirEnvVar)
		if !filepath.IsAbs(opts.Dir) {
			return fmt.Errorf("provide --dir or set KONTORA_ARTIFACT_DIR to an absolute directory outside the checkout")
		}
	}
	source := filepath.Join(opts.Dir, "source.html")
	switch sub {
	case "init":
		if len(args) != 1 {
			return fmt.Errorf("artifact init requires an example name; see kontora artifact list")
		}
		data, err := artifact.Example(args[0])
		if err != nil {
			return err
		}
		if err := writeArtifact(source, data, false); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, source)
		return err
	case "gallery":
		data, err := artifact.Gallery()
		if err != nil {
			return err
		}
		path := filepath.Join(opts.Dir, "gallery.html")
		if err := writeArtifact(path, data, true); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, path)
		return err
	case "build", "check":
		if len(args) != 0 {
			source = args[0]
		}
		return compileArtifact(source, opts, sub == "check", out)
	default:
		return fmt.Errorf("unknown artifact command %q", sub)
	}
}

func listArtifacts(args []string, out io.Writer) error {
	if len(args) == 0 {
		var index strings.Builder
		fmt.Fprintf(&index, "Catalog: %s\nTemplates:\n", artifact.Version)
		for _, name := range artifact.Templates {
			fmt.Fprintf(&index, "  %s: %s\n", name, artifact.Recipes[name].Use)
		}
		index.WriteString("Specialized examples:\n")
		for _, name := range artifact.Specialized {
			r := artifact.Recipes[name]
			fmt.Fprintf(&index, "  %s (%s): %s\n", name, r.Template, r.Use)
		}
		fmt.Fprintf(&index, "Formats: page (default), %s\n", artifact.Deck)
		_, err := fmt.Fprintf(out, "%sStyles: %s\nComponents: %s\nMotion: %s\nRun kontora artifact list NAME for an example, STYLE for art direction, or library for usage examples.\n",
			index.String(), strings.Join(artifact.Styles, ", "), strings.Join(artifact.Components, ", "), strings.Join(artifact.Motions, ", "))
		return err
	}
	name := args[0]
	if name == "library" {
		_, err := fmt.Fprintf(out, "%s\n## React\n\n```tsx\n%s```\n", artifact.LibraryGuide, artifact.LibrarySample)
		return err
	}
	if direction := artifact.StyleDirection(name); direction != "" {
		_, err := fmt.Fprintf(out, "%s: %s\n", name, direction)
		return err
	}
	r, ok := artifact.Recipes[artifact.RecipeName(name)]
	if !ok {
		return fmt.Errorf("unknown example or style %q; see kontora artifact list", name)
	}
	if r.Template != "" {
		name += " (" + r.Template + " example)"
	}
	_, err := fmt.Fprintf(out, "%s: %s\nTry: %s\nExpect: %s\nNarrow: %s\nKeyboard: %s\n", name, r.Use, r.Try, r.Expect, r.Narrow, r.Keyboard)
	return err
}

func compileArtifact(source string, opts ArtifactOptions, check bool, out io.Writer) error {
	path := filepath.Join(opts.Dir, "page.html")
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s: expected a regular source file", source)
	}
	if existing, err := os.Stat(path); err == nil && os.SameFile(info, existing) {
		return fmt.Errorf("%s: source must be separate from page.html", source)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	page, err := artifact.Build(data, opts.Runtime, opts.Style)
	if err != nil {
		return fmt.Errorf("compiling %s: %w", source, err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(page))
	if check {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s: expected a regular build output", path)
		}
		built, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(built, page) {
			return fmt.Errorf("page.html does not match the compiled source; rebuild with the same runtime and style")
		}
		_, err = fmt.Fprintf(out, "Compilation: passed\npage.html: exact match (sha256 %s)\nType checking: not run\nBrowser interaction: unavailable (no supported isolated browser)\nVisual inspection: unavailable\n", digest)
		return err
	}
	title := strings.TrimSpace(opts.Title)
	if title == "" || strings.ContainsAny(title, "\r\n\x00") {
		return fmt.Errorf("--title must be a nonblank single line without NUL")
	}
	if bound := os.Getenv(session.ArtifactTitleEnvVar); bound != "" && title != bound {
		return fmt.Errorf("--title must match the resolved node title %q", bound)
	}
	if err := writeArtifact(path, page, true); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]string{
		"title": title, "kind": "kontora-page-v1", "path": "page.html", "sha256": digest,
	})
}

// Publish only complete private files. Rebuilding replaces the directory entry,
// never writing through an existing link. Editable source is create-only.
func writeArtifact(path string, data []byte, replace bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".artifact-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if !replace {
		return os.Link(f.Name(), path)
	}
	return os.Rename(f.Name(), path)
}
