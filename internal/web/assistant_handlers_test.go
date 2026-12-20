package web

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/tmux"
)

func TestAssistantRoutes(t *testing.T) {
	created := time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		svc        *mockService
		method     string
		path       string
		body       string
		wantStatus int
		// wantBody, when set, is compared as JSON.
		wantBody  string
		check     func(t *testing.T, res httpResult)
		wantCalls []string
	}{
		{
			name:       "the configure state when no agent is set",
			svc:        &mockService{assistantConfig: AssistantConfigInfo{Enabled: false, Hint: "Set assistant.agent"}},
			method:     http.MethodGet,
			path:       "/api/assistant",
			wantStatus: http.StatusOK,
			wantBody:   `{"enabled":false,"hint":"Set assistant.agent"}`,
		},
		{
			name:       "the enabled state names the agent",
			svc:        &mockService{assistantConfig: AssistantConfigInfo{Enabled: true, Agent: "cl", Kind: "claude", Autonomy: "ask"}},
			method:     http.MethodGet,
			path:       "/api/assistant",
			wantStatus: http.StatusOK,
			wantBody:   `{"enabled":true,"agent":"cl","kind":"claude","autonomy":"ask"}`,
		},
		{
			name:       "an empty history is a list, not null",
			svc:        &mockService{},
			method:     http.MethodGet,
			path:       "/api/assistant/threads",
			wantStatus: http.StatusOK,
			wantBody:   `{"threads":[]}`,
		},
		{
			name: "the history lists threads",
			svc: &mockService{assistantThreads: []AssistantThreadInfo{
				{ID: "t1", Title: "what is running", CreatedAt: created, UpdatedAt: created, Autonomy: "ask", Turns: 2},
			}},
			method:     http.MethodGet,
			path:       "/api/assistant/threads",
			wantStatus: http.StatusOK,
			check: func(t *testing.T, res httpResult) {
				var out struct{ Threads []AssistantThreadInfo }
				require.NoError(t, json.Unmarshal([]byte(res.body), &out))
				require.Len(t, out.Threads, 1)
				assert.Equal(t, "what is running", out.Threads[0].Title)
			},
		},
		{
			name:       "creating a thread returns it",
			svc:        &mockService{},
			method:     http.MethodPost,
			path:       "/api/assistant/threads",
			body:       `{"autonomy":"read"}`,
			wantStatus: http.StatusCreated,
			check: func(t *testing.T, res httpResult) {
				var thread AssistantThreadInfo
				require.NoError(t, json.Unmarshal([]byte(res.body), &thread))
				assert.Equal(t, "read", thread.Autonomy)
			},
		},
		{
			name:       "creating a thread with no body takes the defaults",
			svc:        &mockService{},
			method:     http.MethodPost,
			path:       "/api/assistant/threads",
			wantStatus: http.StatusCreated,
		},
		{
			name: "creating a thread with no assistant configured is not implemented",
			svc: &mockService{assistantCreateFn: func(CreateAssistantThreadRequest) (AssistantThreadInfo, error) {
				return AssistantThreadInfo{}, ErrAssistantDisabled
			}},
			method:     http.MethodPost,
			path:       "/api/assistant/threads",
			wantStatus: http.StatusNotImplemented,
		},
		{
			name:       "an unknown thread is a 404",
			svc:        &mockService{},
			method:     http.MethodGet,
			path:       "/api/assistant/threads/nope",
			wantStatus: http.StatusNotFound,
		},
		{
			name: "a known thread comes back with its messages",
			svc: &mockService{assistantThreads: []AssistantThreadInfo{
				{ID: "t1", Title: "hi", Messages: []AssistantMessage{{N: 1, Text: "what is running"}}},
			}},
			method:     http.MethodGet,
			path:       "/api/assistant/threads/t1",
			wantStatus: http.StatusOK,
			check: func(t *testing.T, res httpResult) {
				var thread AssistantThreadInfo
				require.NoError(t, json.Unmarshal([]byte(res.body), &thread))
				require.Len(t, thread.Messages, 1)
				assert.Equal(t, "what is running", thread.Messages[0].Text)
			},
		},
		{
			name:       "deleting a thread",
			svc:        &mockService{},
			method:     http.MethodDelete,
			path:       "/api/assistant/threads/t1",
			wantStatus: http.StatusNoContent,
			wantCalls:  []string{"delete t1"},
		},
		{
			name:       "deleting an unknown thread is a 404",
			svc:        &mockService{assistantDeleteFn: func(string) error { return ErrAssistantNotFound }},
			method:     http.MethodDelete,
			path:       "/api/assistant/threads/nope",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "posting a message starts a turn",
			svc:        &mockService{},
			method:     http.MethodPost,
			path:       "/api/assistant/threads/t1/messages",
			body:       `{"text":"what is running"}`,
			wantStatus: http.StatusAccepted,
			wantCalls:  []string{"message t1 what is running"},
		},
		{
			name: "page context reaches the service",
			svc: &mockService{assistantMsgFn: func(_ string, req AssistantMessageRequest) error {
				assert.Equal(t, "Open ticket: kon-12 (in_progress, stage review)", req.Context)
				return nil
			}},
			method:     http.MethodPost,
			path:       "/api/assistant/threads/t1/messages",
			body:       `{"text":"what is this","context":"Open ticket: kon-12 (in_progress, stage review)"}`,
			wantStatus: http.StatusAccepted,
		},
		{
			name: "page context over the cap is rejected and no turn starts",
			svc: &mockService{assistantMsgFn: func(string, AssistantMessageRequest) error {
				assert.Fail(t, "the turn started despite the oversized context")
				return nil
			}},
			method:     http.MethodPost,
			path:       "/api/assistant/threads/t1/messages",
			body:       `{"text":"what is this","context":"` + strings.Repeat("x", assistantContextMax+1) + `"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "an empty message is rejected",
			svc:        &mockService{},
			method:     http.MethodPost,
			path:       "/api/assistant/threads/t1/messages",
			body:       `{"text":""}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "a second turn on a busy thread is a conflict",
			svc:        &mockService{assistantMsgFn: func(string, AssistantMessageRequest) error { return ErrAssistantBusy }},
			method:     http.MethodPost,
			path:       "/api/assistant/threads/t1/messages",
			body:       `{"text":"and now"}`,
			wantStatus: http.StatusConflict,
		},
		{
			// Not the same refusal as a busy thread: this chat has never run,
			// and the daemon is at its global cap.
			name:       "a turn refused by the global cap is a 503",
			svc:        &mockService{assistantMsgFn: func(string, AssistantMessageRequest) error { return ErrAssistantAtCapacity }},
			method:     http.MethodPost,
			path:       "/api/assistant/threads/t1/messages",
			body:       `{"text":"and now"}`,
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "a thread whose agent has been repointed is a conflict",
			svc:        &mockService{assistantMsgFn: func(string, AssistantMessageRequest) error { return ErrAssistantStale }},
			method:     http.MethodPost,
			path:       "/api/assistant/threads/t1/messages",
			body:       `{"text":"and now"}`,
			wantStatus: http.StatusConflict,
		},
		{
			name:       "stopping a turn",
			svc:        &mockService{},
			method:     http.MethodPost,
			path:       "/api/assistant/threads/t1/stop",
			wantStatus: http.StatusNoContent,
			wantCalls:  []string{"stop t1"},
		},
		{
			name:       "approving a parked write",
			svc:        &mockService{},
			method:     http.MethodPost,
			path:       "/api/assistant/gate/g1",
			body:       `{"decision":"approve"}`,
			wantStatus: http.StatusNoContent,
			wantCalls:  []string{"gate g1 true"},
		},
		{
			name:       "skipping a parked write",
			svc:        &mockService{},
			method:     http.MethodPost,
			path:       "/api/assistant/gate/g1",
			body:       `{"decision":"skip"}`,
			wantStatus: http.StatusNoContent,
			wantCalls:  []string{"gate g1 false"},
		},
		{
			name:       "a decision that is neither is rejected",
			svc:        &mockService{},
			method:     http.MethodPost,
			path:       "/api/assistant/gate/g1",
			body:       `{"decision":"maybe"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "answering a call that is already gone is a 404",
			svc:        &mockService{assistantGateFn: func(string, bool) error { return ErrAssistantGateNotFound }},
			method:     http.MethodPost,
			path:       "/api/assistant/gate/g1",
			body:       `{"decision":"approve"}`,
			wantStatus: http.StatusNotFound,
		},
		{
			name: "the agent side of the gate answers allow",
			svc: &mockService{assistantAskFn: func(req AssistantGateAskRequest) (AssistantGateAskResponse, error) {
				assert.Equal(t, "Bash", req.Tool)
				return AssistantGateAskResponse{Allow: true}, nil
			}},
			method:     http.MethodPost,
			path:       "/api/assistant/gate/ask",
			body:       `{"thread":"t1","nonce":"n","tool":"Bash","input":{"command":"kontora ls"}}`,
			wantStatus: http.StatusOK,
			wantBody:   `{"allow":true}`,
		},
		{
			name: "a gate call with the wrong nonce is refused",
			svc: &mockService{assistantAskFn: func(AssistantGateAskRequest) (AssistantGateAskResponse, error) {
				return AssistantGateAskResponse{}, ErrAssistantGateDenied
			}},
			method:     http.MethodPost,
			path:       "/api/assistant/gate/ask",
			body:       `{"thread":"t1","nonce":"wrong"}`,
			wantStatus: http.StatusForbidden,
		},
		{
			name: "unavailable activity is retryable even with a validator",
			svc: &mockService{assistantActFn: func(AssistantActivityQuery) (AssistantActivityInfo, error) {
				return AssistantActivityInfo{ETag: `"old"`, NotModified: true}, ErrAssistantActivityUnavailable
			}},
			method:     http.MethodGet,
			path:       "/api/assistant/threads/t1/activity",
			wantStatus: http.StatusServiceUnavailable,
			check: func(t *testing.T, res httpResult) {
				assert.Empty(t, res.etag)
			},
		},
		{
			name:       "a negative cursor is rejected",
			svc:        &mockService{},
			method:     http.MethodGet,
			path:       "/api/assistant/threads/t1/activity?after=-1",
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := startHandlerTestServer(t, tt.svc)
			res := request(t, srv, tt.method, tt.path, tt.body)
			assert.Equal(t, tt.wantStatus, res.statusCode, "body: %s", res.body)
			if tt.wantBody != "" {
				assert.JSONEq(t, tt.wantBody, res.body)
			}
			if tt.check != nil {
				tt.check(t, res)
			}
			if tt.wantCalls != nil {
				assert.Equal(t, tt.wantCalls, tt.svc.assistantCalls)
			}
		})
	}
}

func TestAssistantActivityCursorAndETag(t *testing.T) {
	tape := logfmt.Tape{Version: 1, Agent: "claude", Events: []logfmt.Event{{Kind: "text", Text: "hello"}}}
	pending := assistant.Pending{ID: "g1", ThreadID: "t1", Tool: "Bash", Kind: assistant.DecisionWrite}

	var unavailable atomic.Bool
	svc := &mockService{assistantActFn: func(q AssistantActivityQuery) (AssistantActivityInfo, error) {
		if unavailable.Load() {
			return AssistantActivityInfo{}, fmt.Errorf("%w: transcript read failed", ErrAssistantActivityUnavailable)
		}
		if q.IfNoneMatch == `"same"` {
			return AssistantActivityInfo{NotModified: true, ETag: `"same"`}, nil
		}
		return AssistantActivityInfo{
			Running: true, Autonomy: "ask", Offset: q.After,
			Tape: &tape, Gate: &pending, ETag: `"same"`,
		}, nil
	}}
	srv := startHandlerTestServer(t, svc)

	res := get(t, srv, "/api/assistant/threads/t1/activity?after=3")
	require.Equal(t, http.StatusOK, res.statusCode)
	assert.Equal(t, `"same"`, res.etag)

	var info AssistantActivityInfo
	require.NoError(t, json.Unmarshal([]byte(res.body), &info))
	assert.True(t, info.Running)
	assert.Equal(t, 3, info.Offset)
	require.NotNil(t, info.Gate)
	assert.Equal(t, "g1", info.Gate.ID)
	require.NotNil(t, info.Tape)
	require.Len(t, info.Tape.Events, 1)

	unavailable.Store(true)
	res = getWithHeaders(t, srv, "/api/assistant/threads/t1/activity", map[string]string{"If-None-Match": `"same"`})
	assert.Equal(t, http.StatusServiceUnavailable, res.statusCode)
	assert.Empty(t, res.etag)
	unavailable.Store(false)

	// Recovery can validate the retained snapshot without sending it again.
	res = getWithHeaders(t, srv, "/api/assistant/threads/t1/activity", map[string]string{"If-None-Match": `"same"`})
	assert.Equal(t, http.StatusNotModified, res.statusCode)
	assert.Empty(t, res.body)
}

type assistantWindowService struct{ botMockService }

func (s *assistantWindowService) AssistantActivity(q AssistantActivityQuery) (AssistantActivityInfo, error) {
	return s.assistantActFn(q)
}

func TestAssistantActivityWindow(t *testing.T) {
	const path = "/api/assistant/threads/t1/activity"
	events := make([]logfmt.Event, 5000)
	for i := range events {
		events[i] = logfmt.Event{Kind: "text", Text: fmt.Sprintf("%04d %s", i, strings.Repeat("x", 280))}
	}
	at := time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC)
	events[4700].Time = &at
	events[4799].Time = new(at.Add(-time.Hour))
	tape := logfmt.Tape{Version: 1, Agent: "claude", Events: events}
	gate := &assistant.Pending{ID: "gate"}
	svc := &assistantWindowService{}
	svc.assistantActFn = func(q AssistantActivityQuery) (AssistantActivityInfo, error) {
		tag := `"snapshot"`
		if q.BadgeOnly {
			tag = `"badge"`
		}
		if q.IfNoneMatch == tag {
			return AssistantActivityInfo{NotModified: true, ETag: tag}, nil
		}
		return AssistantActivityInfo{
			Running: true, Gate: gate, Tape: &tape, ETag: tag,
			Unread: new(1), FirstUnread: "e100", ReadThrough: "snapshot", Partial: "draft",
			Messages: []AssistantMessage{{N: 1, Text: "hello", At: at}},
			Runs:     &[]BotChatRun{{AutomationID: "daily", N: 2, At: at}},
		}, nil
	}
	srv := startHandlerTestServer(t, svc)
	for _, tc := range []struct {
		path  string
		count int
	}{
		{path + "?limit=200&after=0", 200},
		{"/api/bots/scout/chat/activity?limit=200", 200},
		{path + "?limit=400", 400},
		{path + "?limit=6000", 5000},
		{path, 5000},
	} {
		t.Run(tc.path, func(t *testing.T) {
			res := get(t, srv, tc.path)
			require.Equal(t, http.StatusOK, res.statusCode)
			require.Equal(t, `"snapshot"`, res.etag)
			var got struct {
				AssistantActivityInfo
				PriorTime *time.Time `json:"prior_time"`
			}
			require.NoError(t, json.Unmarshal([]byte(res.body), &got))
			require.NotNil(t, got.Tape)
			require.Len(t, got.Tape.Events, tc.count)
			require.Equal(t, len(events)-tc.count, got.Offset)
			assert.Equal(t, events[got.Offset].Text, got.Tape.Events[0].Text)
			assert.Equal(t, events[4999].Text, got.Tape.Events[tc.count-1].Text)
			assert.Equal(t, "e100", got.FirstUnread)
			assert.Equal(t, "snapshot", got.ReadThrough)
			assert.Len(t, got.Messages, 1)
			require.NotNil(t, got.Runs)
			assert.Len(t, *got.Runs, 1)
			if tc.count == 200 {
				assert.Equal(t, &at, got.PriorTime)
			} else {
				assert.Nil(t, got.PriorTime)
			}
			t.Logf("%d events: %d bytes", tc.count, len(res.body))
		})
	}
	res := get(t, srv, path+"?limit=0&after=0")
	require.Equal(t, http.StatusOK, res.statusCode)
	assert.Equal(t, `"badge"`, res.etag)
	want, err := json.Marshal(AssistantActivityInfo{Running: true, Gate: gate})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), res.body)
	t.Logf("badge: %d bytes", len(res.body))
	for limit, tag := range map[string]string{"0": `"badge"`, "200": `"snapshot"`} {
		res = getWithHeaders(t, srv, path+"?limit="+limit, map[string]string{"If-None-Match": tag})
		assert.Equal(t, http.StatusNotModified, res.statusCode)
		assert.Empty(t, res.body)
	}
	for _, query := range []string{"limit=", "limit=-1", "limit=abc", "limit=200&after=2"} {
		assert.Equal(t, http.StatusBadRequest, get(t, srv, path+"?"+query).statusCode, query)
	}
}

func TestAssistantRoutesRequireToken(t *testing.T) {
	srv := startTestServer(t, &mockService{}, NewSSEBroker(), "secret", tmux.DefaultSessionName)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/assistant"},
		{http.MethodGet, "/api/assistant/threads"},
		{http.MethodGet, "/api/assistant/threads/t1/activity"},
		{http.MethodPatch, "/api/assistant/threads/t1/read"},
		{http.MethodGet, "/api/assistant/companion"},
		{http.MethodPatch, "/api/assistant/companion"},
		{http.MethodPatch, "/api/assistant/companion/items/item"},
		{http.MethodPost, "/api/assistant/companion/messages"},
	} {
		res := request(t, srv, tc.method, tc.path, "")
		assert.Equal(t, http.StatusUnauthorized, res.statusCode, "path %s", tc.path)
	}
	res := request(t, srv, http.MethodPost, "/api/assistant/gate/ask", `{"thread":"t1"}`)
	assert.Equal(t, http.StatusUnauthorized, res.statusCode)
}

// request drives any method, which the table above needs and the get/post
// helpers do not cover between them.
func request(t *testing.T, srv *Server, method, path, body string) httpResult {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, fmt.Sprintf("http://%s%s", srv.Addr(), path), reader)
	require.NoError(t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return httpResult{
		statusCode:  resp.StatusCode,
		contentType: resp.Header.Get("Content-Type"),
		etag:        resp.Header.Get("ETag"),
		body:        string(raw),
	}
}

// readSSE reads frames off an open stream until want of them have arrived or
// the deadline passes, so a test asserts on a sequence rather than on one read.
func readSSE(t *testing.T, body io.Reader, want int) []string {
	t.Helper()
	frames := make([]string, 0, want)
	sc := bufio.NewScanner(body)
	var cur []string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if len(cur) > 0 {
				frames = append(frames, strings.Join(cur, "\n"))
				cur = nil
			}
			if len(frames) >= want {
				return frames
			}
			continue
		}
		cur = append(cur, line)
	}
	return frames
}

func TestHandleAssistantStream(t *testing.T) {
	t.Run("companion evidence metadata is available before the streamed answer", func(t *testing.T) {
		captured := time.Now().UTC()
		svc := &mockService{
			assistantPartFn:  func(string) (AssistantPartialInfo, error) { return AssistantPartialInfo{Running: true, Gen: 1}, nil },
			assistantThreads: []AssistantThreadInfo{{ID: "k123", Purpose: "companion", Evidence: []CompanionEvidenceInfo{{ID: "capture", CapturedAt: captured}}}},
		}
		srv := startHandlerTestServer(t, svc)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr()+"/api/assistant/threads/k123/stream", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		frames := readSSE(t, resp.Body, 2)
		require.Len(t, frames, 2)
		assert.Contains(t, frames[1], "event: evidence")
		assert.Contains(t, frames[1], `"id":"capture"`)
		assert.Contains(t, frames[1], "captured_at")
	})
	t.Run("nothing running and nothing typed answers 204", func(t *testing.T) {
		// EventSource does not retry a 204, so a pane left open on a finished
		// thread stops asking.
		svc := &mockService{assistantPartFn: func(string) (AssistantPartialInfo, error) {
			return AssistantPartialInfo{}, nil
		}}
		srv := startHandlerTestServer(t, svc)
		resp, err := http.Get("http://" + srv.Addr() + "/api/assistant/threads/t1/stream")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	})

	t.Run("a thread that does not exist is a 404", func(t *testing.T) {
		svc := &mockService{assistantPartFn: func(string) (AssistantPartialInfo, error) {
			return AssistantPartialInfo{}, ErrAssistantNotFound
		}}
		srv := startHandlerTestServer(t, svc)
		resp, err := http.Get("http://" + srv.Addr() + "/api/assistant/threads/t1/stream")
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("the text so far, then each suffix, then the tool, the end and the done", func(t *testing.T) {
		var mu sync.Mutex
		state := AssistantPartialInfo{Running: true, Gen: 1, Text: "the "}
		set := func(fn func(*AssistantPartialInfo)) {
			mu.Lock()
			defer mu.Unlock()
			fn(&state)
		}
		svc := &mockService{assistantPartFn: func(string) (AssistantPartialInfo, error) {
			mu.Lock()
			defer mu.Unlock()
			return state, nil
		}}
		srv := startHandlerTestServer(t, svc)

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr()+"/api/assistant/threads/t1/stream", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

		go func() {
			time.Sleep(assistantStreamTick)
			set(func(p *AssistantPartialInfo) { p.Text = "the board has two runs" })
			time.Sleep(3 * assistantStreamTick)
			set(func(p *AssistantPartialInfo) { p.Tool = "Bash"; p.Sealed = true })
			time.Sleep(3 * assistantStreamTick)
			set(func(p *AssistantPartialInfo) { p.Running = false })
		}()

		frames := readSSE(t, resp.Body, 5)
		require.GreaterOrEqual(t, len(frames), 5)
		assert.Equal(t, "event: reset\ndata: {\"gen\":1,\"text\":\"the \",\"tool\":\"\"}", frames[0])
		assert.Equal(t, "event: delta\ndata: {\"gen\":1,\"text\":\"board has two runs\"}", frames[1])
		assert.Equal(t, "event: tool\ndata: {\"gen\":1,\"name\":\"Bash\"}", frames[2])
		assert.Equal(t, "event: end\ndata: {}", frames[3])
		assert.Equal(t, "event: done\ndata: {}", frames[4])
	})

	t.Run("text the daemon stopped reporting is not blanked over the stream", func(t *testing.T) {
		var mu sync.Mutex
		state := AssistantPartialInfo{Running: true, Gen: 1, Text: "Two tickets are running.", Sealed: true, Tool: "Bash"}
		svc := &mockService{assistantPartFn: func(string) (AssistantPartialInfo, error) {
			mu.Lock()
			defer mu.Unlock()
			return state, nil
		}}
		srv := startHandlerTestServer(t, svc)

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr()+"/api/assistant/threads/t1/stream", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		go func() {
			time.Sleep(assistantStreamTick)
			// The session file now carries the message, so the daemon reports
			// nothing. The activity poll removes the text in the same response
			// that adds the settled row; a frame emptying it here first would
			// show neither.
			mu.Lock()
			state.Text, state.Tool = "", ""
			mu.Unlock()
			time.Sleep(4 * assistantStreamTick)
			mu.Lock()
			state.Running = false
			mu.Unlock()
		}()

		frames := readSSE(t, resp.Body, 3)
		require.Len(t, frames, 3)
		assert.Equal(t, "event: reset\ndata: {\"gen\":1,\"text\":\"Two tickets are running.\",\"tool\":\"Bash\"}", frames[0])
		assert.Equal(t, "event: end\ndata: {}", frames[1])
		assert.Equal(t, "event: done\ndata: {}", frames[2])
	})

	t.Run("a new block is sent whole rather than as a suffix", func(t *testing.T) {
		var mu sync.Mutex
		state := AssistantPartialInfo{Running: true, Gen: 1, Text: "first"}
		svc := &mockService{assistantPartFn: func(string) (AssistantPartialInfo, error) {
			mu.Lock()
			defer mu.Unlock()
			return state, nil
		}}
		srv := startHandlerTestServer(t, svc)

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr()+"/api/assistant/threads/t1/stream", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		go func() {
			time.Sleep(assistantStreamTick)
			mu.Lock()
			state.Gen, state.Text, state.Running = 2, "second", false
			mu.Unlock()
		}()

		frames := readSSE(t, resp.Body, 3)
		require.GreaterOrEqual(t, len(frames), 3)
		assert.Equal(t, "event: reset\ndata: {\"gen\":1,\"text\":\"first\",\"tool\":\"\"}", frames[0])
		assert.Equal(t, "event: reset\ndata: {\"gen\":2,\"text\":\"second\",\"tool\":\"\"}", frames[1])
		assert.Equal(t, "event: done\ndata: {}", frames[2])
	})
}
