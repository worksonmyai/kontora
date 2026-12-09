package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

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

type BotDetail struct {
	Profile     BotProfile              `json:"profile"`
	Chats       []AssistantThreadInfo   `json:"chats"`
	Runs        []BotRun                `json:"runs"`
	Automations []automation.Definition `json:"automations"`
	Receipts    []bot.Receipt           `json:"receipts"`
	Questions   []bot.Question          `json:"questions"`
	Memory      []bot.Revision          `json:"memory"`
	Followups   map[string]bot.RunRef   `json:"followups,omitempty"`
}

// BotService is an optional operator capability on Service. Its read methods
// and PrepareBotFollowup must never submit a model turn. All thread methods
// must reject a thread owned by a different bot, even when its ID exists.
type BotService interface {
	ListBots() []BotProfile
	PutBot(id string, profile BotProfile, createOnly bool) error
	DeleteBot(id string) error
	BotDetail(id string) (BotDetail, error)
	ListBotThreads(botID string) ([]AssistantThreadInfo, error)
	CreateBotThread(botID string, req CreateAssistantThreadRequest) (AssistantThreadInfo, error)
	GetBotThread(botID, threadID string) (AssistantThreadInfo, error)
	PostBotMessage(botID, threadID string, req AssistantMessageRequest) error
	UndoBotMemory(id string, expected, revision uint64) error
	PrepareBotFollowup(id, automationID string, run uint64, answer string) (AssistantThreadInfo, error)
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
	operator("GET /api/bots/{botID}/threads", s.handleBotThreads)
	operator("POST /api/bots/{botID}/threads", s.handleCreateBotThread)
	operator("GET /api/bots/{botID}/threads/{id}", s.handleBotThread)
	operator("POST /api/bots/{botID}/threads/{id}/messages", s.handleBotMessage)
	operator("GET /api/bots/{botID}/threads/{id}/activity", botThreadRoute(s.handleAssistantActivity))
	operator("GET /api/bots/{botID}/threads/{id}/stream", botThreadRoute(s.handleAssistantStream))
	operator("POST /api/bots/{botID}/threads/{id}/stop", botThreadRoute(s.handleAssistantStop))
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

// Verify ownership before using the shared Assistant activity/stream/stop paths.
func botThreadRoute(handle http.HandlerFunc) func(BotService, http.ResponseWriter, *http.Request) {
	return func(svc BotService, w http.ResponseWriter, r *http.Request) {
		if _, err := svc.GetBotThread(r.PathValue("botID"), r.PathValue("id")); err != nil {
			writeBotError(w, err)
			return
		}
		handle(w, r)
	}
}

func (s *Server) handleBots(w http.ResponseWriter, _ *http.Request) {
	svc, ok := s.svc.(BotService)
	rows := []BotProfile{}
	if ok {
		rows = append(rows, svc.ListBots()...)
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

func (s *Server) handleBotThreads(svc BotService, w http.ResponseWriter, r *http.Request) {
	threads, err := svc.ListBotThreads(r.PathValue("botID"))
	if threads == nil {
		threads = []AssistantThreadInfo{}
	}
	writeBotResponse(w, http.StatusOK, map[string]any{"threads": threads}, err)
}

func (s *Server) handleCreateBotThread(svc BotService, w http.ResponseWriter, r *http.Request) {
	var req CreateAssistantThreadRequest
	if r.ContentLength != 0 && !decodeBotJSON(w, r, &req) {
		return
	}
	thread, err := svc.CreateBotThread(r.PathValue("botID"), req)
	writeBotResponse(w, http.StatusCreated, thread, err)
}

func (s *Server) handleBotThread(svc BotService, w http.ResponseWriter, r *http.Request) {
	thread, err := svc.GetBotThread(r.PathValue("botID"), r.PathValue("id"))
	writeBotResponse(w, http.StatusOK, thread, err)
}

func (s *Server) handleBotMessage(svc BotService, w http.ResponseWriter, r *http.Request) {
	var req AssistantMessageRequest
	if !decodeBotJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Text) == "" || len(req.Text) > assistantTextMax || len(req.Context) > assistantContextMax {
		writeJSONError(w, http.StatusBadRequest, "message text is required and message/context lengths are limited")
		return
	}
	writeBotResponse(w, http.StatusAccepted, nil, svc.PostBotMessage(r.PathValue("botID"), r.PathValue("id"), req))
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
	thread, err := svc.PrepareBotFollowup(r.PathValue("botID"), r.PathValue("automationID"), n, strings.TrimSpace(req.Answer))
	writeBotResponse(w, http.StatusOK, thread, err)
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
