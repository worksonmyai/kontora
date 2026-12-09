package web

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWhatsNew(t *testing.T) {
	for _, tc := range []struct {
		name, running, since, version string
		releases                      []string
	}{
		{name: "first visit", running: "v0.42.0", version: "0.42.0"},
		{name: "invalid baseline", running: "v0.42.0", since: "dev", version: "0.42.0"},
		{name: "multiple missed releases", running: "v0.42.0", since: "v0.39.0", version: "0.42.0", releases: []string{"0.42.0", "0.41.0", "0.40.0"}},
		{name: "ignore future notes", running: "0.41.0", since: "0.40.0", version: "0.41.0", releases: []string{"0.41.0"}},
		{name: "latest release", running: "v0.43.0", since: "0.42.0", version: "0.43.0", releases: []string{"0.43.0"}},
		{name: "skip releases without notes", running: "v0.42.99", since: "0.41.0", version: "0.42.99", releases: []string{"0.42.0"}},
		{name: "no notes for the upgrade", running: "v0.42.99", since: "0.42.0", version: "0.42.99"},
		{name: "same release", running: "v0.42.0", since: "0.42.0"},
		{name: "downgrade", running: "v0.9.0", since: "0.42.0"},
		{name: "unversioned build", running: "dev", since: "0.41.0"},
		{name: "prerelease build", running: "v0.42.0-rc.1", since: "0.41.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			s, err := New(&mockService{}, NewSSEBroker(), "127.0.0.1", 0, "token", nil, "", log, WithVersion(tc.running))
			require.NoError(t, err)
			r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/whats-new?since="+url.QueryEscape(tc.since), nil)
			unauthorized := httptest.NewRecorder()
			s.httpSrv.Handler.ServeHTTP(unauthorized, r)
			assert.Equal(t, http.StatusUnauthorized, unauthorized.Code)

			r.Header.Set("Authorization", "Bearer token")
			w := httptest.NewRecorder()
			s.httpSrv.Handler.ServeHTTP(w, r)
			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			var data whatsNewResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &data))
			assert.Equal(t, tc.version, data.Version)
			var versions []string
			for _, release := range data.Releases {
				versions = append(versions, release.Version)
			}
			assert.Equal(t, tc.releases, versions)
		})
	}
}

func TestBundledReleaseHighlights(t *testing.T) {
	var releases []whatsNewRelease
	require.NoError(t, json.Unmarshal(whatsNewJSON, &releases))
	seen := map[string]bool{}
	for _, release := range releases {
		t.Run(release.Version, func(t *testing.T) {
			assert.NotEmpty(t, releaseVersion(release.Version))
			assert.False(t, seen[release.Version], "duplicate release")
			seen[release.Version] = true
			_, err := time.Parse(time.DateOnly, release.Date)
			assert.NoError(t, err)
			assert.GreaterOrEqual(t, len(release.Items), 3)
			assert.LessOrEqual(t, len(release.Items), 5)
			titles := map[string]bool{}
			for _, item := range release.Items {
				assert.NotEmpty(t, item.Area)
				assert.Contains(t, []string{"indigo", "cyan", "amber", "green", "rose", "mauve", "none"}, item.Pipe)
				assert.NotEmpty(t, item.Title)
				assert.False(t, titles[item.Title], "duplicate highlight title")
				titles[item.Title] = true
				assert.NotEmpty(t, item.Body)
			}
		})
	}
}
