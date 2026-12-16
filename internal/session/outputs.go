package session

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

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
	return (len(sha) == 40 || len(sha) == 64) &&
		!strings.ContainsFunc(sha, func(r rune) bool { return !strings.ContainsRune("0123456789abcdefABCDEF", r) })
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

// ValidateOutputs checks the shape of a delivery report without verifying its Git or GitHub claims.
func ValidateOutputs(outputs *runoutput.Outputs) error {
	if outputs == nil || *outputs == (runoutput.Outputs{}) {
		return fmt.Errorf("outputs requires commit or pull_request")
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
	return nil
}

func decodeOutputs(raw json.RawMessage) (*runoutput.Outputs, error) {
	fields, err := strictObject(raw, "outputs", "commit", "pull_request")
	if err != nil {
		return nil, err
	}
	out := &runoutput.Outputs{}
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
