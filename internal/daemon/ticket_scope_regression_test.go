package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func TestDaemonScopedTicketHTTP(t *testing.T) {
	h := newHarness(t)
	h.cfg.AutoPickUp = new(false)
	secondary := t.TempDir()
	h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: secondary, Name: "Team"}}
	h.writeTicket("archived.md", h.taskMD("archived", "cancelled", "one-stage"))
	h.writeTicket("same.md", h.taskMD("same", "open", "one-stage"))
	h.writeTicket("epic-a.md", h.epicMD("epic-a", "open", "child"))
	h.writeTicket("epic-b.md", h.epicMD("epic-b", "open"))
	h.writeTicket("child.md", h.epicChildMD("child", "open", "epic-a", "2026-01-02T00:00:00Z"))
	secondarySame := filepath.Join(secondary, "same.md")
	secondaryClaim := filepath.Join(secondary, "claim.md")
	const namesake = "---\nid: same\nstatus: done\n---\n# Team namesake\n"
	const reviewed = "---\nid: claim\nstatus: open\n---\n# Review this\n"
	require.NoError(t, os.WriteFile(secondarySame, []byte(namesake), 0o600))
	require.NoError(t, os.WriteFile(secondaryClaim, []byte(reviewed), 0o600))
	d := h.newDaemon(h.cfg)
	require.NoError(t, d.initialScan(h.tasksDir))
	stop, err := d.startSecondary(t.Context())
	require.NoError(t, err)
	t.Cleanup(stop)
	srv, err := web.New(d, d.broker, "127.0.0.1", 0, "", nil, "", testLogger(t))
	require.NoError(t, err)
	require.NoError(t, srv.Start())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.Background())) })
	request := func(method, path, body string, status int, out any) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://"+srv.Addr()+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.Equal(t, status, res.StatusCode, "%s %s: %s", method, path, data)
		if out != nil {
			require.NoError(t, json.Unmarshal(data, out))
		}
		return string(data)
	}
	getTicket := func(path string) web.TicketInfo {
		t.Helper()
		var info web.TicketInfo
		request(http.MethodGet, path, "", http.StatusOK, &info)
		return info
	}
	claimBody := func(revision string) string {
		t.Helper()
		body, err := json.Marshal(map[string]string{"revision": revision})
		require.NoError(t, err)
		return string(body)
	}

	var sources []web.TicketSourceInfo
	request(http.MethodGet, "/api/ticket-sources", "", http.StatusOK, &sources)
	require.Len(t, sources, 1)
	require.True(t, sources[0].Available)
	sourceURL := "/api/sources/" + sources[0].ID + "/tickets/"
	primary := getTicket("/api/ticket/same")
	team := getTicket(sourceURL + "same")
	require.Equal(t, "same", primary.ID)
	require.Equal(t, primary.ID, team.ID)
	require.Equal(t, "Team namesake", team.Title)
	require.Equal(t, sources[0].ID, team.Source)
	require.NotEmpty(t, team.Revision)

	var matches web.TicketLookupResponse
	request(http.MethodPost, "/api/tickets/lookup", `{"mode":"search","scope":"all","query":"same","limit":4}`, http.StatusOK, &matches)
	require.Len(t, matches.Tickets, 2)
	require.ElementsMatch(t, []string{"primary", sources[0].ID}, []string{matches.Tickets[0].Source, matches.Tickets[1].Source})
	request(http.MethodPost, sourceURL+"same/claim", claimBody(team.Revision), http.StatusConflict, nil)
	require.Equal(t, primary.Title, getTicket("/api/ticket/same").Title)
	data, err := os.ReadFile(secondarySame)
	require.NoError(t, err)
	require.Equal(t, namesake, string(data))

	revision := getTicket(sourceURL + "claim").Revision
	require.NotEmpty(t, revision)
	require.NoError(t, os.WriteFile(secondaryClaim, []byte(reviewed+"\nAdded after review.\n"), 0o600))
	refusal := request(http.MethodPost, sourceURL+"claim/claim", claimBody(revision), http.StatusConflict, nil)
	require.Contains(t, refusal, "revision changed")
	require.NoFileExists(t, filepath.Join(h.tasksDir, "claim.md"))
	current := getTicket(sourceURL + "claim")
	require.NotEqual(t, current.Revision, revision)
	var claimed web.TicketInfo
	request(http.MethodPost, sourceURL+"claim/claim", claimBody(current.Revision), http.StatusOK, &claimed)
	require.Equal(t, "claim", claimed.ID)
	require.Equal(t, "open", claimed.Status)
	require.NoFileExists(t, secondaryClaim)

	require.Equal(t, "cancelled", getTicket("/api/ticket/archived").Status)
	request(http.MethodGet, "/api/ticket/arc", "", http.StatusNotFound, nil)
	request(http.MethodPost, "/api/tickets/arc/archive", "", http.StatusNotFound, nil)
	var archived web.TicketInfo
	request(http.MethodPost, "/api/tickets/archived/archive", `{"note":"superseded"}`, http.StatusOK, &archived)
	require.Equal(t, "archived", archived.ID)
	require.Equal(t, "archived", archived.Status)
	require.Equal(t, "cancelled", archived.ArchivedFrom)
	require.Equal(t, "superseded", archived.ArchiveNote)
	request(http.MethodPost, "/api/tickets/archived/archive", "", http.StatusConflict, nil)
	request(http.MethodPost, "/api/tickets/arc/restore", "", http.StatusNotFound, nil)
	var restored web.TicketInfo
	request(http.MethodPost, "/api/tickets/archived/restore", "", http.StatusOK, &restored)
	require.Equal(t, "cancelled", restored.Status)
	require.Empty(t, restored.ArchivedFrom)
	require.Empty(t, restored.ArchiveNote)
	require.Equal(t, ticket.StatusOpen, h.readTask("same.md").Status)

	request(http.MethodPost, "/api/tickets/child/parent", `{"parent":"epic"}`, http.StatusNotFound, nil)
	request(http.MethodPost, "/api/tickets/child/parent", `{"parent":"epic-b"}`, http.StatusOK, nil)
	request(http.MethodPost, "/api/tickets/child/unparent-if", `{"expected_parent":"epic-a"}`, http.StatusConflict, nil)
	require.Equal(t, "epic-b", h.readTask("child.md").Parent)
	request(http.MethodPost, "/api/tickets/child/unparent-if", `{"expected_parent":"epic-b"}`, http.StatusOK, nil)
	require.Empty(t, h.readTask("child.md").Parent)
}
