package web

import (
	"context"
	"net/http"
)

type GitHubPRInfo struct {
	URL    string `json:"url"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	Head   string `json:"head"`
	Base   string `json:"base"`
	SHA    string `json:"sha"`
	State  string `json:"state"`
	Fork   string `json:"fork,omitempty"`
	// HeadRepo is set for a reference lookup, which accepts forks.
	HeadRepo string `json:"head_repo,omitempty"`
	Path     string `json:"path,omitempty"`
	Project  string `json:"project,omitempty"`
}

type PRLookupResult struct {
	Status string        `json:"status"`
	PR     *GitHubPRInfo `json:"pr,omitempty"`
	Error  string        `json:"error,omitempty"`
	// Matches lists the candidates of an ambiguous branch or ticket lookup.
	// The client must choose one by its URL.
	Matches []GitHubPRInfo `json:"matches,omitempty"`
	// Source says how the pull request was found: link, branch, input or delivery.
	Source string `json:"source,omitempty"`
	// Blocker explains why a checkout of the pull request cannot start now.
	// Such a ticket can only be saved as a draft.
	Blocker string `json:"blocker,omitempty"`
	// Input names the reference input whose recheck failed during a
	// preview or creation. It is empty for the checkout pull request.
	Input string `json:"input,omitempty"`
}

// PRLookupQuery names a pull request by exactly one of a link, a configured
// project with an exact head branch, or a source ticket on the board.
// Ticket is the edited ticket, whose own checkout is not a conflict.
type PRLookupQuery struct {
	URL     string
	Project string
	Branch  string
	Source  string
	Mode    string
	Ticket  string
}

type PRLookupError struct{ Result PRLookupResult }

func (e *PRLookupError) Error() string { return e.Result.Error }

type PRLookupService interface {
	LookupPullRequest(context.Context, PRLookupQuery) PRLookupResult
}

func (s *Server) handlePRLookup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, ok := s.svc.(PRLookupService)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, PRLookupResult{Status: "network", Error: "Pull request lookup is unavailable."})
		return
	}
	q := r.URL.Query()
	query := PRLookupQuery{URL: q.Get("url"), Project: q.Get("project"), Branch: q.Get("branch"), Source: q.Get("source"),
		Mode: q.Get("mode"), Ticket: q.Get("ticket")}
	forms := 0
	for _, set := range []bool{query.URL != "", query.Project != "" || query.Branch != "", query.Source != ""} {
		if set {
			forms++
		}
	}
	switch {
	case forms != 1 || (query.URL == "" && query.Source == "" && (query.Project == "" || query.Branch == "")):
		writeJSON(w, http.StatusOK, PRLookupResult{Status: "invalid", Error: "Give a pull request link, a project and head branch, or a source ticket."})
	case query.Mode != "" && query.Mode != "checkout" && query.Mode != "reference":
		writeJSON(w, http.StatusOK, PRLookupResult{Status: "invalid", Error: "mode must be checkout or reference."})
	default:
		writeJSON(w, http.StatusOK, svc.LookupPullRequest(r.Context(), query))
	}
}

func writePRLookupError(w http.ResponseWriter, err *PRLookupError) {
	status := http.StatusConflict
	if err.Result.Status == "invalid" {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, err.Result)
}
