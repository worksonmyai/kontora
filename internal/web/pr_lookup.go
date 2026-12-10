package web

import (
	"context"
	"net/http"
)

type GitHubPRInfo struct {
	URL     string `json:"url"`
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Head    string `json:"head"`
	Base    string `json:"base"`
	SHA     string `json:"sha"`
	State   string `json:"state"`
	Fork    string `json:"fork,omitempty"`
	Path    string `json:"path,omitempty"`
	Project string `json:"project,omitempty"`
}

type PRLookupResult struct {
	Status string        `json:"status"`
	PR     *GitHubPRInfo `json:"pr,omitempty"`
	Error  string        `json:"error,omitempty"`
}

type PRLookupError struct{ Result PRLookupResult }

func (e *PRLookupError) Error() string { return e.Result.Error }

type PRLookupService interface {
	LookupPullRequest(context.Context, string) PRLookupResult
}

func (s *Server) handlePRLookup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, ok := s.svc.(PRLookupService)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, PRLookupResult{Status: "network", Error: "Pull request lookup is unavailable."})
		return
	}
	writeJSON(w, http.StatusOK, svc.LookupPullRequest(r.Context(), r.URL.Query().Get("url")))
}

func writePRLookupError(w http.ResponseWriter, err *PRLookupError) {
	status := http.StatusConflict
	if err.Result.Status == "invalid" {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, err.Result)
}
