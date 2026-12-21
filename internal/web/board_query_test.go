package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

type boardMockService struct{ mockService }

func (*boardMockService) QueryBoard(_ context.Context, q BoardQueryRequest) BoardQueryResponse {
	return BoardQueryResponse{Total: len(q.Activity), Windows: []BoardPage{}, Stale: len(q.Windows) > 0 && q.Windows[0].Continue != ""}
}

func (*boardMockService) QueryBoardReviewIDs(_ context.Context, q BoardQueryRequest) BoardReviewIDs {
	if q.Source == "team" {
		return BoardReviewIDs{IDs: []string{}}
	}
	if q.Text == "oversized" {
		return BoardReviewIDs{Paged: true}
	}
	return BoardReviewIDs{IDs: []string{"a", "b"}, Groups: []BoardGroup{{Key: "project:" + q.ProjectPick, Count: 2}}}
}

func TestBoardQueryReviewIDsContract(t *testing.T) {
	srv := startAuthTestServer(t, &boardMockService{}, "board-secret")
	for _, tc := range []struct{ name, body, want string }{
		{"phone scope", `{"view":"phone-column","column":"human_review","group_by":"project","project_pick":"api","projection":"review_ids","windows":[]}`,
			`{"review_ids":["a","b"],"groups":[{"key":"project:api","order":0,"count":2}]}`},
		{"secondary source", `{"view":"desktop","source":"team","projection":"review_ids"}`, `{"review_ids":[]}`},
		{"page fallback", `{"view":"desktop","text":"oversized","projection":"review_ids"}`, `{"paged":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "http://"+srv.Addr()+"/api/board/query", strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer board-secret")
			r.Header.Set("Content-Type", "application/json")
			srv.httpSrv.Handler.ServeHTTP(w, r)
			assert.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, tc.want, w.Body.String())
		})
	}
}

func TestBoardQueryContract(t *testing.T) {
	srv := startAuthTestServer(t, &boardMockService{}, "board-secret")
	q := BoardQueryRequest{View: "desktop"}
	staleCursor := q.Continuation(BoardWindow{Column: "done"}, 1, [32]byte{})
	var activityEntries [33]string
	for i := range activityEntries {
		activityEntries[i] = fmt.Sprintf(`"range-%d":{"from_ms":0}`, i)
	}
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"inclusive range", `{"view":"desktop","activity":[{"from_ms":0,"to_ms":0}],"windows":[{"column":"done","limit":50}]}`, 200},
		{"nullable request", `null`, 400},
		{"unknown field", `{"view":"desktop","active":[]}`, 400},
		{"Today flags", `{"view":"desktop","flags":["shipped-today","waiting","scheduled-today","failed-today","running"]}`, 200},
		{"flag needs the exact value", `{"view":"desktop","flags":["shipped"]}`, 400},
		{"bad view", `{"view":"unknown"}`, 400},
		{"unknown projection", `{"view":"desktop","projection":"everything"}`, 400},
		{"review IDs with cards", `{"view":"desktop","projection":"review_ids","windows":[{"column":"human_review","limit":1}]}`, 400},
		{"review IDs on phone home", `{"view":"phone-home","projection":"review_ids"}`, 400},
		{"review IDs in another column", `{"view":"phone-column","column":"done","group_by":"project","projection":"review_ids"}`, 400},
		{"review IDs with source retry", `{"view":"desktop","projection":"review_ids","retry":true}`, 400},
		{"review IDs with facets", `{"view":"desktop","projection":"review_ids","activity_facets":{"today":{"from_ms":0}}}`, 400},
		{"review IDs with exclusions", `{"view":"phone-column","column":"human_review","group_by":"project","projection":"review_ids","excluded":["a"]}`, 400},
		{"review IDs validate filters", `{"view":"desktop","projection":"review_ids","activity":[{}]}`, 400},
		{"empty interval", `{"view":"desktop","activity":[{}]}`, 400},
		{"reversed interval", `{"view":"desktop","activity":[{"from_ms":1,"to_ms":0}]}`, 400},
		{"activity facets without windows", `{"view":"desktop","activity_facets":{"1h":{"from_ms":0},"today":{"from_ms":0,"to_ms":0},"now-6h..now":{"to_ms":0}},"windows":[]}`, 200},
		{"activity facet count limit", `{"view":"desktop","activity_facets":{` + strings.Join(activityEntries[:32], ",") + `}}`, 200},
		{"too many activity facets", `{"view":"desktop","activity_facets":{` + strings.Join(activityEntries[:], ",") + `}}`, 400},
		{"activity facets must be an object", `{"view":"desktop","activity_facets":[{"from_ms":0}]}`, 400},
		{"empty activity facet key", `{"view":"desktop","activity_facets":{"":{"from_ms":0}}}`, 400},
		{"invalid activity facet key", `{"view":"desktop","activity_facets":{"1h\n":{"from_ms":0}}}`, 400},
		{"long activity facet key", `{"view":"desktop","activity_facets":{"` + strings.Repeat("a", 129) + `":{"from_ms":0}}}`, 400},
		{"empty activity facet range", `{"view":"desktop","activity_facets":{"today":{}}}`, 400},
		{"reversed activity facet range", `{"view":"desktop","activity_facets":{"today":{"from_ms":1,"to_ms":0}}}`, 400},
		{"unknown activity facet bound", `{"view":"desktop","activity_facets":{"today":{"from_ms":1,"end":2}}}`, 400},
		{"activity facets require desktop", `{"view":"phone-home","activity_facets":{"today":{"from_ms":0}}}`, 400},
		{"trailing object", `{"view":"desktop"}{}`, 400},
		{"size limit", `{"view":"desktop"}` + strings.Repeat(" ", boardRequestMax), 400},
		{"page limit", `{"view":"desktop","windows":[{"column":"done","limit":101}]}`, 400},
		{"duplicate window", `{"view":"desktop","windows":[{"column":"done","limit":1},{"column":"done","limit":2}]}`, 400},
		{"bad continuation", `{"view":"desktop","windows":[{"column":"done","limit":1,"continue":"garbage"}]}`, 400},
		{"stale continuation", `{"view":"desktop","windows":[{"column":"done","limit":1,"continue":"` + staleCursor + `"}]}`, 409},
		{"skipped midnight", `{"view":"phone-column","column":"done","group_by":"day","day":"2026-09-06","time_zone":"America/Santiago"}`, 200},
		{"repeated midnight", `{"view":"phone-column","column":"done","group_by":"day","day":"2025-11-02","time_zone":"America/Havana"}`, 200},
		{"invalid date", `{"view":"phone-column","column":"done","group_by":"day","day":"2026-02-29","time_zone":"UTC"}`, 400},
		{"skipped date", `{"view":"phone-column","column":"done","group_by":"day","day":"2011-12-30","time_zone":"Pacific/Apia"}`, 400},
		{"unknown time zone", `{"view":"phone-column","column":"done","group_by":"day","day":"2026-03-08","time_zone":"bad"}`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "http://"+srv.Addr()+"/api/board/query", strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer board-secret")
			r.Header.Set("Content-Type", "application/json")
			srv.httpSrv.Handler.ServeHTTP(w, r)
			assert.Equal(t, tc.status, w.Code, w.Body.String())
		})
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "http://"+srv.Addr()+"/api/board/query", nil)
	srv.httpSrv.Handler.ServeHTTP(w, r)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "http://"+srv.Addr()+"/api/tickets", nil)
	r.Header.Set("Authorization", "Bearer board-secret")
	srv.httpSrv.Handler.ServeHTTP(w, r)
	assert.JSONEq(t, `{"tickets":[],"running_agents":0}`, w.Body.String())
}
