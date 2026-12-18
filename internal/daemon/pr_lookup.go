package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/githubrepo"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
	"github.com/worksonmyai/kontora/internal/worktree"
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

// LookupPullRequest resolves a pull request by link, by a configured project
// and exact head branch, or from a source ticket's saved evidence. A checkout
// lookup also reports, without fetching, whether the checkout could start now.
func (d *Daemon) LookupPullRequest(ctx context.Context, q web.PRLookupQuery) web.PRLookupResult {
	cfg := d.config()
	mode := q.Mode
	if mode == "" {
		mode = config.InputModeCheckout
	}
	var result web.PRLookupResult
	switch {
	case q.Source != "":
		result = lookupSourceTicketPullRequest(ctx, cfg, q.Source, mode)
	case q.Project != "" || q.Branch != "":
		result = lookupPullRequestByBranch(ctx, cfg, q.Project, q.Branch, mode)
	default:
		result = lookupPullRequestMode(ctx, cfg, q.URL, mode)
		result.Source = "link"
	}
	if mode == config.InputModeCheckout && result.Status == "found" && result.PR != nil {
		own := ""
		if ticket.IsSafeID(q.Ticket) {
			own = q.Ticket
		}
		values := ticket.InputValues{"pull_request": prCheckoutInput(result.PR)}
		result.Blocker = d.checkoutPreflight(ctx, cfg, values, result.PR.Path, own)
	}
	return result
}

func prCheckoutInput(pr *web.GitHubPRInfo) ticket.GitHubPRInput {
	return ticket.GitHubPRInput{URL: pr.URL, Head: pr.SHA, Repo: pr.Repo, Number: pr.Number, Title: pr.Title, Branch: pr.Head, Base: pr.Base}
}

func prReferenceInput(pr *web.GitHubPRInfo) ticket.GitHubPRRefInput {
	return ticket.GitHubPRRefInput{URL: pr.URL, Repo: pr.Repo, Number: pr.Number, Title: pr.Title, State: pr.State,
		HeadRepo: pr.HeadRepo, HeadBranch: pr.Head, HeadSHA: pr.SHA, BaseBranch: pr.Base}
}

type githubPullResponse struct {
	Number   int     `json:"number"`
	Title    string  `json:"title"`
	State    string  `json:"state"`
	Merged   bool    `json:"merged"`
	MergedAt *string `json:"merged_at"`
	Head     struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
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

func (r githubPullResponse) headRepo() string {
	if r.Head.Repo == nil {
		return ""
	}
	return r.Head.Repo.FullName
}

func (r githubPullResponse) state() string {
	if r.Merged || r.MergedAt != nil {
		return "merged"
	}
	return r.State
}

func lookupPullRequest(ctx context.Context, cfg *config.Config, raw string) web.PRLookupResult {
	return lookupPullRequestMode(ctx, cfg, raw, config.InputModeCheckout)
}

// lookupPullRequestMode checks a link. A checkout needs an open pull request
// from the configured repository. A reference also accepts forks, closed and
// merged pull requests, but its base repository must still be configured.
func lookupPullRequestMode(ctx context.Context, cfg *config.Config, raw, mode string) web.PRLookupResult {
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
		State: response.state(), Path: project.Path, Project: projectID,
	}
	if pr.State != "open" && pr.State != "closed" && pr.State != "merged" {
		return invalidGitHubResponse()
	}
	if mode == config.InputModeReference {
		return verifyPullRequestReference(ctx, link, response, pr)
	}
	if pr.State == "merged" || pr.State == "closed" {
		return web.PRLookupResult{Status: pr.State, PR: pr, Error: fmt.Sprintf("PR #%d is %s. Kontora only runs on open pull requests.", pr.Number, pr.State)}
	}
	if !strings.EqualFold(response.headRepo(), link.repo) {
		message := "The pull request's head repository is unavailable. Kontora cannot run on this pull request."
		if githubrepo.ValidSlug(response.headRepo()) {
			pr.Fork = response.headRepo()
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

// verifyPullRequestReference accepts any state and head repository GitHub can
// still name. A deleted fork cannot be verified, so it needs a new choice.
func verifyPullRequestReference(ctx context.Context, link githubPRLink, response githubPullResponse, pr *web.GitHubPRInfo) web.PRLookupResult {
	head := response.headRepo()
	if !githubrepo.ValidSlug(head) {
		return web.PRLookupResult{Status: "unverifiable", PR: pr, Error: fmt.Sprintf("GitHub no longer names the head repository of PR #%d, so Kontora cannot verify its commits. Choose another pull request.", pr.Number)}
	}
	pr.HeadRepo = strings.ToLower(head)
	if !strings.EqualFold(head, link.repo) {
		pr.Fork = pr.HeadRepo
	}
	if !githubSHA.MatchString(pr.SHA) || !validPRBranch(ctx, pr.Head) || !validPRBranch(ctx, pr.Base) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return classifyGitHubError(ctx, link, ctx.Err())
		}
		return invalidGitHubResponse()
	}
	return web.PRLookupResult{Status: "found", PR: pr}
}

const prBranchLookupLimit = 30

// lookupPullRequestByBranch finds pull requests of the project's repository
// whose head is exactly branch in that repository. One match is looked up by
// its link. Several matches are returned for the user to choose from.
func lookupPullRequestByBranch(ctx context.Context, cfg *config.Config, projectID, branch, mode string) web.PRLookupResult {
	project, ok := cfg.Projects[projectID]
	if !ok || projectID == "" {
		return prLookupFailure("unconfigured", fmt.Sprintf("Project %q is not set up in Kontora. Choose a configured project.", projectID))
	}
	repo := project.GitHubRepository(projectID)
	if repo == "" {
		return prLookupFailure("unconfigured", fmt.Sprintf("Project %q has no github_repo. Set it to OWNER/REPO in the daemon config, or paste the pull request link.", projectID))
	}
	if worktree.ValidateBranchName(branch) != nil {
		return prLookupFailure("invalid", fmt.Sprintf("%q is not a valid branch name.", branch))
	}
	owner, _, _ := strings.Cut(repo, "/")
	lookupCtx, cancel := context.WithTimeout(ctx, prLookupTimeout)
	defer cancel()
	endpoint := fmt.Sprintf("repos/%s/pulls?state=all&per_page=%d&head=%s", repo, prBranchLookupLimit, url.QueryEscape(owner+":"+branch))
	data, err := runGitHubAPI(lookupCtx, endpoint)
	if err != nil {
		failure := classifyGitHubError(lookupCtx, githubPRLink{repo: repo}, err)
		if failure.Status == "notfound" {
			failure.Error = fmt.Sprintf("GitHub did not return pull requests for %s. Check the project's github_repo and the GitHub sign-in on the daemon host.", repo)
		}
		return failure
	}
	var list []githubPullResponse
	if err := json.Unmarshal(data, &list); err != nil {
		return invalidGitHubResponse()
	}
	var matches []web.GitHubPRInfo
	for _, r := range list {
		if r.Number <= 0 || r.Head.Ref != branch || !strings.EqualFold(r.headRepo(), repo) || !strings.EqualFold(r.Base.Repo.FullName, repo) {
			continue
		}
		matches = append(matches, web.GitHubPRInfo{
			URL: githubPRLink{repo: strings.ToLower(repo), number: r.Number}.url(), Repo: strings.ToLower(repo), Number: r.Number,
			Title: r.Title, Head: r.Head.Ref, Base: r.Base.Ref, SHA: strings.ToLower(r.Head.SHA), State: r.state(),
			Path: project.Path, Project: projectID,
		})
	}
	switch len(matches) {
	case 0:
		return prLookupFailure("notfound", fmt.Sprintf("No pull request in %s has the head branch %s. Paste the pull request link.", repo, branch))
	case 1:
		result := lookupPullRequestMode(ctx, cfg, matches[0].URL, mode)
		result.Source = "branch"
		return result
	}
	slices.SortFunc(matches, func(a, b web.GitHubPRInfo) int { return b.Number - a.Number })
	return web.PRLookupResult{Status: "ambiguous", Matches: matches, Source: "branch",
		Error: fmt.Sprintf("%d pull requests in %s have the head branch %s. Choose one.", len(matches), repo, branch)}
}

// lookupSourceTicketPullRequest uses only evidence the daemon recorded for
// the ticket: its pull request input or reference, then the pull request its
// current workflow execution delivered, then its project and exact branch.
// Notes and descriptions are never searched for links.
func lookupSourceTicketPullRequest(ctx context.Context, cfg *config.Config, id, mode string) web.PRLookupResult {
	if !ticket.IsSafeID(id) {
		return prLookupFailure("invalid", "Enter an exact ticket ID.")
	}
	stored, err := store.NewDiskRepo(config.ExpandTilde(cfg.TicketsDir)).GetRegular(id)
	if err != nil {
		return prLookupFailure("notfound", fmt.Sprintf("No ticket %s on this board.", id))
	}
	t := stored.Ticket
	var saved []string
	if pr := t.PullRequest(); pr != nil {
		saved = append(saved, pr.URL)
	}
	for _, key := range slices.Sorted(maps.Keys(t.Inputs.PullRequestRefs())) {
		saved = append(saved, t.Inputs[key].(ticket.GitHubPRRefInput).URL)
	}
	saved = slices.Compact(saved)
	switch {
	case len(saved) == 1:
		result := lookupPullRequestMode(ctx, cfg, saved[0], mode)
		result.Source = "input"
		return result
	case len(saved) > 1:
		matches := make([]web.GitHubPRInfo, 0, len(saved))
		for _, link := range saved {
			if l, ok := parseGitHubPRURL(link); ok {
				matches = append(matches, web.GitHubPRInfo{URL: l.url(), Repo: l.repo, Number: l.number})
			}
		}
		return web.PRLookupResult{Status: "ambiguous", Matches: matches, Source: "input",
			Error: fmt.Sprintf("Ticket %s names %d pull requests. Choose one.", id, len(matches))}
	}
	if delivery := selectDelivery(t, t.GraphState, nil); delivery.pullRequest.URL != "" && delivery.validate() == nil {
		result := lookupPullRequestMode(ctx, cfg, delivery.pullRequest.URL, mode)
		result.Source = "delivery"
		if result.PR != nil && result.PR.Head != delivery.pullRequest.HeadBranch {
			return web.PRLookupResult{Status: "changed", PR: result.PR, Source: "delivery",
				Error: fmt.Sprintf("Ticket %s delivered PR #%d from %s, but its head branch is now %s. Confirm the pull request by its link.", id, result.PR.Number, delivery.pullRequest.HeadBranch, result.PR.Head)}
		}
		return result
	}
	projectID, _, ok := cfg.ProjectFor(t.Path)
	if !ok {
		return prLookupFailure("unconfigured", fmt.Sprintf("Ticket %s has no saved pull request and its repository is not a configured project. Paste the pull request link.", id))
	}
	result := lookupPullRequestByBranch(ctx, cfg, projectID, ticketBranch(cfg, t), mode)
	result.Source = "branch"
	return result
}

func requestGitHubPull(ctx context.Context, link githubPRLink) (githubPullResponse, web.PRLookupResult) {
	data, err := runGitHubAPI(ctx, fmt.Sprintf("repos/%s/pulls/%d", link.repo, link.number))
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

func runGitHubAPI(ctx context.Context, endpoint string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "--method", "GET", endpoint)
	cmd.WaitDelay = 250 * time.Millisecond
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_NO_EXTENSION_UPDATE_NOTIFIER=1", "GH_DEBUG=")
	return cmd.Output()
}

func (r githubPullResponse) provesDeliveryMerge(link githubPRLink, pr runoutput.PullRequest) bool {
	return r.Merged && r.State == "closed" && strings.EqualFold(r.headRepo(), link.repo) &&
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
