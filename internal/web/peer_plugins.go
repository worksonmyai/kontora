package web

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const peerFeaturesHeader = "X-Kontora-View-Features"

type pluginPeerKey struct{}

// The server authenticates the owner and client. The daemon must verify the requested board before reading a receipt.
type PluginPeerIdentity struct {
	Owner, Client, Board string
}

// PluginPeer identifies the caller only for peer commands and receipt lookups.
func PluginPeer(ctx context.Context) PluginPeerIdentity {
	peer, _ := ctx.Value(pluginPeerKey{}).(PluginPeerIdentity)
	return peer
}

func (s *Server) registerPeerPluginRoutes(mux *http.ServeMux, receiving bool) {
	prefix := "/api/servers/{source}/plugins/"
	if receiving {
		prefix = peerPrefix + "plugins/"
	}
	register := func(method, op string, command bool) {
		mux.HandleFunc(method+" "+prefix+op, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			var p *PeerClient
			if receiving {
				access := peerIdentity(r.Context()).PluginAccess
				if access != "commands" && (command || access != "views") {
					writeJSONError(w, http.StatusForbidden, "plugin access denied")
					return
				}
			} else {
				if command && refuseTokenless(w, r) {
					return
				}
				p = s.livePeer(w, r.PathValue("source"))
				if p == nil {
					return
				}
			}
			if command {
				s.peerPluginCommand(w, r, p)
				return
			}
			s.peerPluginOperation(w, r, p, op)
		})
	}
	register("GET", "catalog", false)
	register("POST", "view", false)
	register("GET", "events", false)
	register("POST", "run", true)
	register("GET", "requests/{id}", true)
}

func (s *Server) peerPluginCommand(w http.ResponseWriter, r *http.Request, p *PeerClient) {
	var req pluginwire.CommandRequest
	id := r.PathValue("id")
	var board string
	switch r.Method {
	case http.MethodPost:
		if p == nil && r.URL.RawQuery != "" {
			writeJSONError(w, 400, "unexpected plugin command query")
			return
		}
		var ok bool
		req, ok = decodePluginCommand(w, r)
		if !ok {
			return
		}
		if req.Ticket == "" {
			writeJSONError(w, 403, "expected ticket command")
			return
		}
		if p != nil {
			p.forwardPlugin(w, r, "run", req, &pluginwire.CommandResponse{})
			return
		}
		board = req.Board
	case http.MethodGet:
		query, err := url.ParseQuery(r.URL.RawQuery)
		if p != nil && len(query["token"]) == 1 {
			query.Del("token")
		}
		board = query.Get("board")
		if err != nil || len(query) != 1 || len(query["board"]) != 1 || !validPluginIdentity(board) ||
			!ValidPluginRequestID(id) || r.ContentLength != 0 {
			writeJSONError(w, 400, "expected a plugin board and request ID")
			return
		}
		if p != nil {
			p.forwardPlugin(w, r, "requests/"+id+"?board="+url.QueryEscape(board), nil, &pluginwire.CommandResponse{})
			return
		}
	default:
		writeJSONError(w, 405, "expected GET for a plugin receipt")
		return
	}
	svc, ok := s.svc.(InteractivePluginService)
	if !ok {
		writeJSONError(w, 503, "plugin service unavailable")
		return
	}
	// The plugin may have been removed since the owner recorded this request.
	peer := PluginPeerIdentity{Owner: s.boardID, Client: peerIdentity(r.Context()).Name, Board: board}
	ctx := context.WithValue(r.Context(), pluginPeerKey{}, peer)
	if r.Method == http.MethodGet {
		result, err := svc.PluginRequest(ctx, id)
		writePluginResponse(w, result, err)
		return
	}
	result, err := svc.RunPlugin(ctx, req)
	writePluginResponse(w, result, err)
}

func (s *Server) peerPluginOperation(w http.ResponseWriter, r *http.Request, p *PeerClient, op string) {
	ticket, ok := pluginQuery(r, op == "catalog")
	if !ok {
		writeJSONError(w, 400, "invalid plugin query")
		return
	}
	if op == "events" {
		s.peerPluginEvents(w, r, p)
		return
	}
	var view pluginwire.ViewRequest
	if op == "view" {
		view, ok = decodePluginView(w, r)
		if !ok {
			return
		}
		if len(view.Tickets) == 0 {
			writeJSONError(w, 403, "expected ticket view")
			return
		}
	}
	if p != nil {
		if op == "view" {
			p.forwardPlugin(w, r, op, view, &pluginwire.ViewResponse{})
			return
		}
		if ticket != "" {
			op += "?ticket=" + url.QueryEscape(ticket)
		}
		p.forwardPlugin(w, r, op, nil, &pluginwire.PeerCatalog{})
		return
	}
	svc, ok := s.svc.(InteractivePluginService)
	if !ok {
		writeJSONError(w, 503, "plugin service unavailable")
		return
	}
	local, err := svc.PluginCatalog(r.Context(), ticket)
	if err != nil {
		writePluginResponse(w, nil, err)
		return
	}
	commands := peerIdentity(r.Context()).PluginAccess == "commands"
	features := pluginwire.PeerViewFeatures().Negotiate(r.Header.Get(peerFeaturesHeader), commands)
	catalog := pluginwire.NewPeerCatalog(local, commands, features)
	if op == "catalog" {
		writeJSON(w, 200, catalog)
		return
	}
	if view.Board != catalog.Board || view.Revision != catalog.Revision {
		writeJSONError(w, 409, "plugin catalog changed")
		return
	}
	desc, ok := catalog.View(view.View)
	if !ok {
		writeJSONError(w, 403, "expected ticket view")
		return
	}
	model, err := svc.PluginView(r.Context(), view)
	if err != nil {
		writePluginResponse(w, nil, err)
		return
	}
	filtered, err := catalog.FilterView(desc, model)
	if err != nil {
		writeJSONError(w, 422, "unsupported plugin view")
		return
	}
	writeJSON(w, 200, filtered)
}

func (p *PeerClient) forwardPlugin(w http.ResponseWriter, r *http.Request, op string, body, result any) {
	client, timeout := &p.client, 30*time.Second
	id := r.PathValue("id")
	command, run := body.(pluginwire.CommandRequest)
	if run {
		client, timeout = &p.operationClient, 75*time.Second
		id = command.RequestID
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	var data []byte
	if body != nil {
		var err error
		data, err = jsonv2.Marshal(body, json.OmitEmptyWithLegacySemantics(true))
		if err != nil {
			writeJSONError(w, 400, "invalid plugin request")
			return
		}
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, p.base+"plugins/"+op, bytes.NewReader(data))
	if err != nil {
		writeJSONError(w, 400, "invalid plugin destination")
		return
	}
	if id == "" {
		req.Header.Set(peerFeaturesHeader, strings.Join(slices.Sorted(maps.Keys(pluginwire.PeerViewFeatures())), ","))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// A subscription established during this read cannot cover earlier changes.
	connected := p.pluginsConnected.Load()
	if run {
		if !connected {
			writeJSONError(w, 503, p.board+": plugin updates disconnected")
			return
		}
		req.GetBody = nil
	}
	resp, err := p.doWith(client, req)
	if err != nil {
		writeJSONError(w, 502, p.board+": "+err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		status := resp.StatusCode
		// The browser discards the saved request ID on a definite rejection.
		if status < 400 || status >= 500 || run && !peerCommandRejected(resp.Body) {
			status = 502
		}
		writeJSONError(w, status, p.board+": plugin request failed")
		return
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if err != nil || len(data) > 4<<20 || !decodePeerPluginReply(data, result, id) {
		writeJSONError(w, 502, p.board+": incompatible plugin response")
		return
	}
	if catalog, ok := result.(*pluginwire.PeerCatalog); ok {
		catalog.Connected = connected
	}
	writeJSON(w, 200, result)
}

func peerCommandRejected(body io.Reader) bool {
	var failure struct {
		Error string `json:"error"`
	}
	data, err := io.ReadAll(io.LimitReader(body, 64<<10+1))
	return err == nil && len(data) <= 64<<10 && jsonv2.Unmarshal(data, &failure, jsonv2.RejectUnknownMembers(true)) == nil && failure.Error != ""
}

func decodePeerPluginReply(data []byte, result any, id string) bool {
	reply, ok := result.(*pluginwire.CommandResponse)
	if !ok {
		return json.Unmarshal(data, result) == nil && validPeerPluginReply(result)
	}
	err := jsonv2.Unmarshal(data, reply, jsonv2.RejectUnknownMembers(true), json.FormatDurationAsNano(true), rejectJSONNull)
	if err != nil || reply.RequestID != id {
		return false
	}
	switch reply.Status {
	case "complete":
		return reply.Error == nil && (len(reply.Result) == 0 || reply.Result.Kind() == '{' && pluginwire.ValidateDisplayJSON(reply.Result) == nil)
	case "failed", "uncertain":
		failure := reply.Error
		return len(reply.Result) == 0 && failure != nil && failure.Code != "" && failure.Message != "" &&
			(reply.Status == "uncertain") == (failure.Code == "uncertain") && pluginwire.ValidateDisplayJSON(data) == nil
	}
	return false
}

func validPeerPluginReply(result any) bool {
	switch v := result.(type) {
	case *pluginwire.PeerCatalog:
		return v.Protocol == pluginwire.PeerPluginProtocol && validPluginIdentity(v.Board) && validPluginIdentity(v.Revision) && v.Views != nil && v.Commands != nil && slices.Contains(v.Operations, "catalog") && slices.Contains(v.Operations, "view") && slices.Contains(v.Operations, "events")
	case *pluginwire.ViewResponse:
		return v.Components != nil
	}
	return false
}

func (s *Server) peerPluginEvents(w http.ResponseWriter, r *http.Request, p *PeerClient) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONError(w, http.StatusMethodNotAllowed, "expected GET for plugin events")
		return
	}
	controller := http.NewResponseController(w)
	send := func(frame string) bool {
		// A stalled subscriber must not hold the subscription open after shutdown.
		if err := controller.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Accel-Buffering", "no")
		_, err := io.WriteString(w, frame+"\n\n")
		return err == nil && controller.Flush() == nil
	}
	sendChange := func(change *pluginwire.PluginChange) bool {
		if change == nil {
			return send(": alive")
		}
		data, _ := json.Marshal(change)
		return send("data: " + string(data))
	}
	if p != nil {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(s.peerStop, cancel)
		defer stop()
		stream, err := p.openPluginStream(ctx)
		if err != nil {
			writeJSONError(w, 502, p.board+": plugin stream unavailable")
			return
		}
		defer stream.Close()
		scanPluginEvents(stream, cancel, sendChange)
		return
	}
	events, stop := s.broker.subscribePlugins()
	defer stop()
	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	if !send(": ready") {
		return
	}
	for {
		select {
		case <-s.peerStop.Done():
			return
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if !send(": alive") {
				return
			}
		case batch := <-events:
			for _, change := range batch {
				if !sendChange(&change) {
					return
				}
			}
		}
	}
}
