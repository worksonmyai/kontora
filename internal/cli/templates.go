package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// TemplateDetail is a template with every input it accepts: the workflow's
// inputs first, then the template's own.
type TemplateDetail struct {
	web.TemplateInfo
	WorkflowInputs []config.InputDefinition `json:"workflow_inputs"`
	TemplateInputs []config.InputDefinition `json:"template_inputs"`
}

// Inputs returns the workflow and template inputs in display order.
func (d TemplateDetail) Inputs() []config.InputDefinition {
	return append(slices.Clone(d.WorkflowInputs), d.TemplateInputs...)
}

// FindTemplate resolves an exact template ID from the daemon's config.
func FindTemplate(info web.ConfigInfo, id string) (TemplateDetail, error) {
	for _, tmpl := range info.Templates {
		if tmpl.ID != id {
			continue
		}
		detail := TemplateDetail{TemplateInfo: tmpl, TemplateInputs: slices.Clone(tmpl.Inputs), WorkflowInputs: []config.InputDefinition{}}
		if detail.TemplateInputs == nil {
			detail.TemplateInputs = []config.InputDefinition{}
		}
		for _, p := range info.PipelineInfos {
			if p.Name == tmpl.Pipeline {
				detail.WorkflowInputs = append(detail.WorkflowInputs, p.Inputs...)
			}
		}
		return detail, nil
	}
	ids := make([]string, len(info.Templates))
	for i, tmpl := range info.Templates {
		ids[i] = tmpl.ID
	}
	if len(ids) == 0 {
		return TemplateDetail{}, fmt.Errorf("unknown template %q: the daemon has no templates", id)
	}
	return TemplateDetail{}, fmt.Errorf("unknown template %q; available: %s", id, strings.Join(ids, ", "))
}

// TemplateLookups checks the pull request and branch inputs through the
// daemon, the same lookups the browser runs before it submits.
type TemplateLookups interface {
	LookupPullRequest(q web.PRLookupQuery) (web.PRLookupResult, error)
	LookupBranch(project, branch, base string) (web.BranchLookupResult, error)
}

// TemplateInputValue is one --input, --input-file or --file argument.
// Attach names a local file whose bytes the ticket keeps.
type TemplateInputValue struct {
	ID, Value string
	FromFile  bool
	Attach    bool
}

// LocalFile is a file a template ticket will upload on creation.
type LocalFile struct {
	Path string
	Meta attachments.Meta
}

// ParseTemplateFileArg splits ID=PATH for --file. Only creation reads the
// bytes again to upload them.
func ParseTemplateFileArg(arg string) (TemplateInputValue, error) {
	id, path, ok := strings.Cut(arg, "=")
	if !ok || id == "" || path == "" {
		return TemplateInputValue{}, fmt.Errorf("--file %q: expected ID=PATH", arg)
	}
	return TemplateInputValue{ID: id, Value: path, Attach: true}, nil
}

// LocalFileMeta describes a regular local file by size and SHA-256. It
// refuses links and special files.
func LocalFileMeta(path string) (attachments.Meta, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return attachments.Meta{}, err
	}
	if !info.Mode().IsRegular() {
		return attachments.Meta{}, fmt.Errorf("%s is not a regular file; links and special files cannot be attached", path)
	}
	if info.Size() > attachments.MaxFileBytes {
		return attachments.Meta{}, fmt.Errorf("%s is %d bytes; the limit is %d", path, info.Size(), attachments.MaxFileBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return attachments.Meta{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return attachments.Meta{}, err
	}
	meta := attachments.Meta{Name: filepath.Base(path), Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}
	return meta, meta.Validate()
}

// TemplateUploader sends a local file's bytes to the daemon.
type TemplateUploader interface {
	StageAttachment(path string, meta attachments.Meta) (attachments.Staged, error)
}

// AttachTemplateFiles uploads the files and names each upload in its input.
// The daemon refuses an upload whose bytes changed since the preview.
func AttachTemplateFiles(inputs map[string]json.RawMessage, files map[string]LocalFile, up TemplateUploader) error {
	for _, id := range slices.Sorted(maps.Keys(files)) {
		f := files[id]
		staged, err := up.StageAttachment(f.Path, f.Meta)
		if err != nil {
			return fmt.Errorf("upload %s for input %q: %w", f.Path, id, err)
		}
		raw, err := json.Marshal(map[string]any{"name": f.Meta.Name, "size": f.Meta.Size, "sha256": f.Meta.SHA256, "upload": staged.UploadID})
		if err != nil {
			return err
		}
		inputs[id] = raw
	}
	return nil
}

// ParseTemplateInputArg splits ID=VALUE. With fromFile, VALUE is a local
// path whose whole content becomes the value.
func ParseTemplateInputArg(arg string, fromFile bool) (TemplateInputValue, error) {
	id, value, ok := strings.Cut(arg, "=")
	if !ok || id == "" {
		flag := "--input"
		if fromFile {
			flag = "--input-file"
		}
		return TemplateInputValue{}, fmt.Errorf("%s %q: expected ID=VALUE", flag, arg)
	}
	if fromFile {
		data, err := os.ReadFile(value)
		if err != nil {
			return TemplateInputValue{}, fmt.Errorf("--input-file %s: %w", id, err)
		}
		value = string(data)
	}
	return TemplateInputValue{ID: id, Value: value, FromFile: fromFile}, nil
}

// TemplateInputs converts command-line values to the JSON the daemon accepts.
// It refuses repeated or unknown keys instead of letting one value win.
func TemplateInputs(detail TemplateDetail, values []TemplateInputValue, lookups TemplateLookups) (map[string]json.RawMessage, map[string]LocalFile, error) {
	files := map[string]LocalFile{}
	defs := make(map[string]config.InputDefinition)
	for _, def := range detail.Inputs() {
		defs[def.ID] = def
	}
	out := make(map[string]json.RawMessage, len(values))
	for _, v := range values {
		def, ok := defs[v.ID]
		if !ok {
			known := make([]string, 0, len(defs))
			for _, d := range detail.Inputs() {
				known = append(known, d.ID)
			}
			if len(known) == 0 {
				return nil, nil, fmt.Errorf("unknown input %q: template %s takes no inputs", v.ID, detail.ID)
			}
			return nil, nil, fmt.Errorf("unknown input %q; template %s accepts: %s", v.ID, detail.ID, strings.Join(known, ", "))
		}
		if _, dup := out[v.ID]; dup {
			return nil, nil, fmt.Errorf("input %q is given more than once", v.ID)
		}
		if v.FromFile && def.Type != config.InputText && def.Type != config.InputTextarea {
			return nil, nil, fmt.Errorf("input %q: --input-file only fills text and textarea inputs", v.ID)
		}
		if (def.Type == config.InputFile) != v.Attach {
			if v.Attach {
				return nil, nil, fmt.Errorf("input %q is not a file input; use --input", v.ID)
			}
			return nil, nil, fmt.Errorf("input %q is a file; use --file %s=PATH", v.ID, v.ID)
		}
		if v.Attach {
			meta, err := LocalFileMeta(v.Value)
			if err != nil {
				return nil, nil, fmt.Errorf("input %q: %w", v.ID, err)
			}
			raw, err := json.Marshal(map[string]any{"name": meta.Name, "size": meta.Size, "sha256": meta.SHA256})
			if err != nil {
				return nil, nil, err
			}
			out[v.ID] = raw
			files[v.ID] = LocalFile{Path: v.Value, Meta: meta}
			continue
		}
		raw, err := templateInputJSON(def, v.Value, lookups)
		if err != nil {
			return nil, nil, err
		}
		out[v.ID] = raw
	}
	return out, files, nil
}

func templateInputJSON(def config.InputDefinition, value string, lookups TemplateLookups) (json.RawMessage, error) {
	switch def.Type {
	case config.InputBoolean:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return nil, fmt.Errorf("input %q must be true or false", def.ID)
		}
		return json.Marshal(b)
	case config.InputChoice:
		if !def.HasOption(value) {
			return nil, fmt.Errorf("input %q must be one of %s", def.ID, strings.Join(def.Options, ", "))
		}
	case config.InputGitHubPR, config.InputGitHubPRRef:
		mode := config.InputModeCheckout
		if def.Type == config.InputGitHubPRRef {
			mode = config.InputModeReference
		}
		q, err := PRLookupQuery(value, mode)
		if err != nil {
			return nil, fmt.Errorf("input %q: %w", def.ID, err)
		}
		result, err := lookups.LookupPullRequest(q)
		if err != nil {
			return nil, fmt.Errorf("input %q: %w", def.ID, err)
		}
		if result.Status == "ambiguous" {
			return nil, fmt.Errorf("input %q: %s Pass one of these links: %s", def.ID, result.Error, prMatchList(result.Matches))
		}
		if result.Status != "found" || result.PR == nil {
			return nil, fmt.Errorf("input %q: pull request lookup %s: %s", def.ID, result.Status, result.Error)
		}
		pr := result.PR
		if mode == config.InputModeReference {
			return json.Marshal(map[string]string{"url": pr.URL, "sha": pr.SHA, "head_repo": pr.HeadRepo, "state": pr.State})
		}
		return json.Marshal(map[string]string{"url": pr.URL, "head": pr.SHA, "base": pr.Base, "expected_branch": pr.Head, "expected_path": pr.Path})
	case config.InputGitBranch:
		project, branch, ok := strings.Cut(value, ":")
		if !ok || project == "" || branch == "" {
			return nil, fmt.Errorf("input %q: expected PROJECT:BRANCH", def.ID)
		}
		result, err := lookups.LookupBranch(project, branch, "")
		if err != nil {
			return nil, fmt.Errorf("input %q: %w", def.ID, err)
		}
		if result.Status != "found" || result.Branch == nil {
			return nil, fmt.Errorf("input %q: branch lookup %s: %s", def.ID, result.Status, result.Error)
		}
		return json.Marshal(result.Branch)
	}
	return json.Marshal(value)
}

// PRLookupQuery reads a pull request input: a link, PROJECT:BRANCH for the
// pull request whose head is that branch, or a ticket ID whose saved pull
// request or branch names it.
func PRLookupQuery(value, mode string) (web.PRLookupQuery, error) {
	value = strings.TrimSpace(value)
	lower := strings.ToLower(value)
	switch {
	case strings.Contains(lower, "github.com/") || strings.Contains(value, "://"):
		return web.PRLookupQuery{URL: value, Mode: mode}, nil
	case strings.Contains(value, ":"):
		project, branch, _ := strings.Cut(value, ":")
		if project != "" && branch != "" {
			return web.PRLookupQuery{Project: project, Branch: branch, Mode: mode}, nil
		}
	case ticketIDPattern.MatchString(value) && ticket.IsSafeID(value):
		return web.PRLookupQuery{Source: value, Mode: mode}, nil
	}
	return web.PRLookupQuery{}, fmt.Errorf("expected a pull request URL, PROJECT:BRANCH or a ticket ID, got %q", value)
}

var ticketIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func prMatchList(matches []web.GitHubPRInfo) string {
	parts := make([]string, 0, len(matches))
	for _, m := range matches {
		part := m.URL
		if m.State != "" {
			part += " (" + m.State + ")"
		}
		if m.Title != "" {
			part += " " + m.Title
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

// PrintTemplateList writes one template per line.
func PrintTemplateList(w io.Writer, templates []web.TemplateInfo) error {
	if len(templates) == 0 {
		_, err := fmt.Fprintln(w, "No ticket templates are configured.")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tWORKFLOW\tDESCRIPTION")
	for _, tmpl := range templates {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", tmpl.ID, tmpl.Name, tmpl.Pipeline, firstLine(tmpl.Description))
	}
	return tw.Flush()
}

// PrintTemplate describes a template and how to fill its inputs.
func PrintTemplate(w io.Writer, detail TemplateDetail) error {
	fmt.Fprintf(w, "%s (%s)\n", detail.Name, detail.ID)
	if detail.Description != "" {
		fmt.Fprintf(w, "%s\n", detail.Description)
	}
	fmt.Fprintf(w, "Workflow: %s\nTitle: %s\n", detail.Pipeline, detail.Title)
	if detail.Group != "" {
		fmt.Fprintf(w, "Group: %s\n", detail.Group)
	}
	if len(detail.Projects) > 0 {
		fmt.Fprintf(w, "Projects: %s\n", strings.Join(detail.Projects, ", "))
	}
	inputs := detail.Inputs()
	if len(inputs) == 0 {
		_, err := fmt.Fprintln(w, "Inputs: none")
		return err
	}
	fmt.Fprintln(w, "Inputs:")
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	for i, def := range inputs {
		source := "workflow"
		if i >= len(detail.WorkflowInputs) {
			source = "template"
		}
		required := "optional"
		if def.Required {
			required = "required"
		}
		hint := inputHint(def)
		if v, ok := detail.DefaultValue(def.ID); ok {
			hint = strings.TrimSpace(fmt.Sprintf("%s (default: %v)", hint, v))
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\n", def.ID, def.Type, required, source, def.Label, hint)
	}
	return tw.Flush()
}

func inputHint(def config.InputDefinition) string {
	switch def.Type {
	case config.InputChoice:
		return "one of " + strings.Join(def.Options, ", ")
	case config.InputBoolean:
		return "true or false"
	case config.InputGitHubPR:
		return "pull request URL, PROJECT:BRANCH or ticket ID"
	case config.InputGitHubPRRef:
		return "pull request reference: URL, PROJECT:BRANCH or ticket ID"
	case config.InputGitBranch:
		return "PROJECT:BRANCH"
	case config.InputTicket:
		return "exact ticket ID"
	case config.InputTextarea:
		return "use --input-file for multiline text"
	case config.InputFile:
		return "use --file ID=PATH"
	}
	return def.Placeholder
}

// PrintTemplatePreview shows what creation would write and where it runs.
func PrintTemplatePreview(w io.Writer, p web.TemplateTicketPreview) error {
	host := p.Host
	if p.Instance != "" && p.Instance != p.Host {
		host += " (" + p.Instance + ")"
	}
	fmt.Fprintf(w, "Template: %s\nMachine:  %s\nBoard:    %s\nWorkflow: %s\nStatus:   %s\n", p.Template, host, p.Board, p.Pipeline, p.Status)
	target := p.Path
	if p.Project != "" {
		target = p.Project + " (" + p.Path + ")"
	}
	fmt.Fprintf(w, "Target:   %s\n", target)
	if p.Branch != "" {
		fmt.Fprintf(w, "Branch:   %s", p.Branch)
		if p.BaseBranch != "" {
			fmt.Fprintf(w, " from %s", p.BaseBranch)
		}
		fmt.Fprintln(w)
	}
	if p.Checkout != nil {
		fmt.Fprintf(w, "Checkout: %s input %s (%s)\n", p.Checkout.Kind, p.Checkout.Input, p.Checkout.Target)
	}
	if p.Agent != "" {
		fmt.Fprintf(w, "Agent:    %s\n", p.Agent)
	}
	for _, warning := range p.Warnings {
		fmt.Fprintf(w, "Warning:  %s\n", warning)
	}
	for _, blocker := range p.Blockers {
		fmt.Fprintf(w, "Blocked:  %s\n", blocker)
	}
	_, err := fmt.Fprintf(w, "\n# %s\n\n%s\n", p.Title, strings.TrimRight(p.Body, "\n"))
	return err
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
