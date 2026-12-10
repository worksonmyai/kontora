package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/ticket"
)

const supervisorTestToken = SupervisorTokenPrefix + "test-capability"

type supervisorStub struct {
	mockService
	tools        []SupervisorToolRequest
	replies      []SupervisorReplyRequest
	publications []SupervisorPublicationRequest
	err          error
}

func (*supervisorStub) CheckSupervisorToken(token string) bool { return token == supervisorTestToken }

func (s *supervisorStub) UseSupervisorTool(_ context.Context, _ string, req SupervisorToolRequest) (any, error) {
	s.tools = append(s.tools, req)
	return map[string]string{"result": "started"}, s.err
}

func (s *supervisorStub) SupervisorReply(_ string, req SupervisorReplyRequest) (SupervisorReplyResult, error) {
	s.replies = append(s.replies, req)
	return SupervisorReplyResult{QuestionID: req.QuestionID, Revision: req.Revision, Answer: req.Answer, Queued: true}, s.err
}

func (s *supervisorStub) SupervisorPublication(_ string, req SupervisorPublicationRequest) (*ticket.SupervisorPublication, error) {
	s.publications = append(s.publications, req)
	return &ticket.SupervisorPublication{Decision: req.Decision}, s.err
}

func TestSupervisorToolTransport(t *testing.T) {
	call := `{"name":"start","request_id":"s1","arguments":{"child":"kon-c1"}}`
	for _, tc := range []struct {
		name, board, token, method, path, result string
		err                                      error
		status, calls                            int
	}{
		{name: "scoped tool", token: supervisorTestToken, method: "POST", path: "/api/supervisor-tool", result: `"result":"started"`, status: http.StatusOK, calls: 1},
		{name: "operator token is not a supervisor", token: "operator-token", method: "POST", path: "/api/supervisor-tool", result: "credential expired or invalid", status: http.StatusUnauthorized},
		{name: "unknown supervisor token", token: SupervisorTokenPrefix + "other", method: "POST", path: "/api/supervisor-tool", result: "credential expired or invalid", status: http.StatusUnauthorized},
		{name: "GET refused", token: supervisorTestToken, method: "GET", path: "/api/supervisor-tool", result: "use POST", status: http.StatusMethodNotAllowed},
		{name: "no board API", token: supervisorTestToken, method: "GET", path: "/api/tickets", result: "only authorizes supervisor tools", status: http.StatusForbidden},
		{name: "no board API without a board token", board: "-", token: supervisorTestToken, method: "GET", path: "/api/tickets", result: "only authorizes supervisor tools", status: http.StatusForbidden},
		{name: "configured token never treated as supervisor", board: supervisorTestToken, token: supervisorTestToken, method: "POST", path: "/api/supervisor-tool", result: "credential expired or invalid", status: http.StatusUnauthorized},
		{name: "denied action", token: supervisorTestToken, method: "POST", path: "/api/supervisor-tool", err: fmt.Errorf("%w: not a child", ErrSupervisorDenied), result: "not a child", status: http.StatusForbidden, calls: 1},
		{name: "ended turn", token: supervisorTestToken, method: "POST", path: "/api/supervisor-tool", err: ErrSupervisorCredential, result: "expired", status: http.StatusUnauthorized, calls: 1},
		{name: "refused transition", token: supervisorTestToken, method: "POST", path: "/api/supervisor-tool", err: fmt.Errorf("%w: second retry", ErrInvalidState), result: "second retry", status: http.StatusConflict, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &supervisorStub{err: tc.err}
			board := "operator-token"
			switch tc.board {
			case "-":
				board = ""
			case "":
			default:
				board = tc.board
			}
			w := automationRequest(automationTestServer(t, svc, board), tc.method, tc.path, call, map[string]string{"Authorization": "Bearer " + tc.token})
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), tc.result)
			require.Len(t, svc.tools, tc.calls)
			if tc.calls != 0 {
				assert.Equal(t, SupervisorToolRequest{Name: "start", RequestID: "s1", Arguments: map[string]any{"child": "kon-c1"}}, svc.tools[0])
			}
		})
	}
}

func TestSupervisorOperatorHandlers(t *testing.T) {
	reply := `{"question_id":"q1","revision":2,"answer":"Keep it.","request_id":"r1"}`
	pr := `{"decision":"pull_request","remote":"origin","repository":"acme/widget","head":"kontora/epic","base":"main","request_id":"p1"}`
	for _, tc := range []struct {
		name, path, body, result string
		err                      error
		status                   int
	}{
		{name: "reply", path: "reply", body: reply, result: `"queued":true`, status: http.StatusOK},
		{name: "reply needs an answer", path: "reply", body: `{"question_id":"q1","revision":2,"answer":" ","request_id":"r1"}`, result: "answer", status: http.StatusBadRequest},
		{name: "reply needs a request ID", path: "reply", body: `{"question_id":"q1","revision":2,"answer":"Yes."}`, result: "request_id", status: http.StatusBadRequest},
		{name: "unknown reply field", path: "reply", body: `{"question_id":"q1","revision":2,"answer":"Yes.","request_id":"r1","queued":true}`, result: "invalid supervisor reply", status: http.StatusBadRequest},
		{name: "oversized answer", path: "reply", body: `{"question_id":"q1","revision":2,"request_id":"r1","answer":"` + strings.Repeat("a", 17<<10) + `"}`, result: "answer", status: http.StatusBadRequest},
		{name: "stale question", path: "reply", body: reply, err: fmt.Errorf("%w: the supervisor question changed", ErrInvalidState), result: "question changed", status: http.StatusConflict},
		{name: "pull request decision", path: "publication", body: pr, result: `"decision":"pull_request"`, status: http.StatusOK},
		{name: "local decision", path: "publication", body: `{"decision":"local","request_id":"p2"}`, result: `"decision":"local"`, status: http.StatusOK},
		{name: "local decision has no destination", path: "publication", body: `{"decision":"local","remote":"origin","request_id":"p2"}`, result: "local", status: http.StatusBadRequest},
		{name: "pull request needs a repository", path: "publication", body: `{"decision":"pull_request","remote":"origin","repository":"widget","head":"h","base":"main","request_id":"p3"}`, result: "repository", status: http.StatusBadRequest},
		{name: "option-like remote", path: "publication", body: `{"decision":"pull_request","remote":"--upload-pack=x","repository":"acme/widget","head":"h","base":"main","request_id":"p4"}`, result: "remote", status: http.StatusBadRequest},
		{name: "unknown decision", path: "publication", body: `{"decision":"release","request_id":"p5"}`, result: "decision", status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &supervisorStub{err: tc.err}
			w := automationRequest(automationTestServer(t, svc, "operator-token"), "POST", "/api/tickets/kon-epic/supervisor/"+tc.path, tc.body,
				map[string]string{"Authorization": "Bearer operator-token"})
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), tc.result)
			calls := len(svc.replies) + len(svc.publications)
			if tc.status == http.StatusBadRequest {
				assert.Zero(t, calls, "invalid input never reaches the daemon")
			} else {
				assert.Equal(t, 1, calls)
			}
		})
	}

	svc := &supervisorStub{}
	w := automationRequest(automationTestServer(t, svc, "operator-token"), "POST", "/api/tickets/kon-epic/supervisor/reply", reply,
		map[string]string{"Authorization": "Bearer " + supervisorTestToken})
	require.Equal(t, http.StatusForbidden, w.Code, "a supervisor cannot answer its own question")
	require.Empty(t, svc.replies)
}
