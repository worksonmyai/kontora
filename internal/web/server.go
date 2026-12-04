package web

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"
)

//go:embed static
var staticFS embed.FS

// The UI module sources, compiled to /app.js at startup. They live outside
// static/ because buildAssets serves every file it finds there, and the
// sources are not what the browser should get.
//
//go:embed ui
var uiFS embed.FS

type Server struct {
	svc          TicketService
	broker       *SSEBroker
	httpSrv      *http.Server
	log          *slog.Logger
	listener     net.Listener
	token        string
	assets       map[string]*staticAsset
	orchestrator OrchestratorService
	authority    *AuthorityConfig

	// wsPatterns is the resolved Host allowlist spelled the way
	// coder/websocket matches origins.
	wsPatterns []string
}

type ServerOption func(*Server) error

func WithOrchestratorService(service OrchestratorService) ServerOption {
	return func(s *Server) error {
		if service == nil {
			return fmt.Errorf("orchestrator service is required")
		}
		s.orchestrator = service
		return nil
	}
}

func WithAuthority(authority AuthorityConfig) ServerOption {
	return func(s *Server) error { s.authority = &authority; return nil }
}

func New(svc TicketService, broker *SSEBroker, host string, port int, token string, allowedHosts []string, _ string, log *slog.Logger, options ...ServerOption) (*Server, error) {
	assets, err := loadAssets()
	if err != nil {
		return nil, err
	}
	resolved := resolveAllowedHosts(host, allowedHosts)
	s := &Server{
		svc:        svc,
		broker:     broker,
		log:        log,
		token:      token,
		assets:     assets,
		wsPatterns: wsOriginPatterns(resolved),
	}

	for _, option := range options {
		if option == nil {
			return nil, fmt.Errorf("nil web server option")
		}
		if err := option(s); err != nil {
			return nil, err
		}
	}
	if s.orchestrator != nil && (s.authority == nil || len(s.authority.Operators) == 0) {
		return nil, fmt.Errorf("orchestrator service requires transport-established operator authority")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /api/objectives", s.handleObjectives)
	mux.HandleFunc("GET /api/objectives/{id}", s.handleObjective)
	mux.HandleFunc("POST /api/objectives", s.handleObjectiveControl)
	mux.HandleFunc("POST /api/objectives/{id}/controls", s.handleObjectiveControl)
	s.registerSecondaryRoutes(mux)
	s.registerAutomationRoutes(mux)
	mux.HandleFunc("GET /api/tickets", s.handleListTickets)
	mux.HandleFunc("POST /api/tickets", s.handleCreateTicket)
	mux.HandleFunc("GET /api/stats", s.handleGetStats)
	mux.HandleFunc("GET /api/plugins", s.handleListPlugins)
	mux.HandleFunc("POST /api/plugins/{name}/reload", s.handleReloadPlugin)
	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/config/raw", s.handleGetRawConfig)
	mux.HandleFunc("PUT /api/config/raw", s.handlePutRawConfig)
	mux.HandleFunc("PUT /api/config/theme", s.handlePutThemePreference)
	mux.HandleFunc("GET /api/tickets/{id}", s.handleGetTicket)
	mux.HandleFunc("GET /api/tickets/{id}/cost", s.handleGetTicketCost)
	mux.HandleFunc("DELETE /api/tickets/{id}", s.handleDeleteTicket)
	mux.HandleFunc("POST /api/tickets/{id}/pause", s.handlePause)
	mux.HandleFunc("POST /api/tickets/{id}/retry", s.handleRetry)
	mux.HandleFunc("POST /api/tickets/{id}/workflow-restart", s.handleWorkflowRestart)
	mux.HandleFunc("POST /api/tickets/{id}/workflow-recover", s.handleWorkflowRecover)
	mux.HandleFunc("POST /api/tickets/{id}/workflow-release", s.handleWorkflowRelease)
	mux.HandleFunc("POST /api/workflow-events/deployment", s.handleDeploymentRelease)
	mux.HandleFunc("POST /api/tickets/{id}/run", s.handleRun)
	mux.HandleFunc("POST /api/tickets/{id}/skip", s.handleSkip)
	mux.HandleFunc("POST /api/tickets/{id}/set-stage", s.handleSetStage)
	mux.HandleFunc("POST /api/tickets/{id}/schedule", s.handleSchedule)
	mux.HandleFunc("POST /api/tickets/{id}/move", s.handleMove)
	// This pattern is more specific than GET /api/tickets/{id}, so the mux
	// prefers it: a ticket whose id is literally "archived" is unreachable by
	// that path. Every other route reaches it.
	mux.HandleFunc("GET /api/tickets/archived", s.handleListArchived)
	mux.HandleFunc("POST /api/tickets/{id}/archive", s.handleArchive)
	mux.HandleFunc("POST /api/tickets/{id}/restore", s.handleRestore)
	mux.HandleFunc("POST /api/tickets/{id}/note", s.handleAddNote)
	mux.HandleFunc("PATCH /api/tickets/{id}/notes/{noteID}", s.handleEditNote)
	mux.HandleFunc("DELETE /api/tickets/{id}/notes/{noteID}", s.handleDeleteNote)
	mux.HandleFunc("POST /api/tickets/{id}/notes/{noteID}/reactions", s.handleAddReaction)
	mux.HandleFunc("DELETE /api/tickets/{id}/notes/{noteID}/reactions/{emoji}", s.handleDropReaction)
	mux.HandleFunc("POST /api/tickets/{id}/summary", s.handleSetSummary)
	mux.HandleFunc("POST /api/tickets/{id}/init", s.handleInit)
	mux.HandleFunc("POST /api/tickets/{id}/dep", s.handleAddDependency)
	mux.HandleFunc("POST /api/tickets/{id}/undep", s.handleRemoveDependency)
	mux.HandleFunc("POST /api/tickets/{id}/link", s.handleLink)
	mux.HandleFunc("POST /api/tickets/{id}/unlink", s.handleUnlink)
	mux.HandleFunc("POST /api/tickets/{id}/parent", s.handleSetParent)
	mux.HandleFunc("POST /api/tickets/{id}/unparent", s.handleClearParent)
	mux.HandleFunc("PUT /api/tickets/{id}/children", s.handleSetChildOrder)
	mux.HandleFunc("PUT /api/tickets/{id}", s.handleUpdateTicket)
	mux.HandleFunc("POST /api/tickets/upload", s.handleUploadTickets)
	mux.HandleFunc("GET /api/tickets/{id}/logs", s.handleGetLogs)
	mux.HandleFunc("GET /api/tickets/{id}/activity", s.handleGetActivity)
	mux.HandleFunc("GET /api/tickets/{id}/changes", s.handleGetChanges)
	mux.HandleFunc("GET /api/tickets/{id}/chain", s.handleGetChain)
	mux.HandleFunc("POST /api/tickets/{id}/plannotator-review", s.handlePlannotatorReview)
	mux.HandleFunc("POST /api/tickets/{id}/plannotator-annotate", s.handlePlannotatorAnnotate)
	mux.HandleFunc("GET /api/assistant/companion", s.handleCompanion)
	mux.HandleFunc("PATCH /api/assistant/companion", s.handleCompanionCatchUp)
	mux.HandleFunc("PATCH /api/assistant/companion/items/{id}", s.handleCompanionRead)
	mux.HandleFunc("POST /api/assistant/companion/messages", s.handleCompanionMessage)
	mux.HandleFunc("GET /api/assistant", s.handleAssistantConfig)
	mux.HandleFunc("GET /api/assistant/threads", s.handleListAssistantThreads)
	mux.HandleFunc("POST /api/assistant/threads", s.handleCreateAssistantThread)
	mux.HandleFunc("GET /api/assistant/threads/{id}", s.handleGetAssistantThread)
	mux.HandleFunc("DELETE /api/assistant/threads/{id}", s.handleDeleteAssistantThread)
	mux.HandleFunc("GET /api/assistant/threads/{id}/activity", s.handleAssistantActivity)
	mux.HandleFunc("GET /api/assistant/threads/{id}/stream", s.handleAssistantStream)
	mux.HandleFunc("POST /api/assistant/threads/{id}/messages", s.handleAssistantMessage)
	mux.HandleFunc("POST /api/assistant/threads/{id}/stop", s.handleAssistantStop)
	// The person's answer and the agent's question are separate routes: the
	// first is a browser call on a session cookie, the second is the agent's
	// own, authenticated by the per-turn nonce in its environment.
	mux.HandleFunc("POST /api/assistant/gate/ask", s.handleAssistantGateAsk)
	mux.HandleFunc("POST /api/assistant/gate/{gid}", s.handleAssistantGate)
	mux.HandleFunc("GET /api/events", s.handleSSE)
	mux.HandleFunc("GET /ws/terminal/{id}", s.handleTerminalWS)
	mux.Handle("GET /", s.staticHandler(http.HandlerFunc(s.serveAsset)))

	authenticated, err := AuthorityMiddleware(s.token, s.authority, gzipMiddleware(mux))
	if err != nil {
		return nil, err
	}
	s.httpSrv = &http.Server{
		Addr:              net.JoinHostPort(UnbracketHost(host), strconv.Itoa(port)),
		Handler:           securityMiddleware(resolved, authenticated),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s, nil
}

// staticHandler serves the embedded UI. When a token is configured and the
// request carries a ?token= that matches it, it sets the kontora_token cookie
// so subsequent same-origin fetch/EventSource/WebSocket calls (which cannot set
// headers) authenticate automatically. Only a valid token writes the cookie, so
// a /?token=garbage link cannot overwrite a working cookie. The cookie is
// HttpOnly and SameSite=Lax; Secure is set whenever the browser connection is
// HTTPS, including behind a TLS-terminating proxy (via X-Forwarded-Proto). On
// plain HTTP it stays unset, since marking it Secure there would make the
// browser drop it and break the tailnet-over-HTTP flow. A MaxAge makes it a
// persistent cookie so the token survives browser restarts instead of being
// cleared at session end.
//
// After setting the cookie it redirects to the same URL with the token query
// param removed, so the token is not retained in browser history, server logs,
// or the Referer header.
func (s *Server) staticHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" {
			if q := r.URL.Query().Get("token"); tokenMatches(s.token, q) {
				http.SetCookie(w, &http.Cookie{
					Name:     tokenCookieName,
					Value:    q,
					Path:     "/",
					MaxAge:   int(tokenCookieMaxAge.Seconds()),
					HttpOnly: true,
					Secure:   isHTTPS(r),
					SameSite: http.SameSiteLaxMode,
				})
				vals := r.URL.Query()
				vals.Del("token")
				dest := r.URL.Path
				if enc := vals.Encode(); enc != "" {
					dest += "?" + enc
				}
				http.Redirect(w, r, dest, http.StatusSeeOther)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.httpSrv.Addr)
	if err != nil {
		return fmt.Errorf("web server listen: %w", err)
	}
	s.listener = ln
	go func() {
		if err := s.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.log.Error("web server error", "err", err)
		}
	}()
	return nil
}

func (s *Server) Addr() string {
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

func (s *Server) Shutdown(ctx context.Context) error {
	return s.httpSrv.Shutdown(ctx)
}
