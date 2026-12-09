package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

const BotTokenPrefix = "kbot_"

var (
	ErrBotCredential   = errors.New("bot execution credential expired or invalid")
	ErrBotActionDenied = errors.New("bot action denied")
)

type BotToolRequest struct {
	Name      string `json:"name"`
	RequestID string `json:"request_id"`
	Arguments string `json:"arguments"`
}

type botToolService interface {
	CheckBotToken(string) bool
	UseBotTool(context.Context, string, BotToolRequest) (any, error)
	BotToolHelp() string
}

// Bot credentials never enter the operator mux, including on an open board.
// Host/origin validation still wraps both transports.
func (s *Server) botTransport(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		operatorToken := tokenMatches(s.token, token)
		path := r.URL.EscapedPath()
		if path != "/api/bot-tool" && path != "/api/bot-mcp" {
			if strings.HasPrefix(token, BotTokenPrefix) && !operatorToken {
				writeJSONError(w, http.StatusForbidden, "bot credential only authorizes bot tools")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "bot tools use POST")
			return
		}
		svc, ok := s.svc.(botToolService)
		if !ok || operatorToken || !svc.CheckBotToken(token) {
			writeJSONError(w, http.StatusUnauthorized, ErrBotCredential.Error())
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
		if path == "/api/bot-mcp" {
			s.serveBotMCP(w, r, svc, token)
			return
		}
		var req BotToolRequest
		if err := decodeAutomationJSON(w, r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid bot tool request")
			return
		}
		result, err := svc.UseBotTool(r.Context(), token, req)
		if err == nil {
			writeJSON(w, http.StatusOK, result)
			return
		}
		switch {
		case errors.Is(err, ErrBotCredential):
			writeJSONError(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, ErrBotActionDenied):
			writeJSONError(w, http.StatusForbidden, err.Error())
		default:
			writeBotError(w, err)
		}
	})
}

type botRPCRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func (s *Server) serveBotMCP(w http.ResponseWriter, r *http.Request, svc botToolService, token string) {
	var req botRPCRequest
	if err := decodeAutomationJSON(w, r, &req); err != nil || req.Version != "2.0" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32600, "message": "invalid JSON-RPC request"}})
		return
	}
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	response := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		switch params.ProtocolVersion {
		case "2025-03-26", "2025-06-18", "2025-11-25":
		default:
			params.ProtocolVersion = "2025-11-25"
		}
		response["result"] = map[string]any{
			"protocolVersion": params.ProtocolVersion,
			"serverInfo":      map[string]string{"name": "kontora", "version": "1"},
			"capabilities":    map[string]any{"tools": map[string]any{}},
		}
	case "ping":
		response["result"] = map[string]any{}
	case "tools/list":
		response["result"] = map[string]any{"tools": []any{map[string]any{
			"name": "kontora_action", "description": svc.BotToolHelp(),
			"inputSchema": map[string]any{
				"type": "object", "required": []string{"name", "request_id", "arguments"}, "additionalProperties": false,
				"properties": map[string]any{
					"name":       map[string]string{"type": "string", "description": "Operation name, such as ticket.queue"},
					"request_id": map[string]string{"type": "string", "description": "Unique for this action within the execution"},
					"arguments":  map[string]string{"type": "string", "description": "JSON object encoded as a string"},
				},
			},
		}}}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments BotToolRequest `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name != "kontora_action" {
			response["error"] = map[string]any{"code": -32602, "message": "unknown tool or invalid arguments"}
			break
		}
		value, err := svc.UseBotTool(r.Context(), token, params.Arguments)
		data, encodeErr := json.Marshal(value)
		text := string(data)
		if err != nil {
			text = err.Error()
		} else if encodeErr != nil {
			text = "could not encode tool result"
		}
		response["result"] = map[string]any{
			"content": []any{map[string]string{"type": "text", "text": text}},
			"isError": err != nil || encodeErr != nil,
		}
	default:
		response["error"] = map[string]any{"code": -32601, "message": "method not found"}
	}
	writeJSON(w, http.StatusOK, response)
}
