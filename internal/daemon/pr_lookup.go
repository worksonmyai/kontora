package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/githubrepo"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/web"
)

const prLookupTimeout = 10 * time.Second

var githubSHA = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
var githubPRNumber = regexp.MustCompile(`^[0-9]+$`)

type githubPRLink struct {
	repo   string
	number int
}

func parseGitHubPRURL(raw string) (githubPRLink, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 4096 || strings.Contains(raw, "\\") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return githubPRLink{}, false
	}
	lower := strings.ToLower(raw)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		(!strings.EqualFold(u.Host, "github.com") && !strings.EqualFold(u.Host, "www.github.com")) {
		return githubPRLink{}, false
	}
	parts := strings.SplitN(u.EscapedPath(), "/", 6)
	if len(parts) < 5 || parts[0] != "" || parts[3] != "pull" || !githubPRNumber.MatchString(parts[4]) {
		return githubPRLink{}, false
	}
	repo := parts[1] + "/" + parts[2]
	number, err := strconv.Atoi(parts[4])
	if err != nil || number <= 0 || !githubrepo.ValidSlug(repo) {
		return githubPRLink{}, false
	}
	return githubPRLink{repo: strings.ToLower(repo), number: number}, true
}

func (l githubPRLink) url() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", l.repo, l.number)
}

func (d *Daemon) LookupPullRequest(ctx context.Context, raw string) web.PRLookupResult {
	return lookupPullRequest(ctx, d.config(), raw)
}

type githubPullResponse struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Merged bool   `json:"merged"`
	Head   struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

func lookupPullRequest(ctx context.Context, cfg *config.Config, raw string) web.PRLookupResult {
	link, ok := parseGitHubPRURL(raw)
	if !ok {
		return prLookupFailure("invalid", "Not a pull request link. Use https://github.com/OWNER/REPO/pull/NUMBER.")
	}
	projectID, project, ok := cfg.ProjectForGitHubRepo(link.repo)
	if !ok {
		return prLookupFailure("unconfigured", fmt.Sprintf("%s is not set up in Kontora. Add it under projects in the daemon config, then retry.", link.repo))
	}
	link.repo = project.GitHubRepository(projectID)
	ctx, cancel := context.WithTimeout(ctx, prLookupTimeout)
	defer cancel()
	response, failure := requestGitHubPull(ctx, link)
	if failure.Status != "" {
		return failure
	}
	pr := &web.GitHubPRInfo{
		URL: link.url(), Repo: link.repo, Number: link.number, Title: response.Title,
		Head: response.Head.Ref, Base: response.Base.Ref, SHA: strings.ToLower(response.Head.SHA),
		State: response.State, Path: project.Path, Project: projectID,
	}
	if response.Merged {
		pr.State = "merged"
	}
	if pr.State == "merged" || pr.State == "closed" {
		return web.PRLookupResult{Status: pr.State, PR: pr, Error: fmt.Sprintf("PR #%d is %s. Kontora only runs on open pull requests.", pr.Number, pr.State)}
	}
	if pr.State != "open" {
		return invalidGitHubResponse()
	}
	if !strings.EqualFold(response.Head.Repo.FullName, link.repo) {
		message := "The pull request's head repository is unavailable. Kontora cannot run on this pull request."
		if githubrepo.ValidSlug(response.Head.Repo.FullName) {
			pr.Fork = response.Head.Repo.FullName
			message = fmt.Sprintf("PR #%d comes from the fork %s. Kontora cannot run on pull requests from forks.", pr.Number, pr.Fork)
		}
		return web.PRLookupResult{Status: "fork", PR: pr, Error: message}
	}
	if !githubSHA.MatchString(pr.SHA) || strings.EqualFold(pr.Head, pr.Base) || !validPRBranch(ctx, pr.Head) || !validPRBranch(ctx, pr.Base) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return classifyGitHubError(ctx, link, ctx.Err())
		}
		return invalidGitHubResponse()
	}
	return web.PRLookupResult{Status: "found", PR: pr}
}

func requestGitHubPull(ctx context.Context, link githubPRLink) (githubPullResponse, web.PRLookupResult) {
	endpoint := fmt.Sprintf("repos/%s/pulls/%d", link.repo, link.number)
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "--method", "GET", endpoint)
	cmd.WaitDelay = 250 * time.Millisecond
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_NO_EXTENSION_UPDATE_NOTIFIER=1", "GH_DEBUG=")
	data, err := cmd.Output()
	if err != nil {
		return githubPullResponse{}, classifyGitHubError(ctx, link, err)
	}
	var response githubPullResponse
	if err := json.Unmarshal(data, &response); err != nil || response.Number != link.number {
		return githubPullResponse{}, invalidGitHubResponse()
	}
	if !strings.EqualFold(response.Base.Repo.FullName, link.repo) {
		return githubPullResponse{}, prLookupFailure("unconfigured", "GitHub returned a pull request for a different repository. Check the project's github_repo setting.")
	}
	return response, web.PRLookupResult{}
}

func (r githubPullResponse) provesDeliveryMerge(link githubPRLink, pr runoutput.PullRequest) bool {
	return r.Merged && r.State == "closed" && strings.EqualFold(r.Head.Repo.FullName, link.repo) &&
		r.Head.Ref == pr.HeadBranch && strings.EqualFold(r.Head.SHA, pr.HeadSHA) && r.Base.Ref == pr.BaseBranch
}

func validPRBranch(ctx context.Context, branch string) bool {
	if branch == "" || strings.EqualFold(branch, "HEAD") || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "refs/") {
		return false
	}
	return exec.CommandContext(ctx, "git", "check-ref-format", "refs/heads/"+branch).Run() == nil
}

func classifyGitHubError(ctx context.Context, link githubPRLink, err error) web.PRLookupResult {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return prLookupFailure("network", "Lookup failed: GitHub did not answer within 10 seconds.")
	}
	if errors.Is(err, exec.ErrNotFound) {
		return prLookupFailure("auth", "Install the GitHub CLI on the daemon host and sign in with gh auth login, then retry.")
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		message := strings.ToLower(string(exit.Stderr))
		switch {
		case strings.Contains(message, "http 404"):
			return prLookupFailure("notfound", fmt.Sprintf("GitHub did not return %s#%d. The pull request does not exist, or the GitHub account on the daemon host cannot see it.", link.repo, link.number))
		case strings.Contains(message, "http 401"), strings.Contains(message, "bad credentials"), strings.Contains(message, "gh auth login"), strings.Contains(message, "resource not accessible"):
			return prLookupFailure("auth", "Check the GitHub CLI sign-in and repository access on the daemon host, then retry.")
		}
	}
	return prLookupFailure("network", "Could not reach GitHub. Try the lookup again.")
}

func prLookupFailure(status, message string) web.PRLookupResult {
	return web.PRLookupResult{Status: status, Error: message}
}

func invalidGitHubResponse() web.PRLookupResult {
	return prLookupFailure("network", "GitHub did not return usable pull request details. Try the lookup again.")
}
