package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/ticket"
)

const SupervisorTokenPrefix = "ksup_"

var (
	ErrSupervisorCredential = errors.New("supervisor credential expired or invalid")
	ErrSupervisorDenied     = errors.New("supervisor action denied")
)

// SupervisorInfo projects an activated epic's turn state. Waiting is
// "children" or "reply" while an armed wait parks the epic.
type SupervisorInfo struct {
	// Branch is the epic branch a pull_request decision must name as head.
	Branch      string                         `json:"branch,omitempty"`
	Waiting     string                         `json:"waiting,omitempty"`
	Disarmed    bool                           `json:"disarmed,omitempty"`
	Ready       string                         `json:"ready,omitempty"`
	Turns       int                            `json:"turns,omitempty"`
	Summary     string                         `json:"summary,omitempty"`
	Handoff     string                         `json:"handoff,omitempty"`
	Question    *ticket.SupervisorQuestion     `json:"question,omitempty"`
	Decisions   []ticket.SupervisorDecision    `json:"decisions,omitempty"`
	Watching    []ticket.SupervisorWatch       `json:"watching,omitempty"`
	Publication *ticket.SupervisorPublication  `json:"publication,omitempty"`
	Retries     []string                       `json:"retries,omitempty"`
	Takeovers   []string                       `json:"takeovers,omitempty"`
	Verified    *ticket.SupervisorVerification `json:"verified,omitempty"`
}

// SupervisorReplyRequest answers the open question named by ID and revision.
type SupervisorReplyRequest struct {
	QuestionID string `json:"question_id"`
	Revision   int    `json:"revision"`
	Answer     string `json:"answer"`
	RequestID  string `json:"request_id"`
	Operator   string `json:"-"`
}

type SupervisorReplyResult struct {
	QuestionID string    `json:"question_id"`
	Revision   int       `json:"revision"`
	Answer     string    `json:"answer"`
	AnsweredAt time.Time `json:"answered_at"`
	Duplicate  bool      `json:"duplicate,omitempty"`
	// Queued reports that the reply admitted a supervisor turn.
	Queued bool `json:"queued"`
}

// SupervisorPublicationRequest records the operator's delivery decision.
type SupervisorPublicationRequest struct {
	Decision   string `json:"decision"`
	Remote     string `json:"remote,omitempty"`
	Repository string `json:"repository,omitempty"`
	Head       string `json:"head,omitempty"`
	Base       string `json:"base,omitempty"`
	RequestID  string `json:"request_id"`
	Operator   string `json:"-"`
}

const maxSupervisorAnswer = 16 << 10

func (r SupervisorReplyRequest) Validate() error {
	if !validRequestID(r.RequestID) || r.QuestionID == "" || r.Revision < 0 {
		return errors.New("question_id, revision and request_id are required")
	}
	if strings.TrimSpace(r.Answer) == "" || len(r.Answer) > maxSupervisorAnswer || !utf8.ValidString(r.Answer) || strings.ContainsRune(r.Answer, 0) {
		return errors.New("answer must be nonblank text up to 16 KiB")
	}
	return nil
}

func (r SupervisorPublicationRequest) Validate() error {
	if !validRequestID(r.RequestID) {
		return errors.New("request_id is required")
	}
	switch r.Decision {
	case "local":
		if r.Remote != "" || r.Repository != "" || r.Head != "" || r.Base != "" {
			return errors.New("a local decision takes no destination")
		}
	case "pull_request":
		if !safeGitName(r.Remote) || !safeGitName(r.Head) || !safeGitName(r.Base) || !validRepository(r.Repository) {
			return errors.New("pull_request requires remote, repository (owner/name), head and base")
		}
	default:
		return errors.New("decision must be local or pull_request")
	}
	return nil
}

func validRequestID(id string) bool {
	return id != "" && len(id) <= 128 && !strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

func safeGitName(s string) bool {
	return s != "" && len(s) <= 255 && !strings.HasPrefix(s, "-") && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '\\' })
}

func validRepository(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	return ok && safeGitName(owner) && safeGitName(name) && !strings.Contains(name, "/")
}

// SupervisorService is the daemon-only operator API for epic supervisors.
type SupervisorService interface {
	SupervisorReply(id string, req SupervisorReplyRequest) (SupervisorReplyResult, error)
	SupervisorPublication(id string, req SupervisorPublicationRequest) (*ticket.SupervisorPublication, error)
}

// SupervisorToolRequest is one invocation-scoped child operation.
type SupervisorToolRequest struct {
	Name      string         `json:"name"`
	RequestID string         `json:"request_id,omitempty"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

type supervisorToolService interface {
	CheckSupervisorToken(string) bool
	UseSupervisorTool(context.Context, string, SupervisorToolRequest) (any, error)
}

func (s *Server) handleSupervisorReply(w http.ResponseWriter, r *http.Request) {
	var req SupervisorReplyRequest
	if err := decodeAutomationJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid supervisor reply")
		return
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	svc, ok := s.svc.(SupervisorService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "supervisor replies require the daemon")
		return
	}
	req.Operator, _ = OperatorIdentity(r.Context())
	result, err := svc.SupervisorReply(r.PathValue("id"), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleSupervisorPublication(w http.ResponseWriter, r *http.Request) {
	var req SupervisorPublicationRequest
	if err := decodeAutomationJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid publication decision")
		return
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	svc, ok := s.svc.(SupervisorService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "publication decisions require the daemon")
		return
	}
	req.Operator, _ = OperatorIdentity(r.Context())
	result, err := svc.SupervisorPublication(r.PathValue("id"), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// supervisorTransport serves /api/supervisor-tool. Supervisor credentials never
// reach the operator mux, and operator credentials do not authorize tools.
func (s *Server) supervisorTransport(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		operatorToken := tokenMatches(s.token, token)
		if r.URL.EscapedPath() != "/api/supervisor-tool" {
			if strings.HasPrefix(token, SupervisorTokenPrefix) && !operatorToken {
				writeJSONError(w, http.StatusForbidden, "supervisor credential only authorizes supervisor tools")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "supervisor tools use POST")
			return
		}
		svc, ok := s.svc.(supervisorToolService)
		if !ok || operatorToken || !strings.HasPrefix(token, SupervisorTokenPrefix) || !svc.CheckSupervisorToken(token) {
			writeJSONError(w, http.StatusUnauthorized, ErrSupervisorCredential.Error())
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
		var req SupervisorToolRequest
		if err := decodeAutomationJSON(w, r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid supervisor tool request")
			return
		}
		result, err := svc.UseSupervisorTool(r.Context(), token, req)
		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, result)
		case errors.Is(err, ErrSupervisorCredential):
			writeJSONError(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, ErrSupervisorDenied):
			writeJSONError(w, http.StatusForbidden, err.Error())
		default:
			writeServiceError(w, err)
		}
	})
}
