package web

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	PluginToolTokenPrefix    = "ktool_"
	pluginToolPath           = "/api/plugin-tools"
	pluginToolRequestsPerSec = 32
	pluginToolTimeout        = 3 * time.Second
)

var (
	ErrPluginToolDenied = errors.New("plugin tool access denied")
	pluginToolAlias     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
)

type PluginToolRequest struct {
	TicketID     string          `json:"ticket_id"`
	InvocationID string          `json:"invocation_id"`
	VisitID      string          `json:"visit_id"`
	Tool         string          `json:"tool"`
	Args         json.RawMessage `json:"args"`
}

type PluginToolService interface {
	UsePluginTool(context.Context, string, PluginToolRequest) (pluginwire.ToolResult, error)
}

// Check every credential source before any other transport can accept the
// request. An open board would otherwise ignore the tool credential.
func (s *Server) presentsPluginToolToken(r *http.Request) bool {
	for _, auth := range r.Header.Values("Authorization") {
		for part := range strings.FieldsSeq(auth) {
			if s.pluginToolToken(part) {
				return true
			}
		}
	}
	if slices.ContainsFunc(r.Header.Values(OperatorTokenHeader), s.pluginToolToken) {
		return true
	}
	for _, c := range r.CookiesNamed(tokenCookieName) {
		if s.pluginToolToken(c.Value) {
			return true
		}
	}
	return r.URL.RawQuery != "" && slices.ContainsFunc(r.URL.Query()["token"], s.pluginToolToken)
}

// A configured credential keeps its original role even if it shares the prefix.
func (s *Server) pluginToolToken(token string) bool {
	if !strings.HasPrefix(token, PluginToolTokenPrefix) || tokenMatches(s.token, token) {
		return false
	}
	for _, peer := range s.peerCredentials {
		if tokenMatches(peer.token, token) {
			return false
		}
	}
	if s.authority != nil {
		for _, operator := range s.authority.Operators {
			if tokenMatches(operator.Token, token) {
				return false
			}
		}
		for _, attempt := range s.authority.Attempts {
			if tokenMatches(attempt.Token, token) {
				return false
			}
		}
	}
	return true
}

func (s *Server) pluginToolTransport(next http.Handler) http.Handler {
	var limit pluginRequestLimiter
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != pluginToolPath {
			if s.presentsPluginToolToken(r) {
				writeJSONError(w, http.StatusForbidden, ErrPluginToolDenied.Error())
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), pluginToolTimeout)
		defer cancel()
		deadline, _ := ctx.Deadline()
		_ = http.NewResponseController(w).SetReadDeadline(deadline)
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "plugin tools require POST")
			return
		}
		if !localPluginToolRequest(r) {
			writeJSONError(w, http.StatusForbidden, ErrPluginToolDenied.Error())
			return
		}
		if !limit.allow(pluginToolRequestsPerSec) {
			w.Header().Set("Retry-After", "1")
			writeJSONError(w, http.StatusTooManyRequests, "too many plugin tool requests")
			return
		}
		token := s.pluginToolBearer(r.Header)
		svc, ok := s.svc.(PluginToolService)
		if !ok || token == "" {
			writeJSONError(w, http.StatusUnauthorized, ErrPluginToolDenied.Error())
			return
		}
		servePluginTool(w, r.WithContext(ctx), svc, token)
	})
}

func localPluginToolRequest(r *http.Request) bool {
	host, _ := splitAuthority(r.Host)
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	return err == nil && peer.Addr().Unmap().IsLoopback() && LoopbackHost(host) &&
		!hasAnyHeader(r.Header, "Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto")
}

func hasAnyHeader(h http.Header, keys ...string) bool {
	for _, key := range keys {
		if len(h.Values(key)) != 0 {
			return true
		}
	}
	return false
}

func (s *Server) pluginToolBearer(h http.Header) string {
	if len(h.Values("Authorization")) != 1 || hasAnyHeader(h, "Cookie", OperatorTokenHeader, peerBoardHeader, webhookSignatureHeader) {
		return ""
	}
	token, bearer := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	if !bearer || !s.pluginToolToken(token) || token == PluginToolTokenPrefix || !ValidPluginRequestID(token) {
		return ""
	}
	return token
}

func servePluginTool(w http.ResponseWriter, r *http.Request, svc PluginToolService, token string) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeJSONError(w, http.StatusBadRequest, "plugin tools take no query parameters")
		return
	}
	if len(r.Header.Values("Content-Type")) != 1 || len(r.Header.Values("Content-Encoding")) != 0 {
		writeJSONError(w, http.StatusUnsupportedMediaType, "plugin tools require uncompressed application/json")
		return
	}
	ctx := r.Context()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if ctx.Err() != nil {
		writeJSONError(w, http.StatusRequestTimeout, "plugin tool request expired")
		return
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "plugin tool request exceeds 16 KiB")
		return
	}
	var req PluginToolRequest
	if err != nil || jsonv2.Unmarshal(body, &req, jsonv2.RejectUnknownMembers(true), rejectJSONNull) != nil || !req.valid() {
		writeJSONError(w, http.StatusBadRequest, "invalid plugin tool request")
		return
	}
	result, err := svc.UsePluginTool(ctx, token, req)
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(ctx.Err(), context.DeadlineExceeded):
		writeJSONError(w, http.StatusGatewayTimeout, "plugin tool timed out")
	case errors.Is(err, ErrPluginToolDenied):
		writeJSONError(w, http.StatusForbidden, ErrPluginToolDenied.Error())
	case err != nil || ctx.Err() != nil:
		writeJSONError(w, http.StatusServiceUnavailable, "plugin tool unavailable")
	case result.Validate() != nil:
		writeJSONError(w, http.StatusBadGateway, "invalid plugin tool result")
	default:
		writeJSON(w, http.StatusOK, result)
	}
}

func (req PluginToolRequest) valid() bool {
	return validPluginTicket(req.TicketID) && ValidPluginRequestID(req.InvocationID) && validPluginTicket(req.VisitID) &&
		pluginToolAlias.MatchString(req.Tool) && len(req.Args) <= pluginwire.MaxToolArgsBytes && req.Args.Kind() == '{'
}
