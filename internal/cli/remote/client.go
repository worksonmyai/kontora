// Package remote provides an HTTP client for driving a kontora daemon over its
// web API. It is the single client used by both the local TUI (talking to a
// daemon on localhost) and the CLI's remote mode (talking to a daemon over a
// tailnet). A non-empty token is sent as an Authorization: Bearer header on
// every request.
package remote

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/httpsend"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/ticket/store"
	"github.com/worksonmyai/kontora/internal/web"
)

// Client talks to a kontora daemon's HTTP/SSE API.
type Client struct {
	base              string
	token             string
	operatorToken     string
	hc                *http.Client
	pluginCommandHTTP *http.Client
	assistantGateHTTP *http.Client
	localOnly         bool
}

var (
	unaryRequestTimeout = 10 * time.Second
	// The daemon can take longer than a read to save a change or to run Git.
	writeRequestTimeout = 30 * time.Second
	sseReconnectDelay   = 2 * time.Second
)

// The daemon gives a branch or pull request lookup 30 seconds.
const lookupRequestTimeout = 45 * time.Second

// transportError wraps a failure that happened before the daemon answered. It
// names the address it tried, because the bare dial error reads as a bug in the
// command the user ran rather than as "nothing is listening over there".
type transportError struct {
	base string
	err  error
}

func (e *transportError) Error() string {
	return fmt.Sprintf("daemon not reachable at %s: %v", e.base, e.err)
}
func (e *transportError) Unwrap() error { return e.err }

// outcomeUnknownError reports a write that may have reached the daemon.
type outcomeUnknownError struct {
	base  string
	check string
	err   error
}

func (e *outcomeUnknownError) Error() string {
	return fmt.Sprintf("no reply from the daemon at %s. The change may have been saved. %s before you retry", e.base, e.check)
}
func (e *outcomeUnknownError) Unwrap() error { return e.err }

// changesState excludes previews and lookups, which use POST only to send a body.
func changesState(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead:
		return false
	}
	switch req.URL.Path {
	case "/api/tickets/lookup", "/api/templates/preview", "/api/automations/preview", "/api/plugins/view":
		return false
	}
	return true
}

func (c *Client) unknownOutcome(req *http.Request, err error) error {
	check := "Check the current state"
	path := strings.TrimPrefix(req.URL.Path, "/api/")
	if path == "tickets/archive" {
		check = "Check with kontora ls --archived"
	} else if rest, ok := strings.CutPrefix(path, "tickets/"); ok {
		id, _, _ := strings.Cut(rest, "/")
		check = "Check with kontora view " + id
	} else if path == "tickets" || path == "templates/create" {
		check = "Check the board"
	}
	return &outcomeUnknownError{base: c.base, check: check, err: err}
}

type httpError struct {
	status  int
	message string
	// jsonBody separates a daemon refusal from a route the daemon lacks.
	jsonBody bool
}

func (e *httpError) Error() string {
	if e.message != "" {
		return e.message
	}
	return fmt.Sprintf("HTTP %d", e.status)
}

// WithoutHTTPErrorBody keeps the status when the server's message must not be printed.
func WithoutHTTPErrorBody(err error) error {
	if status, ok := errors.AsType[*httpError](err); ok {
		return &httpError{status: status.status}
	}
	return err
}

// IsUnauthorized recognizes HTTP 401 through wrapped errors.
func IsUnauthorized(err error) bool {
	return isHTTPStatus(err, http.StatusUnauthorized)
}

// IsNotFound recognizes HTTP 404 through wrapped errors.
func IsNotFound(err error) bool {
	return isHTTPStatus(err, http.StatusNotFound)
}

func IsConflict(err error) bool {
	return isHTTPStatus(err, http.StatusConflict)
}

func isHTTPStatus(err error, status int) bool {
	var target *httpError
	return errors.As(err, &target) && target.status == status
}

// New returns a Client for the given base URL (e.g. http://host:8080) and
// bearer token. An empty token disables auth headers.
func New(base, token string) *Client {
	return newClient(base, token, newTransport())
}

func newClient(base, token string, transport *http.Transport) *Client {
	// The daemon can run a command for a minute before it sends headers.
	// Keep the listener and proxy restrictions, but use the command deadline.
	commands := transport.Clone()
	commands.ResponseHeaderTimeout = 0
	return &Client{
		base:              strings.TrimRight(base, "/"),
		token:             token,
		hc:                &http.Client{Transport: transport},
		pluginCommandHTTP: &http.Client{Transport: commands},
	}
}

// NewLocal restricts automatic discovery to loopback, without proxies or redirects.
// Explicit remote clients continue to use New.
func NewLocal(host string, port int, token string) (*Client, error) {
	host = web.UnbracketHost(host)
	if host == "" || strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if ip == nil || (!ip.IsLoopback() && !ip.IsUnspecified()) {
		return nil, fmt.Errorf("automatic local connection requires a loopback address")
	}
	if ip.IsUnspecified() {
		if ip.To4() != nil {
			host = "127.0.0.1"
		} else {
			host = "::1"
		}
	}
	t := newTransport()
	t.Proxy = nil
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		h, _, err := net.SplitHostPort(address)
		if err != nil || !net.ParseIP(h).IsLoopback() {
			return nil, fmt.Errorf("refusing non-loopback connection to %q", address)
		}
		return dialer.DialContext(ctx, network, address)
	}
	base := "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	c := newClient(base, token, t)
	c.hc.CheckRedirect = func(*http.Request, []*http.Request) error {
		return fmt.Errorf("redirects disabled for automatic local connection")
	}
	c.localOnly = true
	return c, nil
}

// NewAssistant connects only to the daemon-supplied listener. Unlike automatic
// local discovery, the listener may be bound to a specific non-loopback IP.
// Never forward the Assistant credential through an environment proxy or redirect.
func NewAssistant(base, token string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.User != nil ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") || strings.ContainsAny(base, "?#") {
		return nil, fmt.Errorf("a direct daemon listener URL is required")
	}
	ip := net.ParseIP(u.Hostname())
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if ip == nil || ip.IsUnspecified() || err != nil || port == 0 {
		return nil, fmt.Errorf("a daemon listener IP and port are required")
	}

	t := newTransport()
	t.Proxy = nil
	gateTransport := t.Clone()
	// The daemon sends no headers while a gate question is parked. The request
	// context still bounds the whole call with assistantGateTimeout.
	gateTransport.ResponseHeaderTimeout = 0
	noRedirect := func(*http.Request, []*http.Request) error {
		return fmt.Errorf("redirects disabled for Assistant connections")
	}
	c := newClient("http://"+u.Host, token, t)
	c.hc.CheckRedirect = noRedirect
	c.assistantGateHTTP = &http.Client{Transport: gateTransport, CheckRedirect: noRedirect}
	return c, nil
}

// newTransport bounds connection setup and the wait for response headers, but
// not the lifetime of the response body. A total http.Client.Timeout would also
// cap the body, which would tear down the long-lived SSE stream every few
// seconds even when the daemon is healthy.
func newTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	t.ResponseHeaderTimeout = lookupRequestTimeout
	return t
}

// NewWithClient is New but with a caller-supplied http.Client, used by tests
// and callers that need custom transport.
func NewWithClient(base, token string, hc *http.Client) *Client {
	if hc == nil {
		return New(base, token)
	}
	return &Client{base: strings.TrimRight(base, "/"), token: token, hc: hc, pluginCommandHTTP: hc}
}

// Base returns the daemon base URL.
func (c *Client) Base() string { return c.base }

// Token returns the configured bearer token.
func (c *Client) Token() string { return c.token }

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.operatorToken != "" {
		req.Header.Set(web.OperatorTokenHeader, c.operatorToken)
	}
	return req, nil
}

// doJSON performs a request with an optional JSON body and decodes a JSON
// response into out (when non-nil). Responses with status >= 400 become errors.
func (c *Client) doJSON(method, path string, reqBody, out any) error {
	limit := unaryRequestTimeout
	if method != http.MethodGet {
		limit = writeRequestTimeout
	}
	return c.doJSONWithin(limit, method, path, reqBody, out)
}

func (c *Client) doJSONWithin(limit time.Duration, method, path string, reqBody, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	return c.doJSONContext(ctx, method, path, reqBody, out)
}

func (c *Client) doJSONContext(ctx context.Context, method, path string, reqBody, out any) error {
	var rdr io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	return c.doJSONRequest(ctx, method, path, rdr, out)
}

func (c *Client) doJSONRequest(ctx context.Context, method, path string, rdr io.Reader, out any) error {
	req, err := c.newRequest(ctx, method, path, rdr)
	if err != nil {
		return err
	}
	if rdr != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.send(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	return c.decodeReply(req, resp, out)
}

// send returns only successful responses. The caller closes their bodies.
func (c *Client) send(req *http.Request) (*http.Response, error) {
	resp, sent, err := httpsend.Do(c.hc, req)
	if err != nil {
		// A response with an error is a redirect the client refused to follow.
		if sent && resp == nil && changesState(req) {
			return nil, c.unknownOutcome(req, err)
		}
		return nil, &transportError{base: c.base, err: err}
	}
	if resp.StatusCode < 400 && (!c.localOnly || resp.StatusCode < 300) {
		return resp, nil
	}
	defer resp.Body.Close()
	status, _ := readHTTPError(resp)
	// The daemon answers in JSON, so a proxy wrote this reply.
	proxied := !status.jsonBody && (status.status == http.StatusBadGateway || status.status == http.StatusGatewayTimeout)
	if proxied && changesState(req) {
		return nil, c.unknownOutcome(req, status)
	}
	return nil, status
}

func (c *Client) decodeReply(req *http.Request, resp *http.Response, out any) error {
	err := json.NewDecoder(resp.Body).Decode(out)
	if err != nil && changesState(req) {
		return c.unknownOutcome(req, err)
	}
	return err
}

func decodeError(resp *http.Response) error {
	status, _ := readHTTPError(resp)
	return status
}

func readHTTPError(resp *http.Response) (*httpError, error) {
	status := &httpError{status: resp.StatusCode}
	var r struct {
		Error string `json:"error"`
	}
	err := json.NewDecoder(resp.Body).Decode(&r)
	if err == nil {
		status.message = r.Error
		status.jsonBody = true
	}
	return status, err
}

func (c *Client) ListPlugins() ([]registry.Status, error) {
	var plugins []registry.Status
	err := c.doJSON(http.MethodGet, "/api/plugins", nil, &plugins)
	return plugins, err
}

func (c *Client) ReloadPlugin(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), unaryRequestTimeout)
	defer cancel()
	req, err := c.newRequest(ctx, http.MethodPost, "/api/plugins/"+url.PathEscape(name)+"/reload", nil)
	if err != nil {
		return fmt.Errorf("building plugin reload request: %w", err)
	}
	resp, sent, err := httpsend.Do(c.hc, req)
	if err != nil {
		if !sent {
			if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "dial" {
				return &transportError{base: c.base, err: err}
			}
			return fmt.Errorf("could not send plugin reload request to %s: %w", c.base, err)
		}
		return unknownPluginReloadOutcome(err)
	}
	defer resp.Body.Close()
	redirected := resp.Request != nil && resp.Request.Response != nil
	if resp.StatusCode == http.StatusNoContent && (resp.Request == nil || resp.Request.Method == http.MethodPost) {
		return nil
	}
	if resp.StatusCode >= 400 {
		status, readErr := readHTTPError(resp)
		var cause error = status
		if readErr != nil {
			cause = fmt.Errorf("%w (reading error response: %w)", status, readErr)
		}
		if !redirected && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout {
			return cause
		}
		// A rejection after a redirect, proxy timeout, or server error does
		// not establish what happened to the original request.
		return unknownPluginReloadOutcome(cause)
	}
	return unknownPluginReloadOutcome(fmt.Errorf("unexpected HTTP %d response", resp.StatusCode))
}

func unknownPluginReloadOutcome(err error) error {
	return fmt.Errorf("plugin reload outcome unknown; check the daemon with kontora plugin list before retrying: %w", err)
}

type listResponse struct {
	Tickets       []web.TicketInfo `json:"tickets"`
	RunningAgents int              `json:"running_agents"`
}

// Ping checks that the daemon is reachable and authenticated.
func (c *Client) Ping(ctx context.Context) error {
	req, err := c.newRequest(ctx, http.MethodGet, "/api/tickets", nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// ListTickets returns all board tickets and the running-agent count.
func (c *Client) ListTickets() ([]web.TicketInfo, int, error) {
	return c.list("/api/tickets")
}

// ListAllTickets is ListTickets plus the tickets whose status has no board
// column: archived, legacy closed, and any foreign status. A CLI listing that
// filters, or that resolves an id prefix, needs the complete set.
func (c *Client) ListAllTickets() ([]web.TicketInfo, int, error) {
	return c.list("/api/tickets?all=true")
}

func (c *Client) list(path string) ([]web.TicketInfo, int, error) {
	var r listResponse
	if err := c.doJSON(http.MethodGet, path, nil, &r); err != nil {
		return nil, 0, err
	}
	return r.Tickets, r.RunningAgents, nil
}

func escapeTicketID(id string) (string, error) {
	if !ticket.IsSafeID(id) {
		return "", fmt.Errorf("invalid ticket ID %q", id)
	}
	return url.PathEscape(id), nil
}

func (c *Client) doTicketJSON(method, id, suffix string, reqBody, out any) error {
	segment, err := escapeTicketID(id)
	if err != nil {
		return err
	}
	return c.doJSON(method, "/api/tickets/"+segment+suffix, reqBody, out)
}

// GetTicket fetches a single ticket by exact ID.
func (c *Client) GetTicket(id string) (web.TicketInfo, error) {
	var info web.TicketInfo
	if err := c.doTicketJSON(http.MethodGet, id, "", nil, &info); err != nil {
		return web.TicketInfo{}, err
	}
	return info, nil
}

// Logs fetches log output for a ticket stage. An empty stage returns the most
// recent log.
func (c *Client) Logs(id, stage string) (string, error) {
	suffix := "/logs"
	if stage != "" {
		suffix += "?stage=" + url.QueryEscape(stage) + "&stage_only=true"
	}
	var r struct {
		Content string `json:"content"`
	}
	if err := c.doTicketJSON(http.MethodGet, id, suffix, nil, &r); err != nil {
		return "", err
	}
	return r.Content, nil
}

// LogsRun reads one stage occurrence. A daemon that does not confirm the
// selection may have returned a shared log, so do not print its content.
func (c *Client) LogsRun(id, stage string, run int) (string, error) {
	q := url.Values{"stage": {stage}, "run": {strconv.Itoa(run)}}
	var r struct {
		Content string `json:"content"`
		Stage   string `json:"stage"`
		Run     *int   `json:"run"`
	}
	if err := c.doTicketJSON(http.MethodGet, id, "/logs?"+q.Encode(), nil, &r); err != nil {
		return "", err
	}
	if r.Stage == "" || r.Run == nil {
		return "", fmt.Errorf("daemon did not confirm the requested log occurrence; upgrade and restart the daemon")
	}
	if r.Stage != stage || *r.Run != run {
		return "", fmt.Errorf("daemon returned stage %q run %d instead of stage %q run %d", r.Stage, *r.Run, stage, run)
	}
	if r.Content == "" {
		return "", web.ErrLogNotFound
	}
	return r.Content, nil
}

// Stats returns the aggregated throughput figures for a range chip
// (1d, 1w, 30d, 90d, all), optionally narrowed to one project or pipeline.
func (c *Client) Stats(rng, project, pipeline string) (web.StatsInfo, error) {
	var info web.StatsInfo
	err := c.stats(rng, project, pipeline, &info)
	return info, err
}

// StatsJSON keeps all fields in the daemon's stats response.
func (c *Client) StatsJSON(rng, project, pipeline string) (json.RawMessage, error) {
	var data json.RawMessage
	err := c.stats(rng, project, pipeline, &data)
	return data, err
}

func (c *Client) stats(rng, project, pipeline string, out any) error {
	q := url.Values{}
	if rng != "" {
		q.Set("range", rng)
	}
	if project != "" {
		q.Set("project", project)
	}
	if pipeline != "" {
		q.Set("pipeline", pipeline)
	}
	path := "/api/stats"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return c.doJSON(http.MethodGet, path, nil, out)
}

// Changes returns the commits and per-file line counts on a ticket's branch.
func (c *Client) Changes(id string) (web.ChangesInfo, error) {
	var info web.ChangesInfo
	segment, err := escapeTicketID(id)
	if err != nil {
		return web.ChangesInfo{}, err
	}
	// The daemon runs Git for the comparison.
	if err := c.doJSONWithin(writeRequestTimeout, http.MethodGet, "/api/tickets/"+segment+"/changes", nil, &info); err != nil {
		return web.ChangesInfo{}, err
	}
	return info, nil
}

// Activity returns one stage run's transcript. An empty stage selects the
// newest log or ticket history. A named stage defaults to occurrence zero.
func (c *Client) Activity(id, stage string, run int) (web.ActivityInfo, error) {
	var info web.ActivityInfo
	err := c.activity(id, stage, run, &info)
	return info, err
}

// ActivityJSON keeps all fields in the daemon's activity response.
func (c *Client) ActivityJSON(id, stage string, run int) (json.RawMessage, error) {
	var data json.RawMessage
	err := c.activity(id, stage, run, &data)
	return data, err
}

func (c *Client) activity(id, stage string, run int, out any) error {
	q := url.Values{}
	if stage != "" {
		q.Set("stage", stage)
	}
	if run > 0 {
		q.Set("run", strconv.Itoa(run))
	}
	suffix := "/activity"
	if len(q) > 0 {
		suffix += "?" + q.Encode()
	}
	return c.doTicketJSON(http.MethodGet, id, suffix, nil, out)
}

// PlannotatorReview opens the ticket's diff in Plannotator on the daemon host.
func (c *Client) PlannotatorReview(id string) error {
	return c.doTicketJSON(http.MethodPost, id, "/plannotator-review", nil, nil)
}

// PlannotatorAnnotate opens the ticket's markdown in Plannotator on the daemon host.
func (c *Client) PlannotatorAnnotate(id string) error {
	return c.doTicketJSON(http.MethodPost, id, "/plannotator-annotate", nil, nil)
}

// Config returns the daemon's metadata and selected running settings.
func (c *Client) Config() (web.ConfigInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), unaryRequestTimeout)
	defer cancel()
	return c.ConfigContext(ctx)
}

// ConfigContext keeps automatic source selection within the caller's deadline.
func (c *Client) ConfigContext(ctx context.Context) (web.ConfigInfo, error) {
	var cfg web.ConfigInfo
	if err := c.doJSONContext(ctx, http.MethodGet, "/api/config", nil, &cfg); err != nil {
		return web.ConfigInfo{}, err
	}
	return cfg, nil
}

// CreateTicket creates a ticket on the daemon host.
func (c *Client) CreateTicket(req web.CreateTicketRequest) (web.TicketInfo, error) {
	if len(req.Fields) != 0 || req.SchemaRevision != "" {
		return c.CreateTicketWithFields(context.Background(), req)
	}
	var info web.TicketInfo
	if err := c.doJSON(http.MethodPost, "/api/tickets", req, &info); err != nil {
		return web.TicketInfo{}, err
	}
	return info, nil
}

// ErrTemplatesUnsupported means the daemon predates template preview.
// Callers must not fall back to ordinary creation.
var ErrTemplatesUnsupported = errors.New("the daemon does not support template preview; upgrade and restart the daemon")

// IsCreationUncertain reports an error after which the daemon may have
// created the ticket. Callers must check the board instead of retrying.
func IsCreationUncertain(err error) bool {
	_, ok := errors.AsType[*outcomeUnknownError](err)
	return ok
}

func templateError(err error) error {
	if e, ok := errors.AsType[*httpError](err); ok && !e.jsonBody && (e.status == http.StatusNotFound || e.status == http.StatusMethodNotAllowed) {
		return ErrTemplatesUnsupported
	}
	return err
}

// PreviewTemplateTicket resolves a template ticket without creating it.
func (c *Client) PreviewTemplateTicket(req web.TemplateTicketRequest) (web.TemplateTicketPreview, error) {
	req.PreviewToken = ""
	var preview web.TemplateTicketPreview
	if len(req.Fields) != 0 || req.SchemaRevision != "" {
		err := c.scopedTicketJSON(http.MethodPost, "/api/templates/preview/with-fields", req, &preview)
		return preview, templateError(err)
	}
	err := c.doJSON(http.MethodPost, "/api/templates/preview", req, &preview)
	return preview, templateError(err)
}

// CreateTemplateTicket creates the ticket a preview showed. The daemon
// refuses a token that no longer matches.
func (c *Client) CreateTemplateTicket(req web.TemplateTicketRequest) (web.TicketInfo, error) {
	var info web.TicketInfo
	if len(req.Fields) != 0 || req.SchemaRevision != "" {
		err := c.scopedTicketJSON(http.MethodPost, "/api/templates/create/with-fields", req, &info)
		return info, templateError(err)
	}
	err := c.doJSON(http.MethodPost, "/api/templates/create", req, &info)
	return info, templateError(err)
}

// uploadTimeout covers a file at the daemon's size limit on a slow link.
const uploadTimeout = 15 * time.Minute

// StageAttachment streams a local file to the daemon, which keeps it only if
// the bytes match meta. The returned upload ID is valid for one creation.
func (c *Client) StageAttachment(path string, meta attachments.Meta) (attachments.Staged, error) {
	f, err := os.Open(path)
	if err != nil {
		return attachments.Staged{}, err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), uploadTimeout)
	defer cancel()
	q := url.Values{"name": {meta.Name}, "size": {strconv.FormatInt(meta.Size, 10)}, "sha256": {meta.SHA256}}
	if meta.MediaType != "" {
		q.Set("media_type", meta.MediaType)
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/api/attachments?"+q.Encode(), io.LimitReader(f, meta.Size))
	if err != nil {
		return attachments.Staged{}, err
	}
	req.ContentLength = meta.Size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.send(req)
	if err != nil {
		return attachments.Staged{}, templateError(err)
	}
	defer resp.Body.Close()
	var staged attachments.Staged
	err = c.decodeReply(req, resp, &staged)
	return staged, err
}

// LookupPullRequest asks the daemon to find and check a pull request.
func (c *Client) LookupPullRequest(q web.PRLookupQuery) (web.PRLookupResult, error) {
	values := url.Values{}
	for key, value := range map[string]string{"url": q.URL, "project": q.Project, "branch": q.Branch, "source": q.Source, "mode": q.Mode, "ticket": q.Ticket} {
		if value != "" {
			values.Set(key, value)
		}
	}
	var result web.PRLookupResult
	err := c.doJSONWithin(lookupRequestTimeout, http.MethodGet, "/api/pr-lookup?"+values.Encode(), nil, &result)
	return result, err
}

// LookupBranch asks the daemon to check an existing branch of a project.
func (c *Client) LookupBranch(project, branch, base string) (web.BranchLookupResult, error) {
	q := url.Values{"project": {project}, "branch": {branch}}
	if base != "" {
		q.Set("base", base)
	}
	var result web.BranchLookupResult
	err := c.doJSONWithin(lookupRequestTimeout, http.MethodGet, "/api/branch-lookup?"+q.Encode(), nil, &result)
	return result, err
}

// UpdateTicket updates body/frontmatter fields of a ticket.
func (c *Client) UpdateTicket(id string, req web.UpdateTicketRequest) error {
	return c.doTicketJSON(http.MethodPut, id, "", req, nil)
}

// UpdateTicketDescription checks exact detail before sending a description
// to a daemon that might otherwise ignore the field.
func (c *Client) UpdateTicketDescription(id string, req web.UpdateTicketRequest) error {
	if req.Description == nil {
		return errors.New("description is required")
	}
	if err := req.ValidateDescription(); err != nil {
		return err
	}
	raw, err := c.ScopedTicket(web.TicketLookupPrimary, id)
	if err != nil {
		return fmt.Errorf("cannot verify description-only updates for %s: %w", id, err)
	}
	var detail web.TicketInfo
	if err := json.Unmarshal(raw, &detail); err != nil {
		return err
	}
	if detail.Description == nil || detail.DescriptionTail == nil {
		return fmt.Errorf("daemon did not confirm description-only support for ticket %s", id)
	}
	return c.scopedTicketJSON(http.MethodPut, "/api/tickets/"+url.PathEscape(id), req, nil)
}

// ReplaceTicketBody sends a guarded replacement without a legacy retry or a
// redirect to a route that might ignore the expected hash.
func (c *Client) ReplaceTicketBody(id string, req web.TicketBodyReplacementRequest) (web.TicketBodyReplacement, error) {
	if err := req.Validate(); err != nil {
		return web.TicketBodyReplacement{}, err
	}
	segment, err := escapeTicketID(id)
	if err != nil {
		return web.TicketBodyReplacement{}, err
	}
	var result web.TicketBodyReplacement
	if err := c.scopedTicketJSON(http.MethodPut, "/api/tickets/"+segment+"/body", req, &result); err != nil {
		if status, ok := errors.AsType[*httpError](err); ok && (status.status == http.StatusNotImplemented ||
			!status.jsonBody && (status.status == http.StatusNotFound || status.status == http.StatusMethodNotAllowed)) {
			return web.TicketBodyReplacement{}, fmt.Errorf("daemon does not support guarded body replacement: %w", err)
		}
		return web.TicketBodyReplacement{}, err
	}
	if result.ID != id || !ticket.ValidBodyHash(result.BodyHash) {
		return web.TicketBodyReplacement{}, fmt.Errorf("daemon did not confirm the saved body hash for ticket %s", id)
	}
	return result, nil
}

// DeleteTicket removes a ticket file on the daemon host. The request carries the
// X-Kontora-Confirm header the daemon requires; postAction can't set headers, so
// the request is issued directly here.
func (c *Client) DeleteTicket(id string) error {
	segment, err := escapeTicketID(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), writeRequestTimeout)
	defer cancel()
	req, err := c.newRequest(ctx, http.MethodDelete, "/api/tickets/"+segment, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Kontora-Confirm", "delete-ticket-file")
	resp, err := c.send(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// Init initializes a foreign ticket for daemon processing.
func (c *Client) Init(id string, req web.InitTicketRequest) error {
	return c.doTicketJSON(http.MethodPost, id, "/init", req, nil)
}

// RawConfig fetches the daemon's on-disk config file contents.
func (c *Client) RawConfig() (string, error) {
	var r struct {
		Content string `json:"content"`
	}
	if err := c.doJSON(http.MethodGet, "/api/config/raw", nil, &r); err != nil {
		return "", err
	}
	return r.Content, nil
}

// PutRawConfig replaces the daemon's on-disk config file with content. The
// daemon validates it before writing, then reloads it, so most changes apply
// before the request returns. The settings that need a restart are listed in
// docs/configuration.md.
func (c *Client) PutRawConfig(content string) error {
	return c.doJSON(http.MethodPut, "/api/config/raw", map[string]string{"content": content}, nil)
}

func (c *Client) PutRawConfigIf(content, expected string) error {
	return c.doJSON(http.MethodPut, "/api/config/raw", map[string]string{"content": content, "expected_content": expected}, nil)
}

func (c *Client) postAction(path string) error {
	return c.doJSON(http.MethodPost, path, nil, nil)
}

// Pause pauses a running or queued ticket.
func (c *Client) Pause(id string) error {
	return c.doTicketJSON(http.MethodPost, id, "/pause", nil, nil)
}

// Retry requests a requeue or rearm, depending on the ticket's execution state.
func (c *Client) Retry(id string) error {
	return c.doTicketJSON(http.MethodPost, id, "/retry", nil, nil)
}

func (c *Client) WorkflowRelease(id string, req web.WorkflowReleaseRequest) (*ticket.WorkflowReceipt, error) {
	var receipt ticket.WorkflowReceipt
	err := c.doTicketJSON(http.MethodPost, id, "/workflow-release", req, &receipt)
	return &receipt, err
}

func (c *Client) DeploymentRelease(req web.DeploymentReleaseRequest) (*ticket.WorkflowReceipt, error) {
	var receipt ticket.WorkflowReceipt
	err := c.doJSON(http.MethodPost, "/api/workflow-events/deployment", req, &receipt)
	return &receipt, err
}

func (c *Client) WorkflowRestart(id string) error {
	return c.doTicketJSON(http.MethodPost, id, "/workflow-restart", nil, nil)
}

// ErrRestartFromUnsupported means the daemon predates selected-node restart.
// Callers must not fall back to entry restart.
var ErrRestartFromUnsupported = errors.New("the daemon does not support restarting from a node; upgrade and restart the daemon")

func (c *Client) WorkflowRestartPreview(id, node string) (web.WorkflowRestartPreview, error) {
	var preview web.WorkflowRestartPreview
	err := c.doTicketJSON(http.MethodGet, id, "/workflow-restart-preview?node="+url.QueryEscape(node), nil, &preview)
	return preview, restartFromError(err)
}

func (c *Client) WorkflowRestartFrom(id string, req web.WorkflowRestartFromRequest) (web.TicketInfo, error) {
	var info web.TicketInfo
	err := c.doTicketJSON(http.MethodPost, id, "/workflow-restart-from", req, &info)
	return info, restartFromError(err)
}

func restartFromError(err error) error {
	if e, ok := errors.AsType[*httpError](err); ok && !e.jsonBody && (e.status == http.StatusNotFound || e.status == http.StatusMethodNotAllowed) {
		return ErrRestartFromUnsupported
	}
	return err
}

// Run enqueues an open or todo ticket for processing.
// Run enqueues a ticket and returns it as the daemon left it, so the caller can
// see whether a dependency holds it back instead of asking again.
func (c *Client) Run(id string) (web.TicketInfo, error) {
	var info web.TicketInfo
	if err := c.doTicketJSON(http.MethodPost, id, "/run", nil, &info); err != nil {
		return web.TicketInfo{}, err
	}
	return info, nil
}

// Skip advances a legacy pipeline or follows the graph's skip routing rules.
// A final legacy stage or a graph end can change status without starting work.
func (c *Client) Skip(id string) error {
	return c.doTicketJSON(http.MethodPost, id, "/skip", nil, nil)
}

// SetStage selects a legacy stage or executable graph node without queueing work.
func (c *Client) SetStage(id, stage string) error {
	return c.SetStageInPipeline(id, stage, "")
}

// SkipGraph rejects the request if the daemon sees a legacy pipeline.
func (c *Client) SkipGraph(id string) error {
	return c.doTicketJSON(http.MethodPost, id, "/skip?"+web.ExpectedStagePipelineKind+"="+web.StagePipelineGraph, nil, nil)
}

func (c *Client) SetStageInPipeline(id, stage, expectedKind string) error {
	path := "/set-stage"
	if expectedKind != "" {
		path += "?" + web.ExpectedStagePipelineKind + "=" + url.QueryEscape(expectedKind)
	}
	return c.doTicketJSON(http.MethodPost, id, path, map[string]string{"stage": stage}, nil)
}

// Schedule sets or clears a ticket's pickup time.
func (c *Client) Schedule(id string, req web.ScheduleTicketRequest) error {
	return c.doTicketJSON(http.MethodPost, id, "/schedule", req, nil)
}

// Move sets a ticket's status via the move endpoint.
func (c *Client) Move(id, status string) error {
	return c.doTicketJSON(http.MethodPost, id, "/move", map[string]string{"status": status}, nil)
}

// Cancel marks a ticket cancelled.
func (c *Client) Cancel(id string) error { return c.Move(id, "cancelled") }

// Done marks a ticket done.
func (c *Client) Done(id string) error { return c.Move(id, "done") }

// Note appends a note to a ticket. An empty author lets the daemon sign it with
// its own configured one, and an empty parent makes a top-level note.
func (c *Client) Note(id, text, author, parent string) error {
	body := map[string]string{"text": text}
	if author != "" {
		body["author"] = author
	}
	if parent != "" {
		body["parent"] = parent
	}
	return c.doTicketJSON(http.MethodPost, id, "/note", body, nil)
}

// Summary sets a ticket's summary field.
func (c *Client) Summary(id, text string) error {
	return c.doTicketJSON(http.MethodPost, id, "/summary", map[string]string{"text": text}, nil)
}

// Dep records that a ticket waits on another one. Both IDs must already be
// resolved: the daemon matches them exactly.
func (c *Client) Dep(id, dependencyID string) error {
	return c.relation(id, "dep", []string{dependencyID})
}

// Undep drops a dependency edge.
func (c *Client) Undep(id, dependencyID string) error {
	return c.relation(id, "undep", []string{dependencyID})
}

// Link relates a ticket to each of relatedIDs, on both sides.
func (c *Client) Link(id string, relatedIDs []string) error {
	return c.relation(id, "link", relatedIDs)
}

// Unlink removes the relation between a ticket and each of relatedIDs.
func (c *Client) Unlink(id string, relatedIDs []string) error {
	return c.relation(id, "unlink", relatedIDs)
}

func (c *Client) relation(id, verb string, related []string) error {
	return c.doTicketJSON(http.MethodPost, id, "/"+verb, web.RelationRequest{Related: related}, nil)
}

// ResolveID expands a ticket ID prefix to a full ID, mirroring DiskRepo.Resolve:
// an exact match wins, a single prefix match is taken, and several matches are
// an error. It downloads the ticket list only for a prefix, or if the daemon
// cannot read the exact ticket. The list keeps the last good copy of a ticket
// whose file is malformed.
func (c *Client) ResolveID(input string) (string, error) {
	if !ticket.IsSafeID(input) {
		return "", fmt.Errorf("invalid ticket ID %q", input)
	}
	info, readErr := c.GetTicket(input)
	// GET /api/tickets/archived returns a list, not a ticket.
	if readErr == nil && info.ID == input {
		return input, nil
	}
	if isHTTPStatus(readErr, http.StatusNotFound) {
		readErr = nil
	}
	if _, answered := errors.AsType[*httpError](readErr); readErr != nil && !answered {
		return "", readErr
	}
	tickets, _, err := c.ListAllTickets()
	if err != nil {
		return "", cmp.Or(readErr, err)
	}
	sort.Slice(tickets, func(i, j int) bool { return tickets[i].ID < tickets[j].ID })

	var prefixMatches []string
	for _, t := range tickets {
		if t.ID == input {
			return input, nil
		}
		if strings.HasPrefix(t.ID, input) {
			prefixMatches = append(prefixMatches, t.ID)
		}
	}
	if readErr != nil {
		return "", readErr
	}
	return store.PickPrefixMatch(input, prefixMatches)
}

// Subscribe does not request replay. Reconcile snapshots on every connection
// and stop trusting inspected controls as soon as an established stream ends.
const (
	SSEConnected    = "sse_connected"
	SSEDisconnected = "sse_disconnected"
)

// Subscribe streams events and connection notifications until ctx is cancelled.
func (c *Client) Subscribe(ctx context.Context) <-chan web.TicketEvent {
	ch := make(chan web.TicketEvent, 64)
	go func() {
		defer close(ch)
		c.sseLoop(ctx, ch)
	}()
	return ch
}

func (c *Client) sseLoop(ctx context.Context, ch chan<- web.TicketEvent) {
	for {
		if ctx.Err() != nil {
			return
		}
		req, err := c.newRequest(ctx, http.MethodGet, "/api/events", nil)
		if err != nil {
			return
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			if !waitSSEReconnect(ctx) {
				return
			}
			continue
		}

		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			// A bad token never recovers, so reconnecting is pointless. Any other
			// non-200 (proxy 5xx, daemon mid-restart) gets the same backoff as a
			// transport error rather than a tight reconnect loop.
			if resp.StatusCode == http.StatusUnauthorized {
				return
			}
			if !waitSSEReconnect(ctx) {
				return
			}
			continue
		}

		select {
		case ch <- web.TicketEvent{Type: SSEConnected}:
		case <-ctx.Done():
			resp.Body.Close()
			return
		}

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		var eventType string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				eventType = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data := strings.TrimPrefix(line, "data: ")
				if ev, ok := decodeSSEEvent(eventType, []byte(data)); ok {
					select {
					case ch <- ev:
					case <-ctx.Done():
						resp.Body.Close()
						return
					}
				}
				eventType = ""
			}
		}
		resp.Body.Close()
		if ctx.Err() != nil {
			return
		}
		select {
		case ch <- web.TicketEvent{Type: SSEDisconnected}:
		case <-ctx.Done():
			return
		}
		if !waitSSEReconnect(ctx) {
			return
		}
	}
}

func decodeSSEEvent(name string, data []byte) (web.TicketEvent, bool) {
	ev := web.TicketEvent{Type: name}
	switch name {
	case SSEConnected, SSEDisconnected:
		return ev, false // Only the transport can signal connection changes.
	case "plugins_updated":
		// Never decode routing fields into a ticket. Malformed frames still
		// invalidate the catalog rather than leaving stale controls active.
		if jsonv2.Unmarshal(data, &ev.PluginChange) != nil {
			return web.TicketEvent{Type: name}, true
		}
		return ev, true
	default:
		err := json.Unmarshal(data, &ev.Ticket)
		return ev, err == nil
	}
}

func waitSSEReconnect(ctx context.Context) bool {
	t := time.NewTimer(sseReconnectDelay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// assistantGateTimeout bounds the agent-side gate call. It is not the unary
// timeout: a parked write waits on a person, and the daemon's own gate deadline
// is what ends that wait.
const assistantGateTimeout = 10 * time.Minute

// AssistantConfig reports whether the daemon has an assistant agent configured.
func (c *Client) AssistantConfig() (web.AssistantConfigInfo, error) {
	var info web.AssistantConfigInfo
	if err := c.doJSON(http.MethodGet, "/api/assistant", nil, &info); err != nil {
		return web.AssistantConfigInfo{}, err
	}
	return info, nil
}

// AssistantThreads lists the chat history.
func (c *Client) AssistantThreads() ([]web.AssistantThreadInfo, error) {
	var out struct {
		Threads []web.AssistantThreadInfo `json:"threads"`
	}
	if err := c.doJSON(http.MethodGet, "/api/assistant/threads", nil, &out); err != nil {
		return nil, err
	}
	return out.Threads, nil
}

// CreateAssistantThread opens a chat.
func (c *Client) CreateAssistantThread(req web.CreateAssistantThreadRequest) (web.AssistantThreadInfo, error) {
	var thread web.AssistantThreadInfo
	if err := c.doJSON(http.MethodPost, "/api/assistant/threads", req, &thread); err != nil {
		return web.AssistantThreadInfo{}, err
	}
	return thread, nil
}

// AssistantThread returns one chat and the messages posted to it.
func (c *Client) AssistantThread(id string) (web.AssistantThreadInfo, error) {
	var thread web.AssistantThreadInfo
	if err := c.doJSON(http.MethodGet, "/api/assistant/threads/"+id, nil, &thread); err != nil {
		return web.AssistantThreadInfo{}, err
	}
	return thread, nil
}

// DeleteAssistantThread drops a chat and its transcript.
func (c *Client) DeleteAssistantThread(id string) error {
	return c.doJSON(http.MethodDelete, "/api/assistant/threads/"+id, nil, nil)
}

// AssistantActivity returns one poll of a thread's transcript.
func (c *Client) AssistantActivity(id string, after int) (web.AssistantActivityInfo, error) {
	path := "/api/assistant/threads/" + id + "/activity"
	if after > 0 {
		path += "?after=" + strconv.Itoa(after)
	}
	var info web.AssistantActivityInfo
	if err := c.doJSON(http.MethodGet, path, nil, &info); err != nil {
		return web.AssistantActivityInfo{}, err
	}
	return info, nil
}

// PostAssistantMessage starts a turn. It returns once the turn is under way;
// the reply arrives through AssistantActivity.
func (c *Client) PostAssistantMessage(id string, req web.AssistantMessageRequest) error {
	return c.doJSON(http.MethodPost, "/api/assistant/threads/"+id+"/messages", req, nil)
}

// StopAssistantTurn cancels the turn a thread is running.
func (c *Client) StopAssistantTurn(id string) error {
	return c.postAction("/api/assistant/threads/" + id + "/stop")
}

// ResolveAssistantGate answers a parked write.
func (c *Client) ResolveAssistantGate(gateID string, approve bool) error {
	decision := "skip"
	if approve {
		decision = "approve"
	}
	return c.doJSON(http.MethodPost, "/api/assistant/gate/"+gateID, web.AssistantGateRequest{Decision: decision}, nil)
}

// AssistantGateAsk is the agent side of the gate and requires NewAssistant.
// It blocks while a write waits for the person at the pane, so it runs on its
// own long timeout rather than the usual unary timeout.
func (c *Client) AssistantGateAsk(req web.AssistantGateAskRequest) (web.AssistantGateAskResponse, error) {
	if c.assistantGateHTTP == nil {
		return web.AssistantGateAskResponse{}, fmt.Errorf("gate questions require an Assistant connection")
	}
	body, err := json.Marshal(req)
	if err != nil {
		return web.AssistantGateAskResponse{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), assistantGateTimeout)
	defer cancel()
	httpReq, err := c.newRequest(ctx, http.MethodPost, "/api/assistant/gate/ask", bytes.NewReader(body))
	if err != nil {
		return web.AssistantGateAskResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.assistantGateHTTP.Do(httpReq)
	if err != nil {
		return web.AssistantGateAskResponse{}, &transportError{base: c.base, err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return web.AssistantGateAskResponse{}, decodeError(resp)
	}
	var out web.AssistantGateAskResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return web.AssistantGateAskResponse{}, err
	}
	return out, nil
}
