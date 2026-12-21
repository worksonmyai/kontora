package web

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type InteractivePluginService interface {
	PluginCatalog(context.Context, string) (pluginwire.PluginCatalog, error)
	RunPlugin(context.Context, pluginwire.CommandRequest) (pluginwire.CommandResponse, error)
	PluginRequest(context.Context, string) (pluginwire.CommandResponse, error)
	PluginView(context.Context, pluginwire.ViewRequest) (pluginwire.ViewResponse, error)
}

type PluginFieldCatalogService interface {
	TicketFieldCatalog(revision string) (pluginwire.TicketFieldCatalog, error)
}

type PluginJobService interface {
	PluginJobs(context.Context) ([]pluginwire.JobStatus, error)
	PluginJob(context.Context, string) (pluginwire.JobStatus, error)
	CancelPluginJob(context.Context, string) (pluginwire.JobStatus, error)
}

type PluginDiagnosticService interface {
	PluginDiagnostics(context.Context) (pluginwire.Diagnostics, error)
}

type PluginHistoryService interface {
	PluginHistory(context.Context, pluginwire.HistoryQuery) (pluginwire.History, error)
	PluginTrace(context.Context, string) (pluginwire.Trace, error)
}

type PluginDeliveryService interface {
	PluginDeliveries(context.Context) ([]pluginwire.DeliveryStatus, error)
	RedeliverPlugin(ctx context.Context, subscription, eventID string) error
	ResolvePluginDelivery(ctx context.Context, subscription, eventID, identity string) error
}

func (s *Server) registerPluginRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/plugins", s.handleListPlugins)
	mux.HandleFunc("POST /api/plugins/{name}/reload", s.handleReloadPlugin)

	mux.HandleFunc("GET /api/plugins/catalog", pluginHandler(s, false, handlePluginCatalog))
	mux.HandleFunc("POST /api/plugins/view", pluginHandler(s, false, handlePluginView))
	mux.HandleFunc("POST /api/plugins/run", pluginHandler(s, true, handleRunPlugin))
	mux.HandleFunc("GET /api/plugins/requests/{id}", pluginHandler(s, true, handlePluginRequest))
	mux.HandleFunc("GET /api/plugins/jobs", pluginHandler(s, true, handlePluginJobs))
	mux.HandleFunc("GET /api/plugins/jobs/{id}", pluginHandler(s, true, handlePluginJob))
	mux.HandleFunc("POST /api/plugins/jobs/{id}/cancel", pluginHandler(s, true, handlePluginJob))
	mux.HandleFunc("GET /api/plugins/diagnostics", pluginHandler(s, true, handlePluginDiagnostics))
	mux.HandleFunc("GET /api/plugins/history", pluginHandler(s, true, handlePluginHistory))
	mux.HandleFunc("GET /api/plugins/traces/{trace_id}", pluginHandler(s, true, handlePluginTrace))
	mux.HandleFunc("GET /api/plugins/deliveries", pluginHandler(s, true, handlePluginDeliveries))
	mux.HandleFunc("POST /api/plugins/redeliver", pluginHandler(s, true, handleRedeliverPlugin))
	mux.HandleFunc("POST /api/plugins/resolve-delivery", pluginHandler(s, true, handleResolvePluginDelivery))
}

func pluginHandler[T any](s *Server, requireAuth bool, handle func(http.ResponseWriter, *http.Request, T)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// The outer middleware checks credentials in every mode except open access.
		if requireAuth && s.token == "" && s.pocketID == nil && s.authority == nil {
			writeJSONError(w, http.StatusUnauthorized, "this plugin operation requires authentication")
			return
		}
		if requireAuth && refuseTokenless(w, r) {
			return
		}
		svc, ok := s.svc.(T)
		if !ok {
			writeJSONError(w, http.StatusServiceUnavailable, "plugin service unavailable")
			return
		}
		handle(w, r, svc)
	}
}

func pluginQuery(r *http.Request, allowTicket bool) (string, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["token"]) > 1 || r.Method != http.MethodPost && r.ContentLength != 0 {
		return "", false
	}
	q.Del("token")
	if len(q) == 0 {
		return "", true
	}
	id := q.Get("ticket")
	return id, allowTicket && len(q) == 1 && len(q["ticket"]) == 1 && validPluginTicket(id)
}

type pluginFeaturesKey struct{}

func PluginFeatures(ctx context.Context) []string {
	features, _ := ctx.Value(pluginFeaturesKey{}).([]string)
	return features
}

func handlePluginCatalog(w http.ResponseWriter, r *http.Request, svc InteractivePluginService) {
	ticket, ok := pluginQuery(r, true)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "expected at most one primary ticket ID")
		return
	}
	features := strings.Split(r.Header.Get("X-Kontora-Plugin-Features"), ",")
	catalog, err := svc.PluginCatalog(context.WithValue(r.Context(), pluginFeaturesKey{}, features), ticket)
	// Only the primary operator endpoint negotiates field schemas. Peer
	// catalogs and clients that did not opt in retain the original shape.
	if fields, ok := svc.(PluginFieldCatalogService); err == nil && ok && slices.Contains(features, "ticket_fields") {
		schemas, err := fields.TicketFieldCatalog(catalog.Revision)
		writePluginResponse(w, struct {
			pluginwire.PluginCatalog
			TicketFields        pluginwire.TicketFieldCatalog `json:"ticket_fields"`
			TicketFieldRevision string                        `json:"ticket_field_revision"`
		}{catalog, schemas, schemas.Revision()}, err)
		return
	}
	writePluginResponse(w, catalog, err)
}

func handlePluginRequest(w http.ResponseWriter, r *http.Request, svc InteractivePluginService) {
	id := r.PathValue("id")
	if _, ok := pluginQuery(r, false); !ok || !ValidPluginRequestID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid plugin request ID")
		return
	}
	result, err := svc.PluginRequest(r.Context(), id)
	writePluginResponse(w, result, err)
}

func handlePluginJobs(w http.ResponseWriter, r *http.Request, svc PluginJobService) {
	if _, ok := pluginQuery(r, false); !ok {
		writeJSONError(w, http.StatusBadRequest, "unexpected plugin jobs parameters")
		return
	}
	rows, err := svc.PluginJobs(r.Context())
	if rows == nil {
		rows = []pluginwire.JobStatus{}
	}
	writePluginResponse(w, rows, err)
}

func handlePluginJob(w http.ResponseWriter, r *http.Request, svc PluginJobService) {
	id := r.PathValue("id")
	if _, ok := pluginQuery(r, false); !ok || !ValidPluginRequestID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid plugin job request")
		return
	}
	if r.Method == http.MethodPost {
		if r.ContentLength != 0 && !decodePluginRequest(w, r, &struct{}{}) {
			return
		}
		result, err := svc.CancelPluginJob(r.Context(), id)
		writePluginResponse(w, result, err)
		return
	}
	result, err := svc.PluginJob(r.Context(), id)
	writePluginResponse(w, result, err)
}

func handlePluginDiagnostics(w http.ResponseWriter, r *http.Request, svc PluginDiagnosticService) {
	if _, ok := pluginQuery(r, false); !ok {
		writeJSONError(w, http.StatusBadRequest, "unexpected plugin diagnostics parameters")
		return
	}
	result, err := svc.PluginDiagnostics(r.Context())
	writePluginResponse(w, result, err)
}

var pluginTraceID = regexp.MustCompile(`^[A-Z2-7]{26,128}$`)

func ValidPluginTraceID(id string) bool { return pluginTraceID.MatchString(id) }

func ValidPluginName(name string) bool {
	return validPluginIdentity(name) && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

func pluginHistoryQuery(r *http.Request) (pluginwire.HistoryQuery, bool) {
	var q pluginwire.HistoryQuery
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || r.ContentLength != 0 {
		return q, false
	}
	for key, list := range values {
		if len(list) != 1 {
			return q, false
		}
		value := list[0]
		switch key {
		case "token":
			continue
		case "plugin":
			if !ValidPluginName(value) {
				return q, false
			}
			q.Plugin = value
		case "ticket":
			if !validPluginTicket(value) {
				return q, false
			}
			q.TicketID = value
		case "failures":
			if value != "true" && value != "false" {
				return q, false
			}
			q.Failures = value == "true"
		case "limit":
			limit, err := strconv.ParseUint(value, 10, 8)
			if err != nil || limit < 1 || limit > 100 {
				return q, false
			}
			q.Limit = int(limit)
		case "cursor":
			if !ValidPluginTraceID(value) {
				return q, false
			}
			q.Cursor = value
		default:
			return q, false
		}
	}
	return q, true
}

func handlePluginHistory(w http.ResponseWriter, r *http.Request, svc PluginHistoryService) {
	q, ok := pluginHistoryQuery(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid plugin history filters")
		return
	}
	result, err := svc.PluginHistory(r.Context(), q)
	writePluginResponse(w, result, err)
}

func handlePluginTrace(w http.ResponseWriter, r *http.Request, svc PluginHistoryService) {
	id := r.PathValue("trace_id")
	if _, ok := pluginQuery(r, false); !ok || !ValidPluginTraceID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid plugin trace request")
		return
	}
	result, err := svc.PluginTrace(r.Context(), id)
	writePluginResponse(w, result, err)
}

func handlePluginDeliveries(w http.ResponseWriter, r *http.Request, svc PluginDeliveryService) {
	if _, ok := pluginQuery(r, false); !ok {
		writeJSONError(w, http.StatusBadRequest, "unexpected plugin deliveries parameters")
		return
	}
	rows, err := svc.PluginDeliveries(r.Context())
	if rows == nil {
		rows = []pluginwire.DeliveryStatus{}
	}
	writePluginResponse(w, rows, err)
}

type PluginRedeliveryRequest struct {
	Subscription string `json:"subscription"`
	EventID      string `json:"event_id"`
}

func (req PluginRedeliveryRequest) Validate() error {
	if !validQualifiedPluginID(req.Subscription) || !ValidPluginRequestID(req.EventID) {
		return errors.New("expected PLUGIN/SUBSCRIPTION and a valid event_id")
	}
	return nil
}

type PluginResolutionRequest struct {
	Subscription string `json:"subscription"`
	EventID      string `json:"event_id"`
	Identity     string `json:"identity"`
	Confirmed    bool   `json:"confirmed"`
}

func (req PluginResolutionRequest) Validate() error {
	target := PluginRedeliveryRequest{Subscription: req.Subscription, EventID: req.EventID}
	if err := target.Validate(); err != nil {
		return err
	}
	if !ValidPluginRequestID(req.Identity) {
		return errors.New("expected the stored subscription identity from plugin deliveries")
	}
	if !req.Confirmed {
		return errors.New("confirmed must be true to resolve a quarantined delivery without replay")
	}
	return nil
}

func handleRedeliverPlugin(w http.ResponseWriter, r *http.Request, svc PluginDeliveryService) {
	var req PluginRedeliveryRequest
	if !decodeDeliveryRequest(w, r, &req) {
		return
	}
	// The daemon checks exhaustion and subscription identity atomically with requeueing.
	writeDeliveryResult(w, svc.RedeliverPlugin(r.Context(), req.Subscription, req.EventID))
}

func handleResolvePluginDelivery(w http.ResponseWriter, r *http.Request, svc PluginDeliveryService) {
	var req PluginResolutionRequest
	if !decodeDeliveryRequest(w, r, &req) {
		return
	}
	writeDeliveryResult(w, svc.ResolvePluginDelivery(r.Context(), req.Subscription, req.EventID, req.Identity))
}

func decodeDeliveryRequest(w http.ResponseWriter, r *http.Request, req interface{ Validate() error }) bool {
	if !decodePluginRequest(w, r, req) {
		return false
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return true
}

func writeDeliveryResult(w http.ResponseWriter, err error) {
	if err != nil {
		writePluginResponse(w, nil, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleRunPlugin(w http.ResponseWriter, r *http.Request, svc InteractivePluginService) {
	req, ok := decodePluginCommand(w, r)
	if !ok {
		return
	}
	result, err := svc.RunPlugin(r.Context(), req)
	writePluginResponse(w, result, err)
}

func decodePluginCommand(w http.ResponseWriter, r *http.Request) (pluginwire.CommandRequest, bool) {
	var req pluginwire.CommandRequest
	if !decodePluginRequest(w, r, &req) || !checkPluginTarget(w, req.Board, req.Revision, req.Source, req.Command) {
		return req, false
	}
	if !ValidPluginRequestID(req.RequestID) {
		writeJSONError(w, http.StatusBadRequest, "invalid plugin request ID")
		return req, false
	}
	if (req.Ticket != "" || req.TargetRevision != "") && (!validPluginTicket(req.Ticket) || !validPluginIdentity(req.TargetRevision)) {
		writeJSONError(w, http.StatusBadRequest, "ticket and target_revision must be supplied together")
		return req, false
	}
	if i := req.Inspection; i != nil && i.Page != nil {
		if !checkPluginPage(w, r, i.Tickets, i.ReportID, &i.Page.Query) {
			return req, false
		}
		if !validPluginIdentity(i.Page.Snapshot) || i.Page.Total < 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid page inspection")
			return req, false
		}
	}
	if i := req.Inspection; i != nil && i.ReportID != "" {
		if !checkPluginReport(w, r, i.ReportID, i.Tickets) {
			return req, false
		}
		if req.Ticket == "" || i.Tickets[0] != req.Ticket {
			writeJSONError(w, http.StatusBadRequest, "report ticket must match the command target")
			return req, false
		}
	}
	if len(req.Args) > 32<<10 || len(req.Args) != 0 && req.Args.Kind() != '{' {
		writeJSONError(w, http.StatusBadRequest, "args must be a JSON object of at most 32 KiB")
		return req, false
	}
	return req, true
}

func handlePluginView(w http.ResponseWriter, r *http.Request, svc InteractivePluginService) {
	req, ok := decodePluginView(w, r)
	if !ok {
		return
	}
	model, err := svc.PluginView(r.Context(), req)
	writePluginResponse(w, model, err)
}

func decodePluginView(w http.ResponseWriter, r *http.Request) (pluginwire.ViewRequest, bool) {
	var req pluginwire.ViewRequest
	if !decodePluginRequest(w, r, &req) || !checkPluginTarget(w, req.Board, req.Revision, req.Source, req.View) {
		return req, false
	}
	if req.Query != nil && !checkPluginPage(w, r, req.Tickets, req.ReportID, req.Query) {
		return req, false
	}
	if req.ReportID != "" && !checkPluginReport(w, r, req.ReportID, req.Tickets) {
		return req, false
	}
	if len(req.Tickets) > 100 || pluginwire.CheckList("tickets", req.Tickets, validPluginTicket) != nil {
		writeJSONError(w, http.StatusBadRequest, "expected at most 100 distinct primary ticket IDs")
		return req, false
	}
	return req, true
}

func checkPluginPage(w http.ResponseWriter, r *http.Request, tickets []string, report string, q *pluginwire.PageQuery) bool {
	if peerIdentity(r.Context()).Name != "" || r.PathValue("source") != "" {
		writeJSONError(w, http.StatusForbidden, "page queries are local only")
		return false
	}
	if len(tickets) != 0 || report != "" {
		writeJSONError(w, http.StatusBadRequest, "page queries cannot target tickets or reports")
		return false
	}
	for _, value := range []string{q.Text, q.Status, q.Project, q.Sort, q.Cursor} {
		if len(value) > 1024 || strings.ContainsFunc(value, unicode.IsControl) {
			writeJSONError(w, http.StatusBadRequest, "invalid page query")
			return false
		}
	}
	return true
}

func checkPluginReport(w http.ResponseWriter, r *http.Request, id string, tickets []string) bool {
	if peerIdentity(r.Context()).Name != "" {
		writeJSONError(w, http.StatusForbidden, "review reports are local only")
		return false
	}
	if !ValidPluginRequestID(id) || len(tickets) != 1 {
		writeJSONError(w, http.StatusBadRequest, "expected a valid report_id and one ticket")
		return false
	}
	return true
}

func validPluginIdentity(id string) bool {
	return id != "" && utf8.ValidString(id) && strings.TrimSpace(id) == id && !strings.ContainsFunc(id, unicode.IsControl)
}

func validPluginTicket(id string) bool {
	return validLookupID(id) && validPluginIdentity(id)
}

var pluginRequestID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func ValidPluginRequestID(id string) bool { return pluginRequestID.MatchString(id) }

func validQualifiedPluginID(id string) bool {
	key, local, _ := strings.Cut(id, "/")
	return ValidPluginName(key) && pluginwire.ValidLocalID(local)
}

func checkPluginTarget(w http.ResponseWriter, board, revision, source, id string) bool {
	if !validPluginIdentity(board) || !validPluginIdentity(revision) || source == "" || !validQualifiedPluginID(id) {
		writeJSONError(w, http.StatusBadRequest, "expected board, revision, source and a qualified plugin ID")
		return false
	}
	if source != "primary" {
		writeJSONError(w, http.StatusForbidden, "plugin commands and views require the primary source")
		return false
	}
	return true
}

const pluginRequestMax = 512 << 10

func decodePluginRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, pluginRequestMax))
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "plugin request exceeds 512 KiB")
		return false
	}
	if _, ok := pluginQuery(r, false); !ok || err != nil || jsonv2.Unmarshal(data, dst, jsonv2.RejectUnknownMembers(true), rejectJSONNull) != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid plugin request")
		return false
	}
	return true
}

func writePluginResponse(w http.ResponseWriter, result any, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, result)
		return
	}
	if errors.Is(err, observe.ErrExpired) {
		writeJSONError(w, http.StatusGone, observe.ErrExpired.Error())
		return
	}
	if errors.Is(err, registry.ErrUnavailable) {
		writeJSONError(w, http.StatusServiceUnavailable, "plugin service unavailable")
		return
	}
	failure, ok := errors.AsType[*pluginwire.ResourceError](err)
	if !ok {
		writeServiceError(w, err)
		return
	}
	status := http.StatusInternalServerError
	switch failure.Code {
	case "invalid":
		status = http.StatusBadRequest
	case "denied":
		status = http.StatusForbidden
	case "not_found":
		status = http.StatusNotFound
	case "conflict":
		status = http.StatusConflict
	case "unavailable":
		status = http.StatusServiceUnavailable
	case "rate_limited":
		status = http.StatusTooManyRequests
	case "timeout":
		status = http.StatusGatewayTimeout
	case "cancelled":
		status = http.StatusRequestTimeout
	}
	if failure.RetryAfter > 0 {
		seconds := 1 + (failure.RetryAfter-1)/time.Second
		w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
	}
	writeJSONError(w, status, failure.Error())
}

func (s *Server) handleListPlugins(w http.ResponseWriter, _ *http.Request) {
	svc, ok := s.svc.(PluginService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "plugin service unavailable")
		return
	}
	plugins := svc.ListPlugins()
	if plugins == nil {
		plugins = []registry.Status{}
	}
	writeJSON(w, http.StatusOK, plugins)
}

func (s *Server) handleReloadPlugin(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(PluginService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "plugin service unavailable")
		return
	}
	switch err := svc.ReloadPlugin(r.Context(), r.PathValue("name")); {
	case errors.Is(err, ErrPluginNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case err != nil:
		writeJSONError(w, http.StatusConflict, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
