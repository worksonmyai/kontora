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

func (s *botMockService) ListBots() ([]BotListRow, error) {
	row := BotListRow{OpenQuestions: 1, RunOutcomes: []string{"complete"}}
	row.ID, row.Name = "scout", "Scout"
	return []BotListRow{row}, nil
}
func (s *botMockService) BotDetail(id string) (BotDetail, error) {
	s.calls = append(s.calls, "detail:"+id)
	question := BotQuestion{ID: "a1:9", Text: "Which release?"}
	question.AutomationID, question.Run = "a1", 9
	return BotDetail{Profile: BotProfile{ID: id, Name: "Scout"}, Chat: AssistantThreadInfo{ID: "botchat", Purpose: "bot"}, Questions: []BotQuestion{question}}, nil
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
func (s *botMockService) BotChatID(id string) (string, error) {
	s.calls = append(s.calls, "scope:"+id)
	if id != "scout" {
		return "", ErrBotNotFound
	}
	return "botchat", nil
}
func (s *botMockService) GetBotChat(id string) (AssistantThreadInfo, error) {
	threadID, err := s.BotChatID(id)
	return AssistantThreadInfo{ID: threadID, Purpose: "bot"}, err
}
func (s *botMockService) PostBotMessage(id string, req BotMessageRequest) error {
	if _, err := s.BotChatID(id); err != nil {
		return err
	}
	s.calls = append(s.calls, "send:"+req.SubmissionID+":"+req.Text)
	if req.Context != nil {
		s.calls = append(s.calls, "context:"+req.Context.QuestionID()+":"+req.Question)
	}
	return nil
}
func (s *botMockService) UndoBotMemory(id string, expected, revision uint64) error {
	s.calls = append(s.calls, fmt.Sprintf("undo:%s:%d:%d", id, expected, revision))
	if expected != 5 {
		return bot.ErrConflict
	}
	return nil
}
func (s *botMockService) PrepareBotFollowup(id, automationID string, run uint64, answer string) (BotFollowupDraft, error) {
	s.calls = append(s.calls, fmt.Sprintf("prepare:%s:%s:%d:%s", id, automationID, run, answer))
	ref := bot.RunRef{AutomationID: automationID, Run: run}
	return BotFollowupDraft{Text: answer, Context: ref, Question: ref.QuestionID(), SubmissionID: "saved-answer"}, nil
}
func (s *botMockService) AssistantActivity(q AssistantActivityQuery) (AssistantActivityInfo, error) {
	s.calls = append(s.calls, fmt.Sprintf("activity:%s:%d", q.ID, q.After))
	return AssistantActivityInfo{}, nil
}
func (s *botMockService) MarkChatRead(id, snapshot string) error {
	s.calls = append(s.calls, "read:"+id+":"+snapshot)
	return nil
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
		{"chat opens idle", "GET", "/api/bots/scout/chat", "", 200, []string{"scope:scout"}},
		{"legacy thread create removed", "POST", "/api/bots/scout/threads", `{}`, 405, nil},
		{"legacy activity removed", "GET", "/api/bots/scout/threads/botchat/activity", "", 404, nil},
		{"wrong bot", "GET", "/api/bots/other/chat", "", 404, []string{"scope:other"}},
		{"wrong bot activity", "GET", "/api/bots/other/chat/activity", "", 404, []string{"scope:other"}},
		{"wrong bot read", "PATCH", "/api/bots/other/chat/read", `{"read_through":"snapshot"}`, 404, []string{"scope:other"}},
		{"wrong bot stream", "GET", "/api/bots/other/chat/stream", "", 404, []string{"scope:other"}},
		{"wrong bot stop", "POST", "/api/bots/other/chat/stop", "", 404, []string{"scope:other"}},
		{"wrong bot message", "POST", "/api/bots/other/chat/messages", `{"text":"Continue","submission_id":"one"}`, 404, []string{"scope:other"}},
		{"scoped activity", "GET", "/api/bots/scout/chat/activity?after=4", "", 200, []string{"scope:scout", "activity:botchat:4"}},
		{"scoped stream", "GET", "/api/bots/scout/chat/stream", "", 204, []string{"scope:scout", "partial:botchat"}},
		{"scoped stop", "POST", "/api/bots/scout/chat/stop", "", 204, []string{"scope:scout", "stop:botchat"}},
		{"scoped read", "PATCH", "/api/bots/scout/chat/read", `{"read_through":"snapshot"}`, 204, []string{"scope:scout", "read:botchat:snapshot"}},
		{"ordinary read cannot reach bot", "PATCH", "/api/assistant/threads/botchat/read", `{"read_through":"snapshot"}`, 404, nil},
		{"ordinary read", "PATCH", "/api/assistant/threads/chat1/read", `{"read_through":"snapshot"}`, 204, []string{"read:chat1:snapshot"}},
		{"read requires a snapshot", "PATCH", "/api/assistant/threads/chat1/read", `{}`, 400, nil},
		{"ordinary activity cannot see bot", "GET", "/api/assistant/threads/botchat/activity", "", 404, nil},
		{"ordinary message cannot reach bot", "POST", "/api/assistant/threads/botchat/messages", `{"text":"Continue"}`, 404, nil},
		{"no blank message", "POST", "/api/bots/scout/chat/messages", `{"text":"  "}`, 400, nil},
		{"no oversized message", "POST", "/api/bots/scout/chat/messages", `{"text":"` + strings.Repeat("x", assistantTextMax+1) + `"}`, 400, nil},
		{"no arbitrary prompt context", "POST", "/api/bots/scout/chat/messages", `{"text":"Continue","context":"client text"}`, 400, nil},
		{"no client thread ID", "POST", "/api/bots/scout/chat/messages", `{"text":"Continue","thread_id":"botchat"}`, 400, nil},
		{"send with context", "POST", "/api/bots/scout/chat/messages", `{"text":"Continue","submission_id":"operator-send","context":{"automation_id":"a1","run":9},"question":"a1:9"}`, 202, []string{"scope:scout", "send:operator-send:Continue", "context:a1:9:a1:9"}},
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
			switch tc.name {
			case "detail reads only":
				require.Contains(t, w.Body.String(), `"questions":[{"automation_id":"a1","run":9,"id":"a1:9","text":"Which release?","answer":"","sent":false}]`)
				require.NotContains(t, w.Body.String(), `"chats"`)
			case "chat opens idle":
				require.Contains(t, w.Body.String(), `"id":"botchat"`)
				require.Contains(t, w.Body.String(), `"turns":0`)
			case "prepare saves answer but does not send":
				require.JSONEq(t, `{"text":"The last release.","context":{"automation_id":"a1","run":9},"question":"a1:9","submission_id":"saved-answer"}`, w.Body.String())
			}
		})
	}
}

func TestBotRoutesUseOperatorAuth(t *testing.T) {
	svc := &botMockService{}
	srv := automationTestServer(t, svc, "secret")
	for _, req := range []struct{ method, path string }{
		{"PUT", "/api/bots/scout"},
		{"GET", "/api/bots/scout/chat"},
		{"GET", "/api/bots/scout/chat/activity"},
		{"PATCH", "/api/bots/scout/chat/read"},
		{"GET", "/api/bots/scout/chat/stream"},
		{"POST", "/api/bots/scout/chat/stop"},
		{"POST", "/api/bots/scout/chat/messages"},
	} {
		w := automationRequest(srv, req.method, req.path, "", nil)
		require.Equal(t, http.StatusUnauthorized, w.Code)
	}
	w := automationRequest(srv, "GET", "/api/bots", "", map[string]string{"Authorization": "Bearer secret"})
	require.JSONEq(t, `{"available":true,"bots":[{"id":"scout","name":"Scout","brief":"","project":"","agent":"","open_questions":1,"chat_turns":0,"automation_count":0,"last_activity":null,"run_outcomes":["complete"],"running":false,"chat_running":false,"unread":0}]}`, w.Body.String())
	w = automationRequest(srv, "PUT", "/api/bots/scout", `{"name":"Scout"}`, map[string]string{
		"Authorization": "Bearer secret", "Origin": "http://wrong.example:8080",
	})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, svc.calls)
}
