package remote

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

func (c *Client) TicketSources() ([]web.TicketSourceInfo, error) {
	var sources []web.TicketSourceInfo
	if err := c.scopedTicketJSON(http.MethodGet, "/api/ticket-sources", nil, &sources); err != nil {
		return nil, err
	}
	if sources == nil {
		return nil, errors.New("daemon did not return a ticket source list")
	}
	return sources, nil
}

func (c *Client) LookupTicketMetadata(req web.TicketLookupRequest) (web.TicketLookupResponse, error) {
	var out web.TicketLookupResponse
	if err := c.scopedTicketJSON(http.MethodPost, "/api/tickets/lookup", req, &out); err != nil {
		return web.TicketLookupResponse{}, err
	}
	if req.Mode == web.TicketLookupSearch && (out.Total == nil || out.Tickets == nil) {
		return web.TicketLookupResponse{}, errors.New("daemon did not return ticket lookup results")
	}
	return out, nil
}

func (c *Client) ScopedTicket(source, id string) (json.RawMessage, error) {
	if source == web.TicketLookupPrimary {
		segment, err := escapeTicketID(id)
		if err != nil {
			return nil, err
		}
		// The plural route reserves "archived" for the archive list.
		return c.scopedTicketInfo(http.MethodGet, "/api/ticket/"+segment, source, id, nil)
	}
	path, err := secondaryTicketPath(source, id)
	if err != nil {
		return nil, err
	}
	return c.scopedTicketInfo(http.MethodGet, path, source, id, nil)
}

func (c *Client) ClaimSecondaryTicket(source, id, revision string) (json.RawMessage, error) {
	path, err := secondaryTicketPath(source, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(revision) == "" {
		return nil, errors.New("reviewed revision is required")
	}
	return c.scopedTicketInfo(http.MethodPost, path+"/claim", web.TicketLookupPrimary, id, map[string]string{"revision": revision})
}

func (c *Client) ArchivePrimaryTicket(id, note string) (json.RawMessage, error) {
	var body any
	if note != "" {
		body = map[string]string{"note": note}
	}
	return c.primaryTicketAction(id, "/archive", body)
}

func (c *Client) RestorePrimaryTicket(id string) (json.RawMessage, error) {
	return c.primaryTicketAction(id, "/restore", nil)
}

func (c *Client) ReparentPrimaryTicket(id, parent string) (json.RawMessage, error) {
	if !ticket.IsSafeID(parent) {
		return nil, fmt.Errorf("invalid epic ID %q", parent)
	}
	return c.primaryTicketAction(id, "/parent", web.ParentRequest{Parent: parent})
}

func (c *Client) UnparentPrimaryTicket(id, expectedParent string) (json.RawMessage, error) {
	if !ticket.IsSafeID(expectedParent) {
		return nil, fmt.Errorf("invalid expected parent ID %q", expectedParent)
	}
	// Older daemons can ignore the body on /unparent and clear any parent.
	return c.primaryTicketAction(id, "/unparent-if", map[string]string{"expected_parent": expectedParent})
}

func secondaryTicketPath(source, id string) (string, error) {
	if source == web.TicketLookupPrimary || !ticket.IsSafeID(source) {
		return "", fmt.Errorf("invalid secondary source ID %q", source)
	}
	segment, err := escapeTicketID(id)
	if err != nil {
		return "", err
	}
	return "/api/sources/" + url.PathEscape(source) + "/tickets/" + segment, nil
}

func (c *Client) primaryTicketAction(id, suffix string, body any) (json.RawMessage, error) {
	segment, err := escapeTicketID(id)
	if err != nil {
		return nil, err
	}
	return c.scopedTicketInfo(http.MethodPost, "/api/tickets/"+segment+suffix, web.TicketLookupPrimary, id, body)
}

func (c *Client) scopedTicketInfo(method, path, source, id string, body any) (json.RawMessage, error) {
	var out json.RawMessage
	if err := c.scopedTicketJSON(method, path, body, &out); err != nil {
		return nil, err
	}
	var identity struct {
		ID     string `json:"id"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(out, &identity); err != nil {
		return nil, err
	}
	if identity.Source == "" {
		identity.Source = web.TicketLookupPrimary
	}
	if identity.ID != id || identity.Source != source {
		return nil, fmt.Errorf("daemon did not return ticket %q from source %q", id, source)
	}
	return out, nil
}

func (c *Client) scopedTicketJSON(method, path string, body, out any) error {
	// In particular, a redirect must not turn a guarded unparent into a legacy clear.
	client, httpClient := *c, *c.hc
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("redirects are disabled for scoped ticket requests")
	}
	client.hc = &httpClient
	return client.doJSON(method, path, body, out)
}
