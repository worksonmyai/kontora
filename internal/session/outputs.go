package session

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/worksonmyai/kontora/internal/githubrepo"
	"github.com/worksonmyai/kontora/internal/runoutput"
)

var githubPRURL = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/pull/([1-9][0-9]*)$`)

func validGitHubPRURL(raw string) bool {
	match := githubPRURL.FindStringSubmatch(raw)
	if match == nil || !githubrepo.ValidSlug(match[1]) {
		return false
	}
	_, err := strconv.ParseInt(match[2], 10, 64)
	return err == nil
}

func validCommitSHA(sha string) bool {
	return (len(sha) == 40 || len(sha) == 64) && isHex(sha)
}

func isHex(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !strings.ContainsRune("0123456789abcdefABCDEF", r) })
}

func validBranchName(name string) bool {
	if !validResultText(name) || strings.TrimSpace(name) == "" || name == "@" || strings.HasPrefix(name, "-") ||
		strings.HasSuffix(name, ".") || strings.Contains(name, "..") || strings.Contains(name, "@{") ||
		strings.ContainsAny(name, ` ~^:?*[\`) || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r == '\x7f' }) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// ValidateOutputs checks the shape and size of a report without verifying its Git or GitHub claims.
func ValidateOutputs(outputs *runoutput.Outputs) error {
	if err := validateOutputFields(outputs); err != nil {
		return err
	}
	// Saved reports no longer have the original JSON. Count the compact encoding
	// without expanding characters such as < and & into HTML escapes.
	data, err := jsonv2.Marshal(outputs)
	if err != nil {
		return err
	}
	return checkResultBytes(data)
}

func validateOutputFields(outputs *runoutput.Outputs) error {
	if outputs == nil {
		return fmt.Errorf("outputs requires at least one delivery output")
	}
	commit, pr := outputs.Commit, outputs.PullRequest
	if commit != (runoutput.Commit{}) {
		if !validCommitSHA(commit.SHA) {
			return fmt.Errorf("outputs.commit.sha must be a full Git commit SHA")
		}
		if !validResultText(commit.Subject) || strings.TrimSpace(commit.Subject) == "" || strings.ContainsAny(commit.Subject, "\r\n") {
			return fmt.Errorf("outputs.commit.subject must be a nonblank single line")
		}
	}
	if pr != (runoutput.PullRequest{}) {
		if !validGitHubPRURL(pr.URL) {
			return fmt.Errorf("outputs.pull_request.url must be https://github.com/OWNER/REPO/pull/NUMBER")
		}
		if !validBranchName(pr.BaseBranch) || !validBranchName(pr.HeadBranch) {
			return fmt.Errorf("outputs.pull_request requires valid base_branch and head_branch names")
		}
		if !validCommitSHA(pr.HeadSHA) {
			return fmt.Errorf("outputs.pull_request.head_sha must be a full Git commit SHA")
		}
	}
	for _, list := range deliveryOutputLists(outputs) {
		if err := list.validate(); err != nil {
			return err
		}
	}
	if outputs.Empty() {
		return fmt.Errorf("outputs requires at least one delivery output")
	}
	return nil
}

const artifactPageKind = "kontora-page-v1"

func (inv Invocation) validateInvocationOutputs(result Result) error {
	if result.Outputs != nil && (!inv.AllowOutputs || inv.AutomationID != "" || inv.RunNumber != 0 || !safeInvocationComponent(inv.TicketID)) {
		return fmt.Errorf("outputs require a graph agent invocation")
	}
	if inv.ArtifactDir != "" {
		if !inv.canReportArtifact() {
			return fmt.Errorf("artifact requires a version 2 graph invocation without verdicts or exit-code completion")
		}
		if result.Outcome == "complete" {
			return inv.validateArtifactOutputs(result.Outputs)
		}
	} else if result.Outputs != nil {
		for _, doc := range result.Outputs.Documents {
			if doc.Kind == artifactPageKind {
				return fmt.Errorf("document kind %s is reserved for artifact nodes", artifactPageKind)
			}
		}
	}
	return inv.validateArtifactTitle()
}

func (inv Invocation) validateArtifactOutputs(outputs *runoutput.Outputs) error {
	if err := inv.validateArtifactTitle(); err != nil {
		return err
	}
	if outputs == nil || len(outputs.Documents) != 1 {
		return fmt.Errorf("artifact requires exactly one outputs.documents entry")
	}
	doc := outputs.Documents[0]
	if inv.ArtifactDir == "" || doc.Title != inv.ArtifactTitle {
		return fmt.Errorf("artifact document title must match the resolved node title %q", inv.ArtifactTitle)
	}
	if doc.Kind != artifactPageKind || doc.Path != "page.html" || doc.SHA256 == "" {
		return fmt.Errorf("artifact requires a %s document with path page.html and sha256", artifactPageKind)
	}
	other := *outputs
	other.Documents = nil
	if !other.Empty() {
		return fmt.Errorf("artifact cannot report other outputs")
	}
	return nil
}

// DecodeOutputs applies the agent report limits to a standalone outputs object.
// Plugin callbacks return diagnostic text separately from the report.
func DecodeOutputs(raw []byte) (*runoutput.Outputs, error) {
	if err := checkResultBytes(raw); err != nil {
		return nil, fmt.Errorf("outputs: %w", err)
	}
	out, err := decodeOutputs(raw)
	if err != nil {
		return nil, err
	}
	if err := validateOutputFields(out); err != nil {
		return nil, err
	}
	return out, nil
}

func decodeOutputs(raw json.RawMessage) (*runoutput.Outputs, error) {
	out := &runoutput.Outputs{}
	lists := deliveryOutputLists(out)
	keys := make([]string, 0, 2+len(lists))
	keys = append(keys, "commit", "pull_request")
	for _, list := range lists {
		keys = append(keys, list.key)
	}
	fields, err := strictObject(raw, "outputs", keys...)
	if err != nil {
		return nil, err
	}
	if commit, ok := fields["commit"]; ok {
		values, err := decodeOutputFields(commit, "outputs.commit", "sha", "subject")
		if err != nil {
			return nil, err
		}
		out.Commit = runoutput.Commit{SHA: values[0], Subject: values[1]}
	}
	if pr, ok := fields["pull_request"]; ok {
		values, err := decodeOutputFields(pr, "outputs.pull_request", "url", "base_branch", "head_branch", "head_sha")
		if err != nil {
			return nil, err
		}
		out.PullRequest = runoutput.PullRequest{URL: values[0], BaseBranch: values[1], HeadBranch: values[2], HeadSHA: values[3]}
	}
	for _, list := range lists {
		if raw, ok := fields[list.key]; ok {
			if err := list.decode(raw); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func decodeOutputFields(raw json.RawMessage, name string, keys ...string) ([]string, error) {
	fields, err := strictObject(raw, name, keys...)
	if err != nil {
		return nil, err
	}
	values := make([]string, len(keys))
	for i, key := range keys {
		value, err := strictString(fields, key, name)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(value) == "" {
			return nil, fmt.Errorf("%s requires nonblank %s", name, key)
		}
		values[i] = value
	}
	return values, nil
}

type outputList struct {
	key      string
	decode   func(json.RawMessage) error
	validate func() error
}

type outputField struct {
	key   string
	value *string
	rule  outputRule
}

type outputRule struct {
	constraint string
	valid      func(string) bool
	optional   bool
}

func optionalOutput(rule outputRule) outputRule {
	rule.optional = true
	return rule
}

var (
	outputText   = outputRule{}
	outputURL    = outputRule{constraint: "an absolute HTTPS URL with a host and without credentials or a query string", valid: validOutputURL}
	outputPath   = outputRule{constraint: "a clean worktree-relative path without traversal", valid: validOutputPath}
	outputSHA    = outputRule{constraint: "a full Git commit SHA", valid: validCommitSHA}
	outputHash   = outputRule{constraint: "64 hex digits", valid: func(s string) bool { return len(s) == 64 && isHex(s) }}
	outputBranch = outputRule{constraint: "a valid Git branch name", valid: validBranchName}
	outputTime   = outputRule{constraint: "an RFC 3339 timestamp with uppercase T and Z and no leap seconds", valid: validOutputTime}
	outputStatus = outputRule{constraint: "one of queued, running, passed, failed, cancelled, skipped, or other", valid: func(s string) bool {
		switch s {
		case "queued", "running", "passed", "failed", "cancelled", "skipped", "other":
			return true
		default:
			return false
		}
	}}
)

func deliveryOutputLists(out *runoutput.Outputs) []outputList {
	return []outputList{
		deliveryList("ci", &out.CI, func(e *runoutput.CIRun) []outputField {
			return []outputField{{"name", &e.Name, outputText}, {"url", &e.URL, outputURL}, {"sha", &e.SHA, outputSHA}, {"status", &e.Status, outputStatus}}
		}, nil),
		deliveryList("artifacts", &out.Artifacts, func(e *runoutput.Artifact) []outputField {
			return []outputField{{"name", &e.Name, outputText}, {"url", &e.URL, optionalOutput(outputURL)}, {"path", &e.Path, optionalOutput(outputPath)},
				{"media_type", &e.MediaType, optionalOutput(outputText)}, {"sha256", &e.SHA256, optionalOutput(outputHash)}}
		}, func(e *runoutput.Artifact) bool { return (e.URL != "") != (e.Path != "") }),
		deliveryList("documents", &out.Documents, func(e *runoutput.Document) []outputField {
			return []outputField{{"title", &e.Title, outputText}, {"url", &e.URL, optionalOutput(outputURL)}, {"path", &e.Path, optionalOutput(outputPath)},
				{"kind", &e.Kind, optionalOutput(outputText)}, {"sha256", &e.SHA256, optionalOutput(outputHash)}}
		}, func(e *runoutput.Document) bool { return (e.URL != "") != (e.Path != "") }),
		deliveryList("issues", &out.Issues, func(e *runoutput.Issue) []outputField {
			return []outputField{{"title", &e.Title, outputText}, {"url", &e.URL, outputURL}}
		}, nil),
		deliveryList("pushes", &out.Pushes, func(e *runoutput.Push) []outputField {
			return []outputField{{"repository", &e.Repository, outputURL}, {"branch", &e.Branch, outputBranch}, {"sha", &e.SHA, outputSHA}}
		}, nil),
		deliveryList("previews", &out.Previews, func(e *runoutput.Preview) []outputField {
			return []outputField{{"url", &e.URL, outputURL}, {"sha", &e.SHA, outputSHA},
				{"environment", &e.Environment, optionalOutput(outputText)}, {"expires_at", &e.ExpiresAt, optionalOutput(outputTime)}}
		}, nil),
		deliveryList("deployments", &out.Deployments, func(e *runoutput.Deployment) []outputField {
			return []outputField{{"environment", &e.Environment, outputText}, {"sha", &e.SHA, outputSHA}, {"url", &e.URL, outputURL},
				{"deployed_at", &e.DeployedAt, optionalOutput(outputTime)}}
		}, nil),
		deliveryList("releases", &out.Releases, func(e *runoutput.Release) []outputField {
			return []outputField{{"tag", &e.Tag, outputText}, {"sha", &e.SHA, outputSHA}, {"url", &e.URL, outputURL},
				{"version", &e.Version, optionalOutput(outputText)}}
		}, nil),
	}
}

func deliveryList[T any](key string, entries *[]T, fields func(*T) []outputField, hasOneReference func(*T) bool) outputList {
	name := "outputs." + key
	return outputList{
		key: key,
		decode: func(raw json.RawMessage) error {
			var items []json.RawMessage
			if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
				return fmt.Errorf("%s must be an array", name)
			}
			*entries = make([]T, len(items))
			for i, item := range items {
				if err := decodeOutputEntry(item, fmt.Sprintf("%s[%d]", name, i), fields(&(*entries)[i])); err != nil {
					return err
				}
			}
			return nil
		},
		validate: func() error {
			if *entries != nil && len(*entries) == 0 {
				return fmt.Errorf("%s must not be empty", name)
			}
			for i := range *entries {
				entry := &(*entries)[i]
				for _, field := range fields(entry) {
					if problem := field.problem(); problem != "" {
						return fmt.Errorf("%s[%d].%s must be %s", name, i, field.key, problem)
					}
				}
				if hasOneReference != nil && !hasOneReference(entry) {
					return fmt.Errorf("%s[%d] requires exactly one of url or path", name, i)
				}
			}
			return nil
		},
	}
}

func decodeOutputEntry(raw json.RawMessage, name string, fields []outputField) error {
	keys := make([]string, 0, len(fields))
	for _, field := range fields {
		keys = append(keys, field.key)
	}
	values, err := strictObject(raw, name, keys...)
	if err != nil {
		return err
	}
	for _, field := range fields {
		if _, present := values[field.key]; !present {
			continue
		}
		value, err := strictString(values, field.key, name)
		if err != nil {
			return err
		}
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s.%s must be nonblank", name, field.key)
		}
		*field.value = value
	}
	return nil
}

func (f outputField) problem() string {
	value := *f.value
	if f.rule.optional && value == "" {
		return ""
	}
	if !validResultText(value) || strings.TrimSpace(value) == "" {
		return "a nonblank Unicode string without NUL"
	}
	if f.rule.valid != nil && !f.rule.valid(value) {
		return f.rule.constraint
	}
	return ""
}

func validOutputURL(raw string) bool {
	if strings.ContainsRune(raw, '\\') || strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.ForceQuery || u.RawQuery != "" {
		return false
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, `[]<>"`) || strings.ContainsFunc(host, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	// url.Parse validates bracketed IPv6 literals and the port syntax.
	return strings.HasPrefix(u.Host, "[") || !strings.ContainsAny(host, ":%")
}

func validOutputPath(raw string) bool {
	// Use slash-separated paths regardless of the daemon's operating system.
	first, _, _ := strings.Cut(raw, "/")
	return raw != "." && raw != ".." && !path.IsAbs(raw) && path.Clean(raw) == raw &&
		!strings.HasPrefix(raw, "../") && !strings.ContainsAny(first, ":") && !strings.ContainsRune(raw, '\\') &&
		!strings.ContainsFunc(raw, unicode.IsControl)
}

var outputTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func validOutputTime(raw string) bool {
	_, err := time.Parse(time.RFC3339, raw)
	return err == nil && outputTimestamp.MatchString(raw)
}
