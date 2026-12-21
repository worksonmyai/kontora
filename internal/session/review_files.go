package session

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/runoutput"
)

const (
	MaxReviewBytes    = 8 << 20
	MaxReviewMarkdown = 64 << 10
	MaxReviewImages   = 4
)

// ReviewFiles selects existing captures without changing result validation.
// A missing requested image invalidates the report rather than silently dropping it.
func ReviewFiles(resultPath string, outputs *runoutput.Outputs, captures []runoutput.Capture) (string, []string, error) {
	if outputs == nil {
		return "", nil, nil
	}
	doc := -1
	for i, d := range outputs.Documents {
		if d.Path == "" {
			continue
		}
		if d.Kind == "review" {
			doc = i
			break
		}
		switch strings.ToLower(path.Ext(d.Path)) {
		case ".md", ".markdown":
			if doc == -1 {
				doc = i
			} else {
				doc = -2
			}
		}
	}
	if doc < 0 {
		return "", nil, nil
	}
	remaining := int64(MaxReviewBytes)
	read := func(output string, index int, limit int64) (string, []byte, error) {
		for _, c := range captures {
			if c.Output != output || c.Index != index {
				continue
			}
			if c.Size <= 0 || c.Size > min(limit, remaining) {
				return "", nil, errors.New("invalid review file size")
			}
			file, err := CapturePath(resultPath, c)
			if err != nil {
				return "", nil, err
			}
			remaining -= c.Size
			data, err := os.ReadFile(file)
			return c.ID, data, err
		}
		return "", nil, fmt.Errorf("missing review capture %s[%d]", output, index)
	}
	markdown, text, err := read("documents", doc, MaxReviewMarkdown)
	if err != nil {
		return "", nil, err
	}
	if !utf8.Valid(text) || bytes.IndexByte(text, 0) >= 0 {
		return "", nil, errors.New("invalid review Markdown")
	}
	var images []string
	for i, a := range outputs.Artifacts {
		if a.Path == "" || (a.MediaType != "image/png" && !strings.EqualFold(path.Ext(a.Path), ".png")) {
			continue
		}
		if len(images) == MaxReviewImages {
			return "", nil, errors.New("too many review images")
		}
		id, data, err := read("artifacts", i, remaining)
		if err != nil {
			return "", nil, err
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || int64(cfg.Width)*int64(cfg.Height) > 16<<20 {
			return "", nil, errors.New("invalid or oversized review PNG")
		}
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			return "", nil, err
		}
		images = append(images, id)
	}
	return markdown, images, nil
}
