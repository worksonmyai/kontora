package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/githubrepo"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/app"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func prepareCreateTicketInputs(ctx context.Context, cfg *config.Config, req *web.CreateTicketRequest, handover branchHandover) (ticket.InputValues, map[string]string, error) {
	if req.Kind != "" {
		if req.Template != "" || len(req.Inputs) != 0 {
			return nil, nil, invalidTicketInput("epics cannot use templates or workflow inputs")
		}
		return nil, nil, nil
	}
	var tmpl config.TicketTemplate
	if req.Template != "" {
		var ok bool
		tmpl, ok = cfg.Templates[req.Template]
		if !ok {
			return nil, nil, invalidTicketInput("unknown template %q", req.Template)
		}
		if req.Pipeline != "" && req.Pipeline != tmpl.Pipeline {
			return nil, nil, invalidTicketInput("template %q uses workflow %q", req.Template, tmpl.Pipeline)
		}
		req.Pipeline = tmpl.Pipeline
		if err := applyTemplateDefaults(tmpl, req); err != nil {
			return nil, nil, err
		}
	}
	pipeline, _ := cfg.ResolveTicketDefaults(req.Path, req.Pipeline, req.Agent, req.Parent != "")
	defs := append(slices.Clone(cfg.Pipelines[pipeline].Inputs), tmpl.Inputs...)
	values, binding, err := resolveInputPatch(ctx, cfg, defs, nil, req.Inputs, nil, handover, boardTicketExists(cfg))
	if err != nil {
		return nil, nil, err
	}
	if err := checkTicketFileTotal(values); err != nil {
		return nil, nil, err
	}
	uploads, err := fileUploads(defs, req.Inputs)
	if err != nil {
		return nil, nil, err
	}
	if binding != nil {
		// Use the workflow that declared the checkout input, even when the
		// lookup moves the ticket to a project with a different default workflow.
		req.Pipeline = pipeline
		req.Path, req.Branch, req.BaseBranch = binding.Path, binding.Branch, binding.Base
	}
	if req.Template != "" {
		req.Title, req.Body, err = tmpl.Render(defs, templateInputFields(values))
		if err != nil {
			return nil, nil, invalidTicketInput("template %q: %v", req.Template, err)
		}
		if strings.TrimSpace(req.Title) == "" || strings.ContainsAny(req.Title, "\r\n") {
			return nil, nil, invalidTicketInput("template %q must generate a non-empty, single-line title", req.Template)
		}
	}
	if req.Path == "" && (req.Template != "" || len(req.Inputs) != 0) {
		return nil, nil, invalidTicketInput("path is required when the ticket has no pull request or branch input")
	}
	if req.Status == "" && (binding != nil || req.Template != "") {
		req.Status = string(ticket.StatusOpen)
	}
	return values, uploads, nil
}

// applyTemplateDefaults fills only the inputs a new ticket omits. An
// explicit value, including false or an empty string, is kept.
func applyTemplateDefaults(tmpl config.TicketTemplate, req *web.CreateTicketRequest) error {
	if len(tmpl.Defaults) == 0 {
		return nil
	}
	inputs := maps.Clone(req.Inputs)
	if inputs == nil {
		inputs = map[string]json.RawMessage{}
	}
	for id, value := range tmpl.Defaults {
		if _, ok := inputs[id]; ok {
			continue
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return invalidTicketInput("template default for %q: %v", id, err)
		}
		inputs[id] = raw
	}
	req.Inputs = inputs
	return nil
}

// checkTemplateProject refuses a scoped template once the final target is
// known, after any pull request or branch lookup moved the ticket.
func checkTemplateProject(cfg *config.Config, template, path string) error {
	tmpl, ok := cfg.Templates[template]
	if !ok || len(tmpl.Projects) == 0 {
		return nil
	}
	project, _, _ := cfg.ProjectFor(path)
	if tmpl.AllowsProject(project) {
		return nil
	}
	if project == "" {
		return invalidTicketInput("template %q is only for projects %s; %s is not in a configured project", template, strings.Join(tmpl.Projects, ", "), path)
	}
	return invalidTicketInput("template %q is only for projects %s, not %s", template, strings.Join(tmpl.Projects, ", "), project)
}

func templateInputFields(values ticket.InputValues) map[string]map[string]string {
	out := make(map[string]map[string]string, len(values))
	for id, value := range values {
		switch value := value.(type) {
		case string:
			out[id] = map[string]string{"": value}
		case bool:
			out[id] = map[string]string{"": strconv.FormatBool(value)}
		case ticket.FileInput:
			out[id] = map[string]string{"name": value.Name, "size": strconv.FormatInt(value.Size, 10), "sha256": value.SHA256}
		case ticket.GitHubPRRefInput:
			out[id] = map[string]string{
				"url": value.URL, "repo": value.Repo, "number": strconv.Itoa(value.Number), "head_repo": value.HeadRepo,
				"head": value.HeadBranch, "base": value.BaseBranch, "sha": value.HeadSHA, "state": value.State,
			}
		case ticket.GitHubPRInput:
			out[id] = map[string]string{
				"url": value.URL, "repo": value.Repo, "number": strconv.Itoa(value.Number),
				"head": value.Branch, "branch": value.Branch, "base": value.Base, "sha": value.Head,
			}
		case ticket.GitBranchInput:
			out[id] = map[string]string{
				"project": value.Project, "branch": value.Branch, "source": value.Source, "sha": value.SHA,
				"origin_sha": value.OriginSHA, "base": value.Base, "base_sha": value.BaseSHA,
			}
		}
	}
	return out
}

// boardTicketExists matches an exact ticket ID on the primary board. A ticket
// reference is only a reference: it adds no parent, dependency or link.
func boardTicketExists(cfg *config.Config) func(string) bool {
	dir := config.ExpandTilde(cfg.TicketsDir)
	return func(id string) bool {
		if !ticket.IsSafeID(id) {
			return false
		}
		info, err := os.Lstat(filepath.Join(dir, id+".md"))
		return err == nil && info.Mode().IsRegular()
	}
}

func invalidTicketInput(format string, args ...any) error {
	return fmt.Errorf("%w: %s", web.ErrInvalidConfig, fmt.Sprintf(format, args...))
}

func validateRequiredInputs(defs []config.InputDefinition, values ticket.InputValues) error {
	for _, def := range defs {
		value, present := values[def.ID]
		if !present && !def.Required {
			continue
		}
		switch def.Type {
		case config.InputGitHubPR:
			if pr, ok := value.(ticket.GitHubPRInput); ok && pr.URL != "" && pr.Repo != "" && pr.Number > 0 && githubSHA.MatchString(pr.Head) && pr.Branch != "" && pr.Base != "" {
				continue
			}
		case config.InputGitBranch:
			if b, ok := value.(ticket.GitBranchInput); ok && b.Project != "" && b.Branch != "" && b.Base != "" &&
				(b.Source == ticket.BranchSourceLocal || b.Source == ticket.BranchSourceOrigin) &&
				githubSHA.MatchString(b.SHA) && githubSHA.MatchString(b.BaseSHA) {
				continue
			}
		case config.InputFile:
			if validFileInput(value, false) {
				continue
			}
		case config.InputGitHubPRRef:
			if validPRReference(value) {
				continue
			}
		default:
			if present && validScalarInput(def, value) {
				continue
			}
		}
		return invalidTicketInput("input %q requires a valid %s value", def.ID, def.Type)
	}
	return nil
}

// validPRReference checks the shape of a stored reference. Its commits are
// checked against GitHub again before each launch.
func validPRReference(value any) bool {
	r, ok := value.(ticket.GitHubPRRefInput)
	if !ok {
		return false
	}
	link, ok := parseGitHubPRURL(r.URL)
	return ok && link.url() == r.URL && strings.EqualFold(link.repo, r.Repo) && link.number == r.Number &&
		githubSHA.MatchString(r.HeadSHA) && r.HeadBranch != "" && r.BaseBranch != "" && githubrepo.ValidSlug(r.HeadRepo) &&
		(r.State == "open" || r.State == "closed" || r.State == "merged")
}

// validScalarInput is the stored-value rule shared by preview, creation, input
// edits, workflow switches and launch. A required text value must contain
// more than whitespace; a required boolean must be set, to true or false.
func validScalarInput(def config.InputDefinition, value any) bool {
	if def.Type == config.InputBoolean {
		_, ok := value.(bool)
		return ok
	}
	text, ok := value.(string)
	if !ok || def.Required && strings.TrimSpace(text) == "" {
		return false
	}
	switch def.Type {
	case config.InputText, config.InputTextarea:
		return true
	case config.InputChoice:
		return def.HasOption(text)
	case config.InputURL:
		return validInputURL(text)
	case config.InputTicket:
		return ticket.IsSafeID(text)
	}
	return false
}

// validInputURL checks syntax only. Kontora never fetches the URL.
func validInputURL(text string) bool {
	u, err := url.Parse(text)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil &&
		!strings.ContainsAny(text, " \t\r\n")
}

// decodeScalarInput reads one submitted value. A nil result removes the input.
func decodeScalarInput(def config.InputDefinition, raw json.RawMessage, ticketExists func(string) bool) (any, error) {
	if def.Type == config.InputBoolean {
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, invalidTicketInput("input %q must be true or false", def.ID)
		}
		return b, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil, invalidTicketInput("input %q must be text", def.ID)
	}
	if text == "" {
		return nil, nil
	}
	switch def.Type {
	case config.InputChoice:
		if !def.HasOption(text) {
			return nil, invalidTicketInput("input %q must be one of %s", def.ID, strings.Join(def.Options, ", "))
		}
	case config.InputURL:
		if !validInputURL(text) {
			return nil, invalidTicketInput("input %q must be an http or https URL", def.ID)
		}
	case config.InputTicket:
		if !ticket.IsSafeID(text) || ticketExists == nil || !ticketExists(text) {
			return nil, invalidTicketInput("input %q: no ticket %q on this board; enter an exact ticket ID", def.ID, text)
		}
	}
	return text, nil
}

// checkoutBinding is a verified pull request or branch input and the ticket
// fields it sets.
type checkoutBinding struct {
	Kind, Path, Branch, Base string
	// Target names the GitHub repository or configured project.
	Target string
}

func isCheckoutValue(value any) bool {
	switch value.(type) {
	case ticket.GitHubPRInput, ticket.GitBranchInput:
		return true
	}
	return false
}

func checkoutKind(value any) string {
	switch value.(type) {
	case ticket.GitHubPRInput:
		return config.InputGitHubPR
	case ticket.GitBranchInput:
		return config.InputGitBranch
	}
	return ""
}

// removableInput refuses a null patch for a checkout or a file, which an
// existing ticket keeps for its lifetime.
func removableInput(def config.InputDefinition, current any, existing bool) error {
	if isCheckoutValue(current) {
		return invalidTicketInput("cannot remove the pull request or branch from an existing ticket")
	}
	if _, file := current.(ticket.FileInput); file || (def.Type == config.InputFile && existing) {
		return invalidTicketInput("input %q: an existing ticket's files cannot be removed or replaced", def.ID)
	}
	return nil
}

// freeCheckout names the checkout that does not make a branch occupied: own,
// or without own the Done ticket's checkout that handover finds.
func freeCheckout(own *worktree.Checkout, handover branchHandover) func(project, branch string) *worktree.Checkout {
	return func(project, branch string) *worktree.Checkout {
		if own != nil || handover == nil {
			return own
		}
		return handover(project, branch)
	}
}

// own is the checkout recorded for the edited ticket, nil for a new ticket.
func resolveInputPatch(ctx context.Context, cfg *config.Config, defs []config.InputDefinition, before ticket.InputValues, patch map[string]json.RawMessage, own *worktree.Checkout, handover branchHandover, ticketExists func(string) bool) (ticket.InputValues, *checkoutBinding, error) {
	if len(patch) == 0 {
		return before, nil, validateRequiredInputs(defs, before)
	}
	known := make(map[string]config.InputDefinition, len(defs))
	for _, def := range defs {
		known[def.ID] = def
	}
	values := make(ticket.InputValues, len(before)+len(patch))
	maps.Copy(values, before)
	var checkout config.InputDefinition
	var checkoutRaw json.RawMessage
	for _, id := range slices.Sorted(maps.Keys(patch)) {
		raw := bytes.TrimSpace(patch[id])
		def, ok := known[id]
		if !ok {
			return nil, nil, invalidTicketInput("unknown input %q", id)
		}
		if bytes.Equal(raw, []byte("null")) {
			if err := removableInput(def, values[id], own != nil || before != nil); err != nil {
				return nil, nil, err
			}
			delete(values, id)
			continue
		}
		switch def.Type {
		case config.InputText, config.InputTextarea, config.InputChoice, config.InputBoolean, config.InputURL, config.InputTicket:
			if isCheckoutValue(values[id]) {
				return nil, nil, invalidTicketInput("input %q already holds the ticket's pull request or branch", id)
			}
			value, err := decodeScalarInput(def, raw, ticketExists)
			if err != nil {
				return nil, nil, err
			}
			if value == nil {
				delete(values, id)
			} else {
				values[id] = value
			}
		case config.InputFile:
			if isCheckoutValue(values[id]) {
				return nil, nil, invalidTicketInput("input %q already holds the ticket's pull request or branch", id)
			}
			if own != nil || before != nil {
				return nil, nil, invalidTicketInput("input %q: attach files when you create the ticket; an existing ticket's files cannot be replaced", id)
			}
			file, _, err := decodeFileSubmission(def, raw)
			if err != nil {
				return nil, nil, err
			}
			values[id] = file
		case config.InputGitHubPRRef:
			if isCheckoutValue(values[id]) {
				return nil, nil, invalidTicketInput("input %q already holds the ticket's pull request or branch", id)
			}
			ref, err := verifySubmittedPRReference(ctx, cfg, raw)
			if lookupErr, ok := errors.AsType[*web.PRLookupError](err); ok {
				// The client shows the failure in this input, not the checkout field.
				lookupErr.Result.Input = id
			}
			if err != nil {
				return nil, nil, err
			}
			values[id] = ref
		case config.InputGitHubPR, config.InputGitBranch:
			if checkout.ID != "" {
				return nil, nil, invalidTicketInput("a ticket can hold only one pull request or branch")
			}
			checkout, checkoutRaw = def, raw
		}
	}
	if checkout.ID == "" {
		return values, nil, validateRequiredInputs(defs, values)
	}
	for key, value := range values {
		if isCheckoutValue(value) {
			delete(values, key)
		}
	}
	otherDefs := slices.DeleteFunc(slices.Clone(defs), func(def config.InputDefinition) bool { return def.ID == checkout.ID })
	if err := validateRequiredInputs(otherDefs, values); err != nil {
		return nil, nil, err
	}
	if checkout.Type == config.InputGitBranch {
		b, err := verifySubmittedBranch(ctx, cfg, checkoutRaw, freeCheckout(own, handover))
		if err != nil {
			return nil, nil, err
		}
		values[checkout.ID] = gitBranchInput(b)
		return values, &checkoutBinding{Kind: checkout.Type, Path: b.Path, Branch: b.Branch, Base: b.Base, Target: b.Project}, nil
	}
	pr, err := verifySubmittedPullRequest(ctx, cfg, checkoutRaw)
	if err != nil {
		return nil, nil, err
	}
	values[checkout.ID] = ticket.GitHubPRInput{URL: pr.URL, Head: pr.SHA, Repo: pr.Repo, Number: pr.Number,
		Title: pr.Title, Branch: pr.Head, Base: pr.Base}
	return values, &checkoutBinding{Kind: checkout.Type, Path: pr.Path, Branch: pr.Head, Base: pr.Base, Target: strings.ToLower(pr.Repo)}, nil
}

func checkoutDeclarationConflict(defs []config.InputDefinition, values ticket.InputValues) error {
	if reason := app.CheckoutDeclarationConflict(defs, values); reason != "" {
		return invalidTicketInput("%s", reason)
	}
	return nil
}

func verifySubmittedPullRequest(ctx context.Context, cfg *config.Config, raw json.RawMessage) (*web.GitHubPRInfo, error) {
	var expected struct {
		URL            string `json:"url"`
		Head           string `json:"head"`
		Base           string `json:"base"`
		ExpectedBranch string `json:"expected_branch"`
		ExpectedPath   string `json:"expected_path"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		return nil, invalidTicketInput("a pull request input must include url, head and base")
	}
	lookup := lookupPullRequest(ctx, cfg, expected.URL)
	if lookup.Status == "found" && (!strings.EqualFold(expected.Head, lookup.PR.SHA) || expected.Base != lookup.PR.Base ||
		expected.ExpectedBranch != "" && expected.ExpectedBranch != lookup.PR.Head ||
		expected.ExpectedPath != "" && expected.ExpectedPath != lookup.PR.Path) {
		lookup.Status = "changed"
		lookup.Error = "The pull request changed after lookup. Review the new values, then submit again."
	}
	if lookup.Status != "found" {
		return nil, &web.PRLookupError{Result: lookup}
	}
	return lookup.PR, nil
}

// verifySubmittedPRReference repeats the reference lookup and refuses a
// submission whose reviewed head commit, head repository or state changed.
func verifySubmittedPRReference(ctx context.Context, cfg *config.Config, raw json.RawMessage) (ticket.GitHubPRRefInput, error) {
	var expected struct {
		URL      string `json:"url"`
		SHA      string `json:"sha"`
		HeadRepo string `json:"head_repo"`
		State    string `json:"state"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil || expected.URL == "" || expected.SHA == "" {
		return ticket.GitHubPRRefInput{}, invalidTicketInput("a pull request reference must include url and the reviewed sha")
	}
	lookup := lookupPullRequestMode(ctx, cfg, expected.URL, config.InputModeReference)
	if lookup.Status == "found" && (!strings.EqualFold(expected.SHA, lookup.PR.SHA) ||
		expected.HeadRepo != "" && !strings.EqualFold(expected.HeadRepo, lookup.PR.HeadRepo) ||
		expected.State != "" && expected.State != lookup.PR.State) {
		lookup.Status = "changed"
		lookup.Error = "The pull request changed after lookup. Review the new values, then submit again."
	}
	if lookup.Status != "found" {
		return ticket.GitHubPRRefInput{}, &web.PRLookupError{Result: lookup}
	}
	return prReferenceInput(lookup.PR), nil
}

type preparedInputUpdate struct {
	before    *ticket.Ticket
	values    ticket.InputValues
	binding   *checkoutBinding
	commonDir string
}

func needsInputUpdate(cfg *config.Config, t *ticket.Ticket, req web.UpdateTicketRequest) bool {
	if req.Inputs != nil {
		return true
	}
	if req.Pipeline == nil {
		return false
	}
	target := config.ClearNone(*req.Pipeline)
	return target != t.Pipeline && (len(cfg.Pipelines[target].Inputs) > 0 || len(cfg.Pipelines[t.Pipeline].Inputs) > 0 || len(t.Inputs) > 0)
}

func prepareInputUpdate(ctx context.Context, cfg *config.Config, before *ticket.Ticket, req web.UpdateTicketRequest, handover branchHandover) (*preparedInputUpdate, error) {
	if !needsInputUpdate(cfg, before, req) {
		return nil, nil
	}
	pipeline := before.Pipeline
	if req.Pipeline != nil {
		pipeline = config.ClearNone(*req.Pipeline)
		if _, ok := cfg.Pipelines[pipeline]; !ok && pipeline != "" {
			return nil, fmt.Errorf("%w %q", web.ErrUnknownPipeline, pipeline)
		}
	}
	defs := slices.Clone(cfg.Pipelines[pipeline].Inputs)
	if err := inputUpdateAllowed(before); err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(defs))
	for _, def := range defs {
		known[def.ID] = true
	}
	if tmpl, ok := cfg.Templates[before.Template]; ok {
		for _, def := range tmpl.Inputs {
			if !known[def.ID] {
				// Template requirements apply to the generated brief, which an
				// input edit or workflow switch does not generate again.
				def.Required = false
				defs = append(defs, def)
				known[def.ID] = true
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(before.Inputs)) {
		if !known[id] {
			inputType := config.InputText
			if kind := checkoutKind(before.Inputs[id]); kind != "" {
				inputType = kind
			} else if _, ok := before.Inputs[id].(bool); ok {
				inputType = config.InputBoolean
			} else if _, ok := before.Inputs[id].(ticket.FileInput); ok {
				inputType = config.InputFile
			} else if _, ok := before.Inputs[id].(ticket.GitHubPRRefInput); ok {
				inputType = config.InputGitHubPRRef
			}
			defs = append(defs, config.InputDefinition{ID: id, Type: inputType})
		}
	}
	// Without a readable record the lookup reports the ticket's checkout as
	// occupied; guardInputUpdateLocked reports the unreadable record.
	own, _ := readTicketCheckout(cfg, before.ID)
	stored := before.Inputs
	if stored == nil {
		stored = ticket.InputValues{}
	}
	values, binding, err := resolveInputPatch(ctx, cfg, defs, stored, req.Inputs, own, handover, boardTicketExists(cfg))
	if err != nil {
		return nil, err
	}
	if err := checkoutDeclarationConflict(cfg.Pipelines[pipeline].Inputs, values); err != nil {
		return nil, err
	}
	prepared := &preparedInputUpdate{before: before, values: values, binding: binding}
	if binding != nil {
		prepared.commonDir, _ = worktree.CommonDir(config.ExpandTilde(binding.Path))
	}
	return prepared, nil
}

func inputUpdateAllowed(t *ticket.Ticket) error {
	if t.Kind == "" && !t.IsRunning() && t.InvocationID == "" && t.AnnotationReturnStatus == "" && !t.HasWorkflowWaitAuthority() {
		switch t.Status { //nolint:exhaustive // Other statuses cannot edit inputs.
		case ticket.StatusOpen, ticket.StatusTodo, ticket.StatusPaused, ticket.StatusHumanReview:
			return nil
		}
	}
	return fmt.Errorf("%w: cannot edit workflow inputs on ticket %s in status %s", web.ErrInvalidState, t.ID, t.Status)
}

func (p *preparedInputUpdate) apply(cfg *config.Config, t *ticket.Ticket, req web.UpdateTicketRequest) error {
	if p != nil {
		before := p.before
		if before.Template != t.Template || before.Pipeline != t.Pipeline || before.Path != t.Path ||
			before.Branch != t.Branch || before.BaseBranch != t.BaseBranch || !reflect.DeepEqual(before.Inputs, t.Inputs) {
			return fmt.Errorf("%w: ticket workflow or inputs changed during lookup; retry the edit", web.ErrInvalidState)
		}
		if err := inputUpdateAllowed(t); err != nil {
			return err
		}
		if p.binding != nil && req.Body == nil && req.Description == nil {
			if err := refreshCheckoutTemplateDescription(cfg, t, p.values); err != nil {
				return err
			}
		}
		if !reflect.DeepEqual(t.Inputs, p.values) {
			if err := t.SetField("inputs", p.values); err != nil {
				return err
			}
		}
		if b := p.binding; b != nil {
			for _, field := range []struct{ name, value string }{{"path", b.Path}, {"branch", b.Branch}, {"base_branch", b.Base}} {
				if err := t.SetField(field.name, field.value); err != nil {
					return err
				}
			}
			req.Path, req.Branch, req.BaseBranch = nil, nil, nil
		}
		req.Inputs = nil
	}
	return applyTicketUpdate(cfg, t, req)
}

// checkoutRevision splits a checkout input into what it targets and the
// commits it records. Only a target change can make a generated brief wrong.
func checkoutRevision(values ticket.InputValues) (kind, target, revision string, value any) {
	id := values.CheckoutInputID()
	switch v := values[id].(type) {
	case ticket.GitHubPRInput:
		return config.InputGitHubPR, v.URL + "\x00" + v.Branch + "\x00" + v.Base, v.Head, v
	case ticket.GitBranchInput:
		return config.InputGitBranch, v.Project + "\x00" + v.Branch + "\x00" + v.Base,
			v.Source + "\x00" + v.SHA + "\x00" + v.OriginSHA + "\x00" + v.BaseSHA, v
	}
	return "", "", "", nil
}

func refreshCheckoutTemplateDescription(cfg *config.Config, t *ticket.Ticket, values ticket.InputValues) error {
	beforeKind, beforeTarget, beforeRevision, _ := checkoutRevision(t.Inputs)
	kind, target, revision, after := checkoutRevision(values)
	if beforeKind == "" || kind == "" || t.Template == "" {
		return nil
	}
	retarget := beforeKind != kind || beforeTarget != target
	if !retarget && beforeRevision == revision {
		return nil
	}
	conflict := fmt.Errorf("%w: this ticket's generated brief may refer to the old pull request or branch; create a new ticket or update the description and input together", web.ErrInvalidState)
	tmpl, ok := cfg.Templates[t.Template]
	if !ok {
		if retarget {
			return conflict
		}
		return nil
	}
	defs := append(slices.Clone(cfg.Pipelines[tmpl.Pipeline].Inputs), tmpl.Inputs...)
	oldTitle, oldBody, err := tmpl.Render(defs, templateInputFields(t.Inputs))
	if err != nil {
		return err
	}
	updated := values.Clone()
	declared := false
	for _, def := range defs {
		if def.Type == kind {
			updated[def.ID] = after
			declared = true
		}
	}
	newTitle, newBody, err := tmpl.Render(defs, templateInputFields(updated))
	if err != nil {
		return err
	}
	if strings.TrimSpace(newTitle) == "" || strings.ContainsAny(newTitle, "\r\n") {
		return conflict
	}
	format := func(title, body string) string { return strings.TrimSpace("# "+title+"\n\n"+body) + "\n\n" }
	oldDescription, newDescription := format(oldTitle, oldBody), format(newTitle, newBody)
	if oldDescription == newDescription {
		return nil
	}
	if !declared {
		// The template cannot render the new kind of input.
		return conflict
	}
	description, _ := ticket.SplitDescription(t.Body)
	if strings.TrimSpace(description) != strings.TrimSpace(oldDescription) {
		if retarget {
			return conflict
		}
		return nil
	}
	return t.SetDescription(newDescription)
}

// Check the execution and checkout again inside the save so pickup cannot race the edit.
func (d *Daemon) guardInputUpdateLocked(cfg *config.Config, t *ticket.Ticket, update *preparedInputUpdate) error {
	id := t.ID
	_, live := d.liveRuns[id]
	_, recovering := d.recoveredReservations[id]
	if d.running[id] != nil || d.executions[id] != nil || live || recovering || d.launchBlocksRecovery(id) || d.claimedElsewhere(t) {
		return fmt.Errorf("%w: cannot edit workflow inputs until ticket %s stops", web.ErrInvalidState, id)
	}
	if update.binding == nil {
		return nil
	}
	checkout, err := readTicketCheckout(cfg, id)
	if err != nil {
		return fmt.Errorf("%w: cannot read the existing checkout for ticket %s", web.ErrInvalidState, id)
	}
	b := update.binding
	changesRepo := false
	if kind, _, _, before := checkoutRevision(t.Inputs); kind != "" {
		changesRepo = kind != b.Kind || checkoutTargetName(before) != b.Target
	}
	if checkout != nil {
		expectedPath := d.pullRequestCheckoutPath(filepath.Base(config.ExpandTilde(b.Path)), id)
		if changesRepo || checkout.Repository != update.commonDir || checkout.Branch != b.Branch || checkout.Path != expectedPath {
			return conflictingPRCheckout(id)
		}
	}
	marker := filepath.Join(config.ExpandTilde(cfg.LogsDir), id, "worktree.creating")
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		return conflictingPRCheckout(id)
	}
	if checkout == nil && (changesRepo || config.NormalizeRepoPath(t.Path) != config.NormalizeRepoPath(b.Path) || ticketBranch(cfg, t) != b.Branch) {
		// Older tickets may have a checkout without a record. Retargeting such
		// a ticket could leave local changes behind or reuse the wrong branch.
		if t.StartedAt != nil || t.CompletedAt != nil || t.Attempt > 0 || len(t.History) > 0 {
			return conflictingPRCheckout(id)
		}
		if t.Path != "" {
			oldPath := d.worktrees.Path(filepath.Base(config.ExpandTilde(t.Path)), id)
			if _, err := os.Lstat(oldPath); !errors.Is(err, os.ErrNotExist) {
				return conflictingPRCheckout(id)
			}
		}
	}
	return nil
}

func checkoutTargetName(value any) string {
	switch v := value.(type) {
	case ticket.GitHubPRInput:
		return strings.ToLower(v.Repo)
	case ticket.GitBranchInput:
		return v.Project
	}
	return ""
}

func conflictingPRCheckout(id string) error {
	return fmt.Errorf("%w: the existing checkout for ticket %s does not match the pull request or branch input; create a new ticket", web.ErrInvalidState, id)
}
