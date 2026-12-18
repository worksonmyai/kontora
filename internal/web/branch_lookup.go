package web

import (
	"context"
	"net/http"
)

// GitBranchInfo is a verified git_branch lookup. Project is the configured
// project key and Path its configured path.
type GitBranchInfo struct {
	Project   string `json:"project"`
	Path      string `json:"path"`
	Branch    string `json:"branch"`
	Source    string `json:"source"`
	SHA       string `json:"sha"`
	OriginSHA string `json:"origin_sha,omitempty"`
	Base      string `json:"base"`
	BaseSHA   string `json:"base_sha"`
}

type BranchLookupResult struct {
	Status string         `json:"status"`
	Branch *GitBranchInfo `json:"branch,omitempty"`
	Error  string         `json:"error,omitempty"`
}

type BranchLookupError struct{ Result BranchLookupResult }

func (e *BranchLookupError) Error() string { return e.Result.Error }

type BranchLookupService interface {
	LookupBranch(ctx context.Context, project, branch, base, ticketID string) BranchLookupResult
}

func (s *Server) handleBranchLookup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, ok := s.svc.(BranchLookupService)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, BranchLookupResult{Status: "network", Error: "Branch lookup is unavailable."})
		return
	}
	q := r.URL.Query()
	writeJSON(w, http.StatusOK, svc.LookupBranch(r.Context(), q.Get("project"), q.Get("branch"), q.Get("base"), q.Get("ticket")))
}

func writeBranchLookupError(w http.ResponseWriter, err *BranchLookupError) {
	status := http.StatusConflict
	if err.Result.Status == "invalid" {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, err.Result)
}
