package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/assistant"
	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/bot"
)

var (
	ErrBotNotFound    = errors.New("bot not found")
	ErrBotConflict    = errors.New("bot state changed")
	ErrInvalidBot     = errors.New("invalid bot request")
	ErrBotUnavailable = errors.New("bots are unavailable")
)

// BotProfile is the editable operator brief, not the bot's learned memory.
// IDs are supplied by the URL on PUT and are immutable after creation.
type BotProfile struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name"`
	Brief   string `json:"brief"`
	Project string `json:"project"`
	Agent   string `json:"agent"`
}

type BotTicketAction struct {
	BotID string `json:"bot_id"`
	Name  string `json:"name"`
	bot.Receipt
}

type BotRun struct {
	automation.Run
	FollowupAvailable bool `json:"followup_available"`
}

type BotListRow struct {
	BotProfile
	OpenQuestions   int        `json:"open_questions"`
	ChatTurns       int        `json:"chat_turns"`
	AutomationCount int        `json:"automation_count"`
	LastActivity    *time.Time `json:"last_activity"`
	RunOutcomes     []string   `json:"run_outcomes"`
	Running         bool       `json:"running"`
	ChatRunning     bool       `json:"chat_running"`
	Unread          int        `json:"unread"`
}

// BotChatRun is the notification shown in chat when a bot run finishes.
type BotChatRun struct {
	AutomationID string    `json:"automation_id"`
	N            uint64    `json:"n"`
	At           time.Time `json:"at"`
	Name         string    `json:"name"`
	Result       string    `json:"result"`
	Question     string    `json:"question,omitempty"`
}

type BotQuestion struct {
	bot.RunRef
	ID     string `json:"id"`
	Text   string `json:"text"`
	Answer string `json:"answer"`
	Sent   bool   `json:"sent"`
	Turn   int    `json:"turn,omitempty"`
}

type BotReceipt struct {
	bot.Receipt
	TicketTitle string `json:"ticket_title,omitempty"`
}

type BotDetail struct {
	Profile     BotProfile              `json:"profile"`
	Chat        AssistantThreadInfo     `json:"chat"`
	Runs        []BotRun                `json:"runs"`
	Automations []automation.Definition `json:"automations"`
	Receipts    []BotReceipt            `json:"receipts"`
	Questions   []BotQuestion           `json:"questions"`
	Memory      []bot.Revision          `json:"memory"`
}

const BotTextMax = assistantTextMax

type BotMessageRequest struct {
	Text         string      `json:"text"`
	Autonomy     string      `json:"autonomy,omitempty"`
	SubmissionID string      `json:"submission_id"`
	Context      *bot.RunRef `json:"context,omitempty"`
	Question     string      `json:"question,omitempty"`
}

type BotFollowupDraft struct {
	Text         string     `json:"text"`
	Context      bot.RunRef `json:"context"`
	Question     string     `json:"question,omitempty"`
	SubmissionID string     `json:"submission_id,omitempty"`
}

// BotService exposes the operator's bot routes. Only PostBotMessage admits a model turn.
type BotService interface {
	ListBots() ([]BotListRow, error)
	PutBot(id string, profile BotProfile, createOnly bool) error
	DeleteBot(id string) error
	BotDetail(id string) (BotDetail, error)
	GetBotChat(botID string) (AssistantThreadInfo, error)
	BotChatID(botID string) (string, error)
	PostBotMessage(botID string, req BotMessageRequest) error
	UndoBotMemory(id string, expected, revision uint64) error
	PrepareBotFollowup(id, automationID string, run uint64, answer string) (BotFollowupDraft, error)
}

func (s *Server) registerBotRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/bots", s.handleBots)
	operator := func(pattern string, handle func(BotService, http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			svc, ok := s.svc.(BotService)
			if !ok {
				writeBotError(w, ErrBotUnavailable)
				return
			}
			handle(svc, w, r)
		})
	}
	operator("GET /api/bots/{botID}", s.handleBotDetail)
	operator("PUT /api/bots/{botID}", s.handlePutBot)
	operator("DELETE /api/bots/{botID}", s.handleDeleteBot)
	operator("GET /api/bots/{botID}/chat", s.handleBotChat)
	operator("POST /api/bots/{botID}/chat/messages", s.handleBotMessage)
	operator("GET /api/bots/{botID}/chat/activity", botChatRoute(s.handleAssistantActivity))
	operator("PATCH /api/bots/{botID}/chat/read", botChatRoute(s.handleChatRead))
	operator("GET /api/bots/{botID}/chat/stream", botChatRoute(s.handleAssistantStream))
	operator("POST /api/bots/{botID}/chat/stop", botChatRoute(s.handleAssistantStop))
	operator("POST /api/bots/{botID}/memory/undo", s.handleUndoBotMemory)
	operator("POST /api/bots/{botID}/runs/{automationID}/{n}/followup", s.handleBotFollowup)
}

// Bot threads must go through the bot-scoped URLs, even for operator reads.
func ordinaryAssistantThread(handle http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if assistant.IsBotID(r.PathValue("id")) {
			writeServiceError(w, ErrAssistantNotFound)
			return
		}
		handle(w, r)
	}
}

func botChatRoute(handle http.HandlerFunc) func(BotService, http.ResponseWriter, *http.Request) {
	return func(svc BotService, w http.ResponseWriter, r *http.Request) {
		id, err := svc.BotChatID(r.PathValue("botID"))
		if err != nil {
			writeBotError(w, err)
			return
		}
		r.SetPathValue("id", id)
		handle(w, r)
	}
}

func (s *Server) handleBots(w http.ResponseWriter, _ *http.Request) {
	svc, ok := s.svc.(BotService)
	rows := []BotListRow{}
	if ok {
		list, err := svc.ListBots()
		if err != nil {
			writeBotError(w, err)
			return
		}
		rows = append(rows, list...)
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": ok, "bots": rows})
}

func (s *Server) handleBotDetail(svc BotService, w http.ResponseWriter, r *http.Request) {
	detail, err := svc.BotDetail(r.PathValue("botID"))
	writeBotResponse(w, http.StatusOK, detail, err)
}

func (s *Server) handlePutBot(svc BotService, w http.ResponseWriter, r *http.Request) {
	var req struct {
		BotProfile
		CreateOnly bool `json:"create_only"`
	}
	if !decodeBotJSON(w, r, &req) {
		return
	}
	id := r.PathValue("botID")
	if req.ID != "" && req.ID != id {
		writeJSONError(w, http.StatusBadRequest, "profile ID must match the URL")
		return
	}
	req.ID = id
	writeBotResponse(w, http.StatusNoContent, nil, svc.PutBot(id, req.BotProfile, req.CreateOnly))
}

func (s *Server) handleDeleteBot(svc BotService, w http.ResponseWriter, r *http.Request) {
	writeBotResponse(w, http.StatusNoContent, nil, svc.DeleteBot(r.PathValue("botID")))
}

func (s *Server) handleBotChat(svc BotService, w http.ResponseWriter, r *http.Request) {
	chat, err := svc.GetBotChat(r.PathValue("botID"))
	writeBotResponse(w, http.StatusOK, chat, err)
}

func (s *Server) handleBotMessage(svc BotService, w http.ResponseWriter, r *http.Request) {
	var req BotMessageRequest
	if !decodeBotJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Text) == "" || len(req.Text) > assistantTextMax {
		writeJSONError(w, http.StatusBadRequest, "message text is required and must be at most 32 KiB")
		return
	}
	writeBotResponse(w, http.StatusAccepted, nil, svc.PostBotMessage(r.PathValue("botID"), req))
}

func (s *Server) handleUndoBotMemory(svc BotService, w http.ResponseWriter, r *http.Request) {
	var req struct {
		Expected uint64  `json:"expected"`
		Revision *uint64 `json:"revision"`
	}
	if !decodeBotJSON(w, r, &req) {
		return
	}
	if req.Expected == 0 || req.Revision == nil {
		writeJSONError(w, http.StatusBadRequest, "expected and target revisions are required")
		return
	}
	writeBotResponse(w, http.StatusNoContent, nil, svc.UndoBotMemory(r.PathValue("botID"), req.Expected, *req.Revision))
}

func (s *Server) handleBotFollowup(svc BotService, w http.ResponseWriter, r *http.Request) {
	n, err := strconv.ParseUint(r.PathValue("n"), 10, 64)
	if err != nil || n == 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid run number")
		return
	}
	var req struct {
		Answer string `json:"answer"`
	}
	if !decodeBotJSON(w, r, &req) {
		return
	}
	if len(req.Answer) > assistantTextMax {
		writeJSONError(w, http.StatusBadRequest, "answer is too long")
		return
	}
	draft, err := svc.PrepareBotFollowup(r.PathValue("botID"), r.PathValue("automationID"), n, strings.TrimSpace(req.Answer))
	writeBotResponse(w, http.StatusOK, draft, err)
}

func decodeBotJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := decodeAutomationJSON(w, r, dst); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return true
}

func writeBotResponse(w http.ResponseWriter, status int, value any, err error) {
	if err != nil {
		writeBotError(w, err)
	} else if value == nil {
		w.WriteHeader(status)
	} else {
		writeJSON(w, status, value)
	}
}

func writeBotError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidBot):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrBotNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrBotConflict), errors.Is(err, bot.ErrConflict):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrBotUnavailable):
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
	default:
		writeAutomationError(w, err)
	}
}
