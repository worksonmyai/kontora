package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/ticket"
)

// TemplateTicketRequest asks the daemon to resolve a ticket from a template.
// The template renders the title and description, so neither is accepted.
// PreviewToken is required by creation and ignored by preview.
type TemplateTicketRequest struct {
	Template       string                     `json:"template"`
	Path           string                     `json:"path,omitempty"`
	Pipeline       string                     `json:"pipeline,omitempty"`
	Agent          string                     `json:"agent,omitempty"`
	Status         string                     `json:"status,omitempty"`
	Parent         string                     `json:"parent,omitempty"`
	Inputs         map[string]json.RawMessage `json:"inputs,omitempty"`
	Fields         map[string]any             `json:"fields,omitempty"`
	SchemaRevision string                     `json:"schema_revision,omitempty"`
	PreviewToken   string                     `json:"preview_token,omitempty"`
}

// TemplateCheckout names the input that selects the ticket's checkout.
type TemplateCheckout struct {
	Input  string `json:"input"`
	Kind   string `json:"kind"`
	Target string `json:"target"`
}

// TemplateTicketPreview is the ticket the daemon would create. Blockers
// prevent creation at the requested status; the token is empty while any
// remain. The token binds a confirmation to the board, the configuration
// revision and every resolved field. It grants no permission.
type TemplateTicketPreview struct {
	Template       string             `json:"template"`
	Title          string             `json:"title"`
	Body           string             `json:"body"`
	Pipeline       string             `json:"pipeline"`
	Agent          string             `json:"agent,omitempty"`
	Status         string             `json:"status"`
	Path           string             `json:"path"`
	Project        string             `json:"project,omitempty"`
	Branch         string             `json:"branch,omitempty"`
	BaseBranch     string             `json:"base_branch,omitempty"`
	Parent         string             `json:"parent,omitempty"`
	Checkout       *TemplateCheckout  `json:"checkout,omitempty"`
	Host           string             `json:"host"`
	Instance       string             `json:"instance,omitempty"`
	Board          string             `json:"board"`
	ConfigRevision int64              `json:"config_revision"`
	Inputs         ticket.InputValues `json:"inputs"`
	Fields         map[string]any     `json:"fields,omitempty"`
	SchemaRevision string             `json:"schema_revision,omitempty"`
	Pushes         bool               `json:"pushes"`
	Warnings       []string           `json:"warnings"`
	Blockers       []string           `json:"blockers"`
	PreviewToken   string             `json:"preview_token,omitempty"`
}

// TemplateTicketService previews and creates template tickets. Creation
// rechecks the preview and refuses a changed one with ErrInvalidState.
type TemplateTicketService interface {
	PreviewTemplateTicket(context.Context, TemplateTicketRequest) (TemplateTicketPreview, error)
	CreateTemplateTicket(context.Context, TemplateTicketRequest) (TicketInfo, error)
}

const templateRequestLimit = 1 << 20

func (s *Server) handleTemplatePreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, req, ok := s.templateRequest(w, r)
	if !ok {
		return
	}
	preview, err := svc.PreviewTemplateTicket(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleTemplateCreate(w http.ResponseWriter, r *http.Request) {
	svc, req, ok := s.templateRequest(w, r)
	if !ok {
		return
	}
	if req.PreviewToken == "" {
		writeJSONError(w, http.StatusBadRequest, "preview_token is required; preview the ticket first")
		return
	}
	info, err := svc.CreateTemplateTicket(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

func (s *Server) templateRequest(w http.ResponseWriter, r *http.Request) (TemplateTicketService, TemplateTicketRequest, bool) {
	var req TemplateTicketRequest
	svc, ok := s.svc.(TemplateTicketService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "template tickets require the daemon")
		return nil, req, false
	}
	var err error
	if strings.HasSuffix(r.Pattern, "/with-fields") {
		err = decodeCreationWithFields(w, r, &req, &req.Fields, &req.SchemaRevision)
		if err == nil {
			err = req.validate()
		}
	} else {
		err = DecodeTemplateTicketRequest(http.MaxBytesReader(w, r.Body, templateRequestLimit), &req)
	}
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return nil, req, false
	}
	return svc, req, true
}

// DecodeTemplateTicketRequest refuses unknown fields, repeated keys and the
// fields a template renders itself.
func DecodeTemplateTicketRequest(body io.Reader, req *TemplateTicketRequest) error {
	data, err := io.ReadAll(body)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return fmt.Errorf("request body exceeds %d bytes", templateRequestLimit)
	}
	if err != nil || !utf8.Valid(data) {
		return errors.New("invalid JSON body")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil || probe == nil {
		return errors.New("expected a JSON object")
	}
	for key := range probe {
		if strings.EqualFold(key, "fields") || strings.EqualFold(key, "schema_revision") {
			return errors.New("ticket fields require direct creation with /with-fields")
		}
	}
	for _, field := range []string{"title", "body", "description", "kind", "branch", "base_branch", "scheduled_at"} {
		if _, ok := probe[field]; ok {
			return fmt.Errorf("%s cannot be set on a template ticket; the template and its inputs decide it", field)
		}
	}
	if err := rejectDuplicateKeys(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(req); err != nil {
		return fmt.Errorf("invalid template request: %v", err)
	}
	return req.validate()
}

func (req TemplateTicketRequest) validate() error {
	if strings.TrimSpace(req.Template) == "" {
		return errors.New("template is required")
	}
	if containsNewline(req.Template) || containsNewline(req.Path) || containsNewline(req.Pipeline) ||
		containsNewline(req.Agent) || containsNewline(req.Status) || containsNewline(req.Parent) {
		return errors.New("fields must not contain newlines")
	}
	if req.Status != "" && req.Status != "todo" && req.Status != "open" {
		return errors.New("status must be 'todo' or 'open'")
	}
	return nil
}

// rejectDuplicateKeys walks every object, including input values. A repeated
// key would otherwise let the last value win without notice.
func rejectDuplicateKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var walk func(path string) error
	walk = func(path string) error {
		token, err := decoder.Token()
		if err != nil {
			return errors.New("invalid JSON body")
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return errors.New("invalid JSON body")
				}
				key, _ := keyToken.(string)
				if seen[key] {
					return fmt.Errorf("duplicate key %s", strings.TrimPrefix(path+"."+key, "."))
				}
				seen[key] = true
				if err := walk(path + "." + key); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
		case json.Delim('['):
			for decoder.More() {
				if err := walk(path + "[]"); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
		}
		if err != nil {
			return errors.New("invalid JSON body")
		}
		return nil
	}
	return walk("")
}
