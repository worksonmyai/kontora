package prompt

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestValidate(t *testing.T) {
	const source = `{{file "missing.md"}} {{fileOptional "notes.md"}}
{{plannotatorReview}} {{plannotatorAnnotations}} {{.Ticket.Title}}`
	require.NoError(t, Validate(source))
	_, err := Render(source, Data{}, t.TempDir())
	require.ErrorContains(t, err, "missing.md")

	require.Error(t, Validate(`{{if .Ticket.ID}}`))
	require.ErrorContains(t, Validate(`{{unknownHelper}}`), "unknownHelper")
}

func TestRender(t *testing.T) {
	tmpDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "PLAN.md"), []byte("the plan"), 0o644))

	data := Data{
		Ticket: TicketData{
			ID:          "abc-123",
			Title:       "Fix the bug",
			Description: "Something is broken",
			FilePath:    "/tmp/tickets/abc-123.md",
			Inputs: WorkflowInputs(ticket.InputValues{
				"pull_request":  ticket.GitHubPRInput{Number: 42, Branch: "feature/widget", Title: "untrusted PR title"},
				"target":        "server",
				"template_only": "not a workflow input",
				"dry_run":       false,
				"notes":         "  first\n  second",
				"upstream": ticket.GitHubPRRefInput{URL: "https://github.com/example/repo/pull/7", Repo: "example/repo", Number: 7,
					Title: "untrusted", State: "merged", HeadRepo: "someone/repo", HeadBranch: "main", HeadSHA: "4444", BaseBranch: "main"},
				"handoff": ticket.FileInput{ID: "f1", Name: "chat.zip", Size: 3, SHA256: "abc", MediaType: "application/zip"},
				"merge": ticket.GitBranchInput{Project: "repo", Branch: "feature/merge", Source: ticket.BranchSourceLocal,
					SHA: "1111", OriginSHA: "2222", Base: "main", BaseSHA: "3333"},
			}, []string{"pull_request", "target", "merge", "dry_run", "notes", "handoff", "upstream"}, map[string]string{"handoff": "/logs/abc-123/files/i1/handoff/chat.zip"}),
		},
	}

	tests := []struct {
		name    string
		tmpl    string
		want    string
		wantErr bool
	}{
		{
			name: "plain text passthrough",
			tmpl: "Just do the thing.",
			want: "Just do the thing.",
		},
		{
			name: "ticket title",
			tmpl: "Work on: {{ .Ticket.Title }}",
			want: "Work on: Fix the bug",
		},
		{
			name: "ticket id and description",
			tmpl: "[{{ .Ticket.ID }}] {{ .Ticket.Description }}",
			want: "[abc-123] Something is broken",
		},
		{
			name: "file existing",
			tmpl: `Read: {{ file "PLAN.md" }}`,
			want: "Read: the plan",
		},
		{
			name:    "file missing returns error",
			tmpl:    `Read: {{ file "MISSING.md" }}`,
			wantErr: true,
		},
		{
			name: "ticket file path",
			tmpl: "Ticket file: {{ .Ticket.FilePath }}",
			want: "Ticket file: /tmp/tickets/abc-123.md",
		},
		{
			name: "workflow inputs",
			tmpl: `PR #{{ .Ticket.Inputs.pull_request.Number }} on {{ .Ticket.Inputs.pull_request.Branch }}: {{ .Ticket.Inputs.target }}{{ with .Ticket.Inputs.template_only }} {{ . }}{{ end }}`,
			want: "PR #42 on feature/widget: server",
		},
		{
			name: "boolean and textarea inputs",
			tmpl: `{{ if .Ticket.Inputs.dry_run }}dry{{ else }}live{{ end }}|{{ .Ticket.Inputs.notes }}`,
			want: "live|  first\n  second",
		},
		{
			name: "pull request reference",
			tmpl: `{{ with .Ticket.Inputs.upstream }}#{{ .Number }} {{ .State }} {{ .Fork }}:{{ .Branch }} {{ .SHA }}{{ end }}`,
			want: "#7 merged someone/repo:main 4444",
		},
		{
			name: "file input",
			tmpl: `{{ with .Ticket.Inputs.handoff }}{{ .Path }} {{ .Name }} {{ .Size }} {{ .SHA256 }} {{ .MediaType }}{{ end }}`,
			want: "/logs/abc-123/files/i1/handoff/chat.zip chat.zip 3 abc application/zip",
		},
		{
			name: "branch input",
			tmpl: `{{ with .Ticket.Inputs.merge }}{{ .Project }} {{ .Branch }} {{ .Source }} {{ .SHA }} {{ .OriginSHA }} {{ .Base }} {{ .BaseSHA }}{{ end }}`,
			want: "repo feature/merge local 1111 2222 main 3333",
		},
		{
			name:    "PR title unavailable in prompt",
			tmpl:    `{{ .Ticket.Inputs.pull_request.Title }}`,
			wantErr: true,
		},
		{
			name: "combined",
			tmpl: `Ticket {{ .Ticket.ID }}: {{ .Ticket.Title }}
{{ file "PLAN.md" }}`,
			want: `Ticket abc-123: Fix the bug
the plan`,
		},
		{
			name:    "invalid syntax",
			tmpl:    "{{ invalid }",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Render(tt.tmpl, data, tmpDir)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestPlannotatorReview(t *testing.T) {
	data := Data{
		Ticket: TicketData{ID: "kon-001", Title: "Fix bug"},
	}

	t.Run("successful and failed renders preserve feedback", func(t *testing.T) {
		reviewsDir := t.TempDir()
		reviewPath := filepath.Join(reviewsDir, "kon-001.md")
		content := "line one\nline two\nline three\n"
		require.NoError(t, os.WriteFile(reviewPath, []byte(content), 0o644))

		opts := Options{ReviewsDir: reviewsDir, Logger: discardLogger()}
		_, err := RenderWithOptions(`{{ plannotatorReview }}{{ file "absent.md" }}`, data, reviewsDir, opts)
		require.Error(t, err)
		out, err := RenderWithOptions(`{{ plannotatorReview }}{{ plannotatorReview }}`, data, "", opts)
		require.NoError(t, err)
		assert.Equal(t, content+content, out)
		got, err := os.ReadFile(reviewPath)
		require.NoError(t, err)
		assert.Equal(t, content, string(got))
	})

	t.Run("missing file returns empty", func(t *testing.T) {
		reviewsDir := t.TempDir()
		out, err := RenderWithOptions(`X{{ plannotatorReview }}X`, data, "", Options{
			ReviewsDir: reviewsDir,
			Logger:     discardLogger(),
		})
		require.NoError(t, err)
		assert.Equal(t, "XX", out)
	})

	t.Run("missing reviews_dir returns empty", func(t *testing.T) {
		out, err := RenderWithOptions(`[{{ plannotatorReview }}]`, data, "", Options{
			Logger: discardLogger(),
		})
		require.NoError(t, err)
		assert.Equal(t, "[]", out)
	})

	t.Run("preserves multiline content in full prompt", func(t *testing.T) {
		reviewsDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(reviewsDir, "kon-001.md"), []byte("a\n\nb"), 0o644))

		tmpl := `Hello {{ .Ticket.Title }}
feedback:
{{ plannotatorReview }}
end`
		out, err := RenderWithOptions(tmpl, data, "", Options{
			ReviewsDir: reviewsDir,
			Logger:     discardLogger(),
		})
		require.NoError(t, err)
		assert.Equal(t, "Hello Fix bug\nfeedback:\na\n\nb\nend", out)
	})

	t.Run("empty ticket ID returns empty", func(t *testing.T) {
		reviewsDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(reviewsDir, ".md"), []byte("leak"), 0o644))

		out, err := RenderWithOptions(`{{ plannotatorReview }}`, Data{}, "", Options{
			ReviewsDir: reviewsDir,
			Logger:     discardLogger(),
		})
		require.NoError(t, err)
		assert.Empty(t, out)
	})
}

// TestPlannotatorAnnotations covers the annotation helper. The difference that
// matters is the one this table pins first: it must not unlink the file, so a
// failed refine run can be retried against the same feedback.
func TestPlannotatorAnnotations(t *testing.T) {
	cases := []struct {
		name string
		// id is the ticket ID the prompt renders with.
		id string
		// files are written under the reviews dir before rendering.
		files map[string]string
		// noReviewsDir renders without a reviews directory configured.
		noReviewsDir bool
		want         string
	}{
		{
			name:  "reads the annotations file",
			id:    "kon-001",
			files: map[string]string{"kon-001.annotations.md": "note one\n\nnote two\n"},
			want:  "[note one\n\nnote two\n]",
		},
		{
			name:  "code review feedback is a different file",
			id:    "kon-001",
			files: map[string]string{"kon-001.md": "review feedback"},
			want:  "[]",
		},
		{
			name:  "missing file renders empty",
			id:    "kon-001",
			want:  "[]",
			files: nil,
		},
		{
			name:         "no reviews dir renders empty",
			id:           "kon-001",
			noReviewsDir: true,
			want:         "[]",
		},
		{
			name:  "empty ticket id renders empty",
			id:    "",
			files: map[string]string{".annotations.md": "leak"},
			want:  "[]",
		},
		{
			name:  "traversal in the ticket id is refused",
			id:    "../escape",
			files: map[string]string{"escape.annotations.md": "leak"},
			want:  "[]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reviewsDir := t.TempDir()
			for name, content := range tc.files {
				require.NoError(t, os.WriteFile(filepath.Join(reviewsDir, name), []byte(content), 0o644))
			}
			opts := Options{ReviewsDir: reviewsDir, Logger: discardLogger()}
			if tc.noReviewsDir {
				opts.ReviewsDir = ""
			}
			data := Data{Ticket: TicketData{ID: tc.id}}

			// Rendering twice proves the read leaves the file in place.
			for range 2 {
				out, err := RenderWithOptions(`[{{ plannotatorAnnotations }}]`, data, "", opts)
				require.NoError(t, err)
				assert.Equal(t, tc.want, out)
			}
		})
	}
}

// TestPlannotatorFeedbackFilesAreIndependent proves an annotation and a pending
// code review can wait for the same ticket at once: each helper reads only its
// own file, and consuming the review leaves the annotations alone.
func TestPlannotatorFeedbackFilesAreIndependent(t *testing.T) {
	reviewsDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(reviewsDir, "kon-001.md"), []byte("review"), 0o644))
	annotations := filepath.Join(reviewsDir, "kon-001"+AnnotationsSuffix)
	require.NoError(t, os.WriteFile(annotations, []byte("annotations"), 0o644))

	data := Data{Ticket: TicketData{ID: "kon-001"}}
	opts := Options{ReviewsDir: reviewsDir, Logger: discardLogger()}

	out, err := RenderWithOptions(`{{ plannotatorReview }}|{{ plannotatorAnnotations }}`, data, "", opts)
	require.NoError(t, err)
	assert.Equal(t, "review|annotations", out)

	assert.FileExists(t, filepath.Join(reviewsDir, "kon-001.md"))
	assert.FileExists(t, annotations)
}
