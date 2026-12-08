package web

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

//go:embed whats_new.json
var whatsNewJSON []byte

type whatsNewRelease struct {
	Version string         `json:"version"`
	Date    string         `json:"date"`
	Items   []whatsNewItem `json:"items"`
}

type whatsNewItem struct {
	Area  string `json:"area"`
	Pipe  string `json:"pipe"`
	Title string `json:"title"`
	Body  string `json:"body"`
}

type whatsNewResponse struct {
	Version  string            `json:"version,omitempty"`
	Releases []whatsNewRelease `json:"releases,omitempty"`
}

func WithVersion(version string) ServerOption {
	return func(s *Server) error { s.version = releaseVersion(version); return nil }
}

func releaseVersion(value string) string {
	v := "v" + strings.TrimPrefix(value, "v")
	if semver.Prerelease(v) != "" || semver.Canonical(v) != v {
		return ""
	}
	return v
}

func (s *Server) handleWhatsNew(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	since := releaseVersion(r.URL.Query().Get("since"))
	response := whatsNewResponse{}
	if s.version == "" || (since != "" && semver.Compare(s.version, since) <= 0) {
		writeJSON(w, http.StatusOK, response)
		return
	}
	response.Version = strings.TrimPrefix(s.version, "v")
	// Without a baseline, the browser cannot distinguish an upgrade from a first visit.
	if since != "" {
		var releases []whatsNewRelease
		if err := json.Unmarshal(whatsNewJSON, &releases); err != nil {
			s.log.Error("read bundled release highlights", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "Could not read release highlights")
			return
		}
		for _, release := range releases {
			v := releaseVersion(release.Version)
			if v != "" && len(release.Items) > 0 && semver.Compare(v, since) > 0 && semver.Compare(v, s.version) <= 0 {
				response.Releases = append(response.Releases, release)
			}
		}
		slices.SortFunc(response.Releases, func(a, b whatsNewRelease) int {
			return semver.Compare(releaseVersion(b.Version), releaseVersion(a.Version))
		})
	}
	writeJSON(w, http.StatusOK, response)
}
