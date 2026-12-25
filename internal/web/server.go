package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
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
	bindHosts    []string
	port         int
	listenMu     sync.Mutex
	listeners    []net.Listener // Indexed like bindHosts; nil while unbound.
	token        string
	assets       map[string]*staticAsset
	orchestrator OrchestratorService
	authority    *AuthorityConfig
	bbFrame      bbFrame
	pocketID     *PocketID
	version      string

	boardID         string
	peerCredentials []peerCredential
	transferMu      sync.Mutex
	peers           map[string]*PeerClient
	peerStop        context.Context
	stopPeers       context.CancelFunc

	// browserSessionKey is per server, so a browser credential is not a shared
	// API token or a credential for another daemon. Cookies still span ports.
	browserSessionKey []byte
	trustLoopback     bool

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
	// The tool transport must recognize the same credentials as AuthorityMiddleware
	// even if the caller changes its configuration after startup.
	authority.Operators = slices.Clone(authority.Operators)
	authority.Attempts = slices.Clone(authority.Attempts)
	return func(s *Server) error { s.authority = &authority; return nil }
}

func WithPocketID(auth *PocketID) ServerOption {
	return func(s *Server) error {
		if auth == nil {
			return fmt.Errorf("missing Pocket ID authentication")
		}
		s.pocketID = auth
		return nil
	}
}

func WithListenHosts(hosts []string) ServerOption {
	return func(s *Server) error {
		if len(hosts) == 0 {
			return fmt.Errorf("at least one bind address is required")
		}
		s.bindHosts = slices.Clone(hosts)
		return nil
	}
}

func WithBBOrigin(origin string) ServerOption {
	return func(s *Server) error {
		if err := config.ValidateBBOrigin(origin); err != nil {
			return err
		}
		s.bbFrame = bbFrame{origin: bbFrameOrigin(origin), tokenRequired: s.token != ""}
		return nil
	}
}

// WithTrustLoopback admits direct loopback requests without the token.
func WithTrustLoopback(trust bool) ServerOption {
	return func(s *Server) error { s.trustLoopback = trust; return nil }
}

func New(svc TicketService, broker *SSEBroker, host string, port int, token string, allowedHosts []string, _ string, log *slog.Logger, options ...ServerOption) (*Server, error) {
	assets, err := loadAssets()
	if err != nil {
		return nil, err
	}
	s := &Server{
		svc:       svc,
		broker:    broker,
		log:       log,
		token:     token,
		assets:    assets,
		bindHosts: []string{host},
		port:      port,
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
	if s.bbFrame.origin != "" && s.authority != nil {
		return nil, fmt.Errorf("web.bb_origin cannot be used with operator authority")
	}
	if s.pocketID != nil && (s.authority != nil || s.bbFrame.origin != "") {
		return nil, fmt.Errorf("cannot use Pocket ID with restricted authority or bb embedding")
	}
	if s.trustLoopback && (s.authority != nil || s.pocketID != nil) {
		return nil, fmt.Errorf("web.trust_loopback cannot be used with Pocket ID or operator authority")
	}
	if s.token != "" && s.authority == nil && s.pocketID == nil {
		s.browserSessionKey = make([]byte, 32)
		_, _ = rand.Read(s.browserSessionKey)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /api/artifact-viewer", serveArtifactViewer)
	mux.HandleFunc("GET /api/objectives", s.handleObjectives)
	mux.HandleFunc("GET /api/objectives/{id}", s.handleObjective)
	mux.HandleFunc("POST /api/objectives", s.handleObjectiveControl)
	mux.HandleFunc("POST /api/objectives/{id}/controls", s.handleObjectiveControl)
	s.registerSecondaryRoutes(mux)
	s.peerStop, s.stopPeers = context.WithCancel(context.Background())
	mux.HandleFunc("GET /api/servers/{source}/tickets", s.handleRemoteCards)
	s.registerPeerOperations(mux, false)
	s.registerPeerPluginRoutes(mux, false)
	s.registerAutomationRoutes(mux)
	s.registerBotRoutes(mux)
	mux.HandleFunc("POST /api/transfers/{action}", s.handleTransfer)
	mux.HandleFunc("POST /api/bootstrap", s.handleBootstrap)
	mux.HandleFunc("POST /api/board/query", s.handleBoardQuery)
	mux.HandleFunc("GET /api/board/activity", s.handleBoardActivity)
	mux.HandleFunc("POST /api/archive/query", s.handleArchiveQuery)
	mux.HandleFunc("GET /api/archive/count", s.handleArchiveCount)
	mux.HandleFunc("POST /api/tickets/lookup", s.handleTicketLookup)
	mux.HandleFunc("GET /api/ticket/{id}", s.handleGetTicket)
	mux.HandleFunc("GET /api/tickets", s.handleListTickets)
	mux.HandleFunc("POST /api/tickets", s.handleCreateTicket)
	mux.HandleFunc("POST /api/templates/preview", s.handleTemplatePreview)
	mux.HandleFunc("POST /api/templates/create", s.handleTemplateCreate)
	// Field-aware operations are direct only. Never register these on the peer mux.
	s.registerTicketFields(mux)
	mux.HandleFunc("POST /api/tickets/with-fields", s.handleCreateTicket)
	mux.HandleFunc("POST /api/templates/preview/with-fields", s.handleTemplatePreview)
	mux.HandleFunc("POST /api/templates/create/with-fields", s.handleTemplateCreate)
	mux.HandleFunc("POST "+attachmentUploadPath, s.handleStageAttachment)
	mux.HandleFunc("GET /api/tickets/{id}/files/{attachment}", s.handleTicketAttachment)
	mux.HandleFunc("GET /api/tickets/{id}/runs/{invocation}/files/{capture}", s.handleTicketCapture)
	mux.HandleFunc("POST /api/follow-ups/preview", s.handleFollowUpPreview)
	mux.HandleFunc("POST /api/follow-ups/start", s.handleFollowUpStart)
	mux.HandleFunc("POST /api/tickets/{id}/actions/{action}/stop", s.handleStopTicketAction)
	mux.HandleFunc("POST /api/tickets/{id}/actions/{action}/release", s.handleReleaseTicketAction)
	mux.HandleFunc("GET /api/tickets/{id}/actions/{action}/log", s.handleTicketActionLog)
	mux.HandleFunc("GET /api/stats", s.handleGetStats)
	mux.HandleFunc("GET /api/today", s.handleToday)
	mux.HandleFunc("POST /api/today/briefing", s.handleToday)
	s.registerPluginRoutes(mux)
	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/pr-lookup", s.handlePRLookup)
	mux.HandleFunc("GET /api/branch-lookup", s.handleBranchLookup)
	mux.HandleFunc("GET /api/whats-new", s.handleWhatsNew)
	mux.HandleFunc("GET /api/config/raw", s.handleGetRawConfig)
	mux.HandleFunc("PUT /api/config/raw", s.handlePutRawConfig)
	mux.HandleFunc("PUT /api/config/theme", s.handlePutThemePreference)
	mux.HandleFunc("GET /api/tickets/{id}", s.handleGetTicket)
	mux.HandleFunc("GET /api/tickets/{id}/cost", s.handleGetTicketCost)
	mux.HandleFunc("DELETE /api/tickets/{id}", s.handleDeleteTicket)
	mux.HandleFunc("POST /api/tickets/{id}/pause", s.handlePause)
	mux.HandleFunc("POST /api/tickets/{id}/retry", s.handleRetry)
	mux.HandleFunc("POST /api/tickets/{id}/workflow-restart", s.handleWorkflowRestart)
	mux.HandleFunc("GET /api/tickets/{id}/workflow-restart-preview", s.handleWorkflowRestartPreview)
	mux.HandleFunc("POST /api/tickets/{id}/workflow-restart-from", s.handleWorkflowRestartFrom)
	mux.HandleFunc("POST /api/tickets/{id}/workflow-release", s.handleWorkflowRelease)
	mux.HandleFunc("POST /api/workflow-events/deployment", s.handleDeploymentRelease)
	mux.HandleFunc("POST /api/tickets/{id}/run", s.handleRun)
	mux.HandleFunc("POST /api/tickets/{id}/supervisor/reply", s.handleSupervisorReply)
	mux.HandleFunc("POST /api/tickets/{id}/supervisor/publication", s.handleSupervisorPublication)
	mux.HandleFunc("POST /api/tickets/{id}/skip", s.handleSkip)
	mux.HandleFunc("POST /api/tickets/{id}/set-stage", s.handleSetStage)
	mux.HandleFunc("POST /api/tickets/{id}/schedule", s.handleSchedule)
	mux.HandleFunc("POST /api/tickets/{id}/move", s.handleMove)
	mux.HandleFunc("GET /api/tickets/{id}/review-outcome", s.handleBoardReviewOutcome)
	mux.HandleFunc("POST /api/tickets/{id}/review-complete", s.handleReviewComplete)
	// This pattern is more specific than GET /api/tickets/{id}, so the mux
	// prefers it: a ticket whose id is literally "archived" is unreachable by
	// that path. Every other route reaches it.
	mux.HandleFunc("GET /api/tickets/archived", s.handleListArchived)
	mux.HandleFunc("POST /api/tickets/archive", s.handleArchiveTickets)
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
	mux.HandleFunc("POST /api/tickets/{id}/unparent-if", s.handleClearParentIf)
	mux.HandleFunc("PUT /api/tickets/{id}/children", s.handleSetChildOrder)
	mux.HandleFunc("PUT /api/tickets/{id}", s.handleUpdateTicket)
	mux.HandleFunc("PUT /api/tickets/{id}/edit", s.handleEditTicket)
	mux.HandleFunc("PUT /api/tickets/{id}/body", s.handleReplaceTicketBody)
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
	mux.HandleFunc("GET /api/assistant/threads/{id}", ordinaryAssistantThread(s.handleGetAssistantThread))
	mux.HandleFunc("DELETE /api/assistant/threads/{id}", ordinaryAssistantThread(s.handleDeleteAssistantThread))
	mux.HandleFunc("GET /api/assistant/threads/{id}/activity", ordinaryAssistantThread(s.handleAssistantActivity))
	mux.HandleFunc("PATCH /api/assistant/threads/{id}/read", ordinaryAssistantThread(s.handleChatRead))
	mux.HandleFunc("GET /api/assistant/threads/{id}/stream", ordinaryAssistantThread(s.handleAssistantStream))
	mux.HandleFunc("POST /api/assistant/threads/{id}/messages", ordinaryAssistantThread(s.handleAssistantMessage))
	mux.HandleFunc("POST /api/assistant/threads/{id}/stop", ordinaryAssistantThread(s.handleAssistantStop))
	// The approval route uses the web authentication policy, not the per-turn
	// nonce that identifies a gate question.
	mux.HandleFunc("POST /api/assistant/gate/ask", s.handleAssistantGateAsk)
	mux.HandleFunc("POST /api/assistant/gate/{gid}", s.handleAssistantGate)
	mux.HandleFunc("GET /api/events", s.handleSSE)
	mux.HandleFunc("GET /ws/terminal/{id}", s.handleTerminalWS)
	mux.HandleFunc("GET "+bbFramePath, s.serveBBFrame)
	mux.Handle("GET /", s.staticHandler(http.HandlerFunc(s.serveAsset)))
	if s.pocketID != nil {
		s.pocketID.register(mux, s.log)
	}

	routes := gzipMiddleware(mux)
	var authenticated http.Handler
	if s.pocketID != nil {
		authenticated = s.pocketID.protect(s.token, routes)
	} else {
		authenticated, err = AuthorityMiddleware(s.token, s.authority, routes)
		if err != nil {
			return nil, err
		}
		if s.browserSessionKey != nil {
			authenticated = s.browserAuth(authenticated, routes)
		}
		if s.trustLoopback && s.token != "" {
			authenticated = s.loopbackAccess(authenticated, routes)
		}
	}
	resolved := resolveAllowedHosts(s.bindHosts, allowedHosts)
	s.wsPatterns = wsOriginPatterns(resolved)
	transports := s.peerTransport(s.botTransport(s.supervisorTransport(authenticated)))
	transports = s.pluginToolTransport(s.pluginWebhookTransport(transports))
	s.httpSrv = &http.Server{
		Handler:           securityMiddleware(resolved, s.bbFrame, transports),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s, nil
}

// browserAuth honors sign-in cookies without turning them into Bearer headers
// or changing the existing explicit client authentication paths.
func (s *Server) browserAuth(sharedAuth, routes http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requiresAuth(r.URL.Path) && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			// A frame can send its partitioned cookie next to a first-party one.
			for _, c := range r.CookiesNamed(tokenCookieName) {
				if s.validBrowserSession(c.Value, time.Now()) {
					routes.ServeHTTP(w, r)
					return
				}
			}
		}
		sharedAuth.ServeHTTP(w, r)
	})
}

// The signed expiry avoids retaining one server entry per sign-in. A session
// remains replayable on the issuing server until expiry or server restart.
const browserSessionPayloadSize = 8 + 16 // expiry and random session ID

func (s *Server) browserSession(now time.Time) string {
	payload := make([]byte, browserSessionPayloadSize, browserSessionPayloadSize+sha256.Size)
	binary.BigEndian.PutUint64(payload, uint64(now.Add(tokenCookieMaxAge).Unix()))
	_, _ = rand.Read(payload[8:])
	return base64.RawURLEncoding.EncodeToString(append(payload, s.sessionMAC(payload)...))
}

func (s *Server) validBrowserSession(value string, now time.Time) bool {
	if len(value) != base64.RawURLEncoding.EncodedLen(browserSessionPayloadSize+sha256.Size) {
		return false
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(data) != browserSessionPayloadSize+sha256.Size {
		return false
	}
	payload, mac := data[:browserSessionPayloadSize], data[browserSessionPayloadSize:]
	return hmac.Equal(mac, s.sessionMAC(payload)) && now.Unix() < int64(binary.BigEndian.Uint64(payload))
}

func (s *Server) sessionMAC(payload []byte) []byte {
	mac := hmac.New(sha256.New, s.browserSessionKey)
	mac.Write(payload)
	return mac.Sum(nil)
}

func (s *Server) staticHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.signIn(w, r, false) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// signIn trades a ?token= query for a browser session cookie and redirects to
// the same URL without the token. It reports whether it answered the request.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request, framed bool) bool {
	vals := r.URL.Query()
	if s.browserSessionKey == nil || !tokenMatches(s.token, vals.Get("token")) {
		return false
	}
	cookie := &http.Cookie{
		Name:     tokenCookieName,
		Value:    s.browserSession(time.Now()),
		Path:     "/",
		MaxAge:   int(tokenCookieMaxAge.Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	}
	// A cross-site frame, such as bb Desktop framing a remote daemon, neither
	// stores nor sends a Lax cookie. Partitioned keys it to the framing site.
	if framed && cookie.Secure {
		cookie.SameSite = http.SameSiteNoneMode
		cookie.Partitioned = true
	}
	http.SetCookie(w, cookie)
	vals.Del("token")
	// Use the encoded path so path data cannot become delimiters.
	dest := r.URL.EscapedPath()
	if !strings.HasPrefix(dest, "/") || strings.HasPrefix(dest, "//") || strings.ContainsRune(dest, '\\') {
		dest = "/"
	}
	if enc := vals.Encode(); enc != "" {
		dest += "?" + enc
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, dest, http.StatusSeeOther)
	return true
}

// Start binds and serves every configured address that is not bound yet. The
// error joins the addresses that failed; call Start again to retry only those.
func (s *Server) Start() error {
	return s.StartContext(context.Background())
}

// StartContext is Start with a context that ends a hostname lookup in progress.
// Canceling it does not close bound addresses.
func (s *Server) StartContext(ctx context.Context) error {
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	if s.listeners == nil {
		s.listeners = make([]net.Listener, len(s.bindHosts))
	}
	port := s.port
	if port == 0 {
		// All addresses share one port, including those bound by a later call.
		for _, ln := range s.listeners {
			if ln != nil {
				port = ln.Addr().(*net.TCPAddr).Port
				break
			}
		}
	}
	var errs []error
	for i, host := range s.bindHosts {
		if s.listeners[i] != nil {
			continue
		}
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(UnbracketHost(host), strconv.Itoa(port)))
		if err != nil {
			errs = append(errs, fmt.Errorf("web server listen: %w", err))
			continue
		}
		s.listeners[i] = ln
		port = ln.Addr().(*net.TCPAddr).Port
		go func() {
			if err := s.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
				s.log.Error("web server error", "addr", ln.Addr(), "err", err)
			}
		}()
	}
	return errors.Join(errs...)
}

// Addr prefers a bound loopback address, then the first bound one. It returns
// "" while nothing is bound.
func (s *Server) Addr() string {
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	first := ""
	for _, ln := range s.listeners {
		if ln == nil {
			continue
		}
		addr := ln.Addr().(*net.TCPAddr)
		if addr.IP.IsLoopback() {
			return addr.String()
		}
		if first == "" {
			first = addr.String()
		}
	}
	return first
}

// Addrs returns the bound addresses in configured order.
func (s *Server) Addrs() []string {
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	addrs := make([]string, 0, len(s.listeners))
	for _, ln := range s.listeners {
		if ln != nil {
			addrs = append(addrs, ln.Addr().String())
		}
	}
	return addrs
}

func (s *Server) Shutdown(ctx context.Context) error {
	if s.stopPeers != nil {
		s.stopPeers()
	}
	err := s.httpSrv.Shutdown(ctx)
	// Serve may not have registered every listener when shutdown begins.
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	for _, ln := range s.listeners {
		if ln != nil {
			_ = ln.Close()
		}
	}
	return err
}
