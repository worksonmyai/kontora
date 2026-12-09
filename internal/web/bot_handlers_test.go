package web

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/bot"
)

type botMockService struct {
	mockService
	calls []string
}

func (s *botMockService) ListBots() []BotProfile {
	return []BotProfile{{ID: "scout", Name: "Scout"}}
}
func (s *botMockService) BotDetail(id string) (BotDetail, error) {
	s.calls = append(s.calls, "detail:"+id)
	question := bot.Question{Text: "Which release?"}
	question.AutomationID, question.Run = "a1", 9
	return BotDetail{Profile: BotProfile{ID: id, Name: "Scout"}, Questions: []bot.Question{question}}, nil
}
func (s *botMockService) PutBot(id string, profile BotProfile, createOnly bool) error {
	s.calls = append(s.calls, fmt.Sprintf("put:%s:%s:%s:%t", id, profile.ID, profile.Name, createOnly))
	if createOnly && id == "scout" {
		return ErrBotConflict
	}
	return nil
}
func (s *botMockService) DeleteBot(id string) error {
	s.calls = append(s.calls, "delete:"+id)
	return nil
}
func (s *botMockService) ListBotThreads(id string) ([]AssistantThreadInfo, error) {
	s.calls = append(s.calls, "threads:"+id)
	return nil, nil
}
func (s *botMockService) CreateBotThread(id string, req CreateAssistantThreadRequest) (AssistantThreadInfo, error) {
	s.calls = append(s.calls, "create:"+id+":"+req.Autonomy)
	return AssistantThreadInfo{ID: "botchat", Purpose: "bot"}, nil
}
func (s *botMockService) GetBotThread(id, threadID string) (AssistantThreadInfo, error) {
	s.calls = append(s.calls, "thread:"+id+":"+threadID)
	if id != "scout" || threadID != "botchat" {
		return AssistantThreadInfo{}, ErrAssistantNotFound
	}
	return AssistantThreadInfo{ID: threadID, Purpose: "bot"}, nil
}
func (s *botMockService) PostBotMessage(id, threadID string, req AssistantMessageRequest) error {
	if _, err := s.GetBotThread(id, threadID); err != nil {
		return err
	}
	s.calls = append(s.calls, "send:"+req.SubmissionID+":"+req.Text)
	return nil
}
func (s *botMockService) UndoBotMemory(id string, expected, revision uint64) error {
	s.calls = append(s.calls, fmt.Sprintf("undo:%s:%d:%d", id, expected, revision))
	if expected != 5 {
		return bot.ErrConflict
	}
	return nil
}
func (s *botMockService) PrepareBotFollowup(id, automationID string, run uint64, answer string) (AssistantThreadInfo, error) {
	s.calls = append(s.calls, fmt.Sprintf("prepare:%s:%s:%d:%s", id, automationID, run, answer))
	return AssistantThreadInfo{ID: "botchat", Purpose: "bot"}, nil
}
func (s *botMockService) AssistantActivity(q AssistantActivityQuery) (AssistantActivityInfo, error) {
	s.calls = append(s.calls, fmt.Sprintf("activity:%s:%d", q.ID, q.After))
	return AssistantActivityInfo{}, nil
}
func (s *botMockService) AssistantPartial(id string) (AssistantPartialInfo, error) {
	s.calls = append(s.calls, "partial:"+id)
	return AssistantPartialInfo{}, nil
}
func (s *botMockService) StopAssistantTurn(id string) error {
	s.calls = append(s.calls, "stop:"+id)
	return nil
}

func TestBotRoutesOptional(t *testing.T) {
	srv := automationTestServer(t, &mockService{}, "")
	list := automationRequest(srv, "GET", "/api/bots", "", nil)
	require.Equal(t, http.StatusOK, list.Code)
	require.JSONEq(t, `{"available":false,"bots":[]}`, list.Body.String())
	detail := automationRequest(srv, "GET", "/api/bots/scout", "", nil)
	require.Equal(t, http.StatusServiceUnavailable, detail.Code)
}

func TestBotRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body string
		status                   int
		calls                    []string
	}{
		{"detail reads only", "GET", "/api/bots/scout", "", 200, []string{"detail:scout"}},
		{"put", "PUT", "/api/bots/scout", `{"name":"Scout"}`, 204, []string{"put:scout:scout:Scout:false"}},
		{"create-only", "PUT", "/api/bots/scribe", `{"name":"Scribe","create_only":true}`, 204, []string{"put:scribe:scribe:Scribe:true"}},
		{"create-only conflict", "PUT", "/api/bots/scout", `{"name":"Replacement","create_only":true}`, 409, []string{"put:scout:scout:Replacement:true"}},
		{"invalid create-only flag", "PUT", "/api/bots/scout", `{"name":"Scout","create_only":"true"}`, 400, nil},
		{"wrong ID", "PUT", "/api/bots/scout", `{"id":"other"}`, 400, nil},
		{"trailing body", "PUT", "/api/bots/scout", `{} {}`, 400, nil},
		{"delete", "DELETE", "/api/bots/scout", "", 204, []string{"delete:scout"}},
		{"list threads", "GET", "/api/bots/scout/threads", "", 200, []string{"threads:scout"}},
		{"create is idle", "POST", "/api/bots/scout/threads", `{"autonomy":"ask"}`, 201, []string{"create:scout:ask"}},
		{"wrong bot", "GET", "/api/bots/other/threads/botchat", "", 404, []string{"thread:other:botchat"}},
		{"wrong bot activity", "GET", "/api/bots/other/threads/botchat/activity", "", 404, []string{"thread:other:botchat"}},
		{"wrong bot stream", "GET", "/api/bots/other/threads/botchat/stream", "", 404, []string{"thread:other:botchat"}},
		{"wrong bot stop", "POST", "/api/bots/other/threads/botchat/stop", "", 404, []string{"thread:other:botchat"}},
		{"wrong bot message", "POST", "/api/bots/other/threads/botchat/messages", `{"text":"Continue"}`, 404, []string{"thread:other:botchat"}},
		{"scoped activity", "GET", "/api/bots/scout/threads/botchat/activity?after=4", "", 200, []string{"thread:scout:botchat", "activity:botchat:4"}},
		{"scoped stream", "GET", "/api/bots/scout/threads/botchat/stream", "", 204, []string{"thread:scout:botchat", "partial:botchat"}},
		{"scoped stop", "POST", "/api/bots/scout/threads/botchat/stop", "", 204, []string{"thread:scout:botchat", "stop:botchat"}},
		{"ordinary activity cannot see bot", "GET", "/api/assistant/threads/botchat/activity", "", 404, nil},
		{"ordinary message cannot reach bot", "POST", "/api/assistant/threads/botchat/messages", `{"text":"Continue"}`, 404, nil},
		{"no blank message", "POST", "/api/bots/scout/threads/botchat/messages", `{"text":"  "}`, 400, nil},
		{"no oversized message", "POST", "/api/bots/scout/threads/botchat/messages", `{"text":"` + strings.Repeat("x", assistantTextMax+1) + `"}`, 400, nil},
		{"explicit message submits", "POST", "/api/bots/scout/threads/botchat/messages", `{"text":"Continue","submission_id":"operator-send"}`, 202, []string{"thread:scout:botchat", "send:operator-send:Continue"}},
		{"undo", "POST", "/api/bots/scout/memory/undo", `{"expected":5,"revision":1}`, 204, []string{"undo:scout:5:1"}},
		{"undo conflict", "POST", "/api/bots/scout/memory/undo", `{"expected":4,"revision":1}`, 409, []string{"undo:scout:4:1"}},
		{"undo requires explicit zero", "POST", "/api/bots/scout/memory/undo", `{"expected":5}`, 400, nil},
		{"undo to empty", "POST", "/api/bots/scout/memory/undo", `{"expected":5,"revision":0}`, 204, []string{"undo:scout:5:0"}},
		{"prepare saves answer but does not send", "POST", "/api/bots/scout/runs/a1/9/followup", `{"answer":"  The last release.  "}`, 200, []string{"prepare:scout:a1:9:The last release."}},
		{"zero run", "POST", "/api/bots/scout/runs/a1/0/followup", `{}`, 400, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &botMockService{}
			w := automationRequest(automationTestServer(t, svc, ""), tc.method, tc.path, tc.body, nil)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, tc.calls, svc.calls)
			if tc.name == "detail reads only" {
				require.Contains(t, w.Body.String(), `"questions":[{"automation_id":"a1","run":9,"text":"Which release?"}]`)
			}
		})
	}
}

func TestBotRoutesUseOperatorAuth(t *testing.T) {
	svc := &botMockService{}
	srv := automationTestServer(t, svc, "secret")
	w := automationRequest(srv, "PUT", "/api/bots/scout", `{"name":"Scout"}`, nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	w = automationRequest(srv, "PUT", "/api/bots/scout", `{"name":"Scout"}`, map[string]string{
		"Authorization": "Bearer secret", "Origin": "http://wrong.example:8080",
	})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, svc.calls)
}
