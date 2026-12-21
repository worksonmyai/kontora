package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func (c *Client) PluginCatalog(ticket string) (pluginwire.PluginCatalog, error) {
	path := "/api/plugins/catalog"
	if ticket != "" {
		path += "?ticket=" + url.QueryEscape(ticket)
	}
	var catalog pluginwire.PluginCatalog
	err := c.doJSON(http.MethodGet, path, nil, &catalog)
	return catalog, err
}

func (c *Client) PluginView(req pluginwire.ViewRequest) (pluginwire.ViewResponse, error) {
	var raw json.RawMessage
	if err := c.doJSON(http.MethodPost, "/api/plugins/view", req, &raw); err != nil {
		return pluginwire.ViewResponse{}, err
	}
	// Never discard an unknown control constraint before the operator inspects it.
	var model pluginwire.ViewResponse
	if err := jsonv2.Unmarshal(raw, &model, jsonv2.RejectUnknownMembers(true)); err != nil {
		return pluginwire.ViewResponse{}, fmt.Errorf("invalid plugin view response")
	}
	return model, nil
}

func (c *Client) PluginRequest(id string) (pluginwire.CommandResponse, error) {
	var result pluginwire.CommandResponse
	if !web.ValidPluginRequestID(id) {
		return result, fmt.Errorf("invalid plugin request ID")
	}
	if err := c.doJSON(http.MethodGet, "/api/plugins/requests/"+url.PathEscape(id), nil, &result); err != nil {
		return pluginwire.CommandResponse{}, err
	}
	return pluginCommandResult(id, result)
}

func (c *Client) PluginDiagnostics() (pluginwire.Diagnostics, error) {
	return pluginRead[pluginwire.Diagnostics](c, "/api/plugins/diagnostics")
}

func (c *Client) PluginHistory(q pluginwire.HistoryQuery) (pluginwire.History, error) {
	values := url.Values{}
	if q.Plugin != "" {
		values.Set("plugin", q.Plugin)
	}
	if q.TicketID != "" {
		values.Set("ticket", q.TicketID)
	}
	if q.Failures {
		values.Set("failures", "true")
	}
	if q.Limit != 0 {
		if q.Limit < 1 || q.Limit > 100 {
			return pluginwire.History{}, fmt.Errorf("--limit must be from 1 through 100")
		}
		values.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Cursor != "" {
		if !web.ValidPluginTraceID(q.Cursor) {
			return pluginwire.History{}, fmt.Errorf("invalid plugin history --cursor")
		}
		values.Set("cursor", q.Cursor)
	}
	path := "/api/plugins/history"
	if len(values) != 0 {
		path += "?" + values.Encode()
	}
	return pluginRead[pluginwire.History](c, path)
}

func IsPluginHistoryExpired(err error) bool {
	return isHTTPStatus(err, http.StatusGone)
}

func (c *Client) PluginTrace(id string) (pluginwire.Trace, error) {
	if !web.ValidPluginTraceID(id) {
		return pluginwire.Trace{}, fmt.Errorf("invalid plugin trace ID")
	}
	trace, err := pluginRead[pluginwire.Trace](c, "/api/plugins/traces/"+url.PathEscape(id))
	if err == nil && trace.TraceID != id {
		return pluginwire.Trace{}, fmt.Errorf("daemon did not return the requested plugin trace")
	}
	return trace, err
}

func (c *Client) PluginDeliveries() ([]pluginwire.DeliveryStatus, error) {
	return pluginRead[[]pluginwire.DeliveryStatus](c, "/api/plugins/deliveries")
}

func pluginRead[T any](c *Client, path string) (T, error) {
	var empty, out T
	ctx, cancel := context.WithTimeout(context.Background(), unaryRequestTimeout)
	defer cancel()
	r, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return empty, err
	}
	resp, err := doPluginRequest(c.hc, r)
	if err != nil {
		return empty, &transportError{base: c.base, err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return empty, decodeError(resp)
	}
	if err := jsonv2.UnmarshalRead(resp.Body, &out); err != nil {
		return empty, err
	}
	return out, nil
}

func (c *Client) RedeliverPlugin(subscription, eventID string) error {
	req := web.PluginRedeliveryRequest{Subscription: subscription, EventID: eventID}
	return c.changePluginDelivery("/api/plugins/redeliver", "redelivery", req)
}

func (c *Client) ResolvePluginDelivery(req web.PluginResolutionRequest) error {
	return c.changePluginDelivery("/api/plugins/resolve-delivery", "delivery resolution", req)
}

func (c *Client) changePluginDelivery(path, operation string, req interface{ Validate() error }) error {
	if err := req.Validate(); err != nil {
		return err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), unaryRequestTimeout)
	defer cancel()
	r, err := c.newRequest(ctx, http.MethodPost, path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := doPluginRequest(c.hc, r)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent {
			return nil
		}
		err = decodeError(resp)
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout {
			return err
		}
	}
	return fmt.Errorf("plugin %s outcome unknown; inspect kontora plugin deliveries before retrying: %w", operation, err)
}

// Keep credentials on the selected daemon and never replay a plugin mutation.
func doPluginRequest(client *http.Client, r *http.Request) (*http.Response, error) {
	r.GetBody = nil
	hc := *client
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return hc.Do(r)
}

func (c *Client) RunPlugin(req pluginwire.CommandRequest) (pluginwire.CommandResponse, error) {
	var result pluginwire.CommandResponse
	if !web.ValidPluginRequestID(req.RequestID) {
		return result, fmt.Errorf("invalid plugin request ID")
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute+unaryRequestTimeout)
	defer cancel()
	r, err := c.newRequest(ctx, http.MethodPost, "/api/plugins/run", &body)
	if err != nil {
		return result, err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := doPluginRequest(c.pluginCommandHTTP, r)
	if err == nil {
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusOK:
			err = jsonv2.UnmarshalRead(resp.Body, &result, json.DefaultOptionsV1(), jsontext.AllowDuplicateNames(false))
			if err == nil {
				return pluginCommandResult(req.RequestID, result)
			}
		case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout:
			return result, decodeError(resp)
		default:
			err = decodeError(resp)
		}
	}
	return pluginwire.CommandResponse{}, fmt.Errorf("plugin command outcome unknown; check request %q before retrying: %w", req.RequestID, err)
}

func pluginCommandResult(id string, result pluginwire.CommandResponse) (pluginwire.CommandResponse, error) {
	if result.RequestID == id {
		switch result.Status {
		case "complete", "failed", "uncertain":
			return result, nil
		}
	}
	return pluginwire.CommandResponse{}, fmt.Errorf("invalid plugin command response for request %q", id)
}
