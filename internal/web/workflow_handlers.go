package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Reject duplicate and case-folded keys before decoding the workflow identity.
func decodeWorkflowRelease(w http.ResponseWriter, r *http.Request, out any, required []string, optionalText ...string) error {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return errors.New("request body exceeds 64 KiB")
	}
	if err != nil || !utf8.Valid(data) {
		return fmt.Errorf("invalid workflow JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return fmt.Errorf("expected a workflow object")
	}
	allowed := make(map[string]bool, len(required)+len(optionalText))
	for _, field := range required {
		allowed[field] = true
	}
	for _, field := range optionalText {
		allowed[field] = false
	}
	seen := make(map[string]bool, len(allowed))
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		isRequired, known := allowed[key]
		if err != nil || !ok || !known || seen[key] {
			return fmt.Errorf("unknown or duplicate workflow field")
		}
		seen[key] = true
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("invalid workflow field %s", key)
		}
		if len(raw) > 0 && raw[0] == '"' {
			var value string
			if json.Unmarshal(raw, &value) != nil || strings.ContainsRune(value, 0) || !workflowReleaseUnicode(raw) || (!isRequired && value == "") {
				return fmt.Errorf("invalid workflow field %s", key)
			}
		} else if !isRequired {
			return fmt.Errorf("invalid workflow field %s", key)
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return fmt.Errorf("expected a workflow object")
	}
	for _, field := range required {
		if !seen[field] {
			return fmt.Errorf("missing workflow field %s", field)
		}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one workflow object")
	}
	return json.Unmarshal(data, out)
}

// JSON syntax has already been checked. Reject unpaired UTF-16 escapes instead
// of letting encoding/json silently replace part of an idempotency payload.
func workflowReleaseUnicode(raw []byte) bool {
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		n, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if n >= 0xdc00 && n <= 0xdfff {
			return false
		}
		if n < 0xd800 || n > 0xdbff {
			continue
		}
		if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

func (s *Server) handleWorkflowRelease(w http.ResponseWriter, r *http.Request) {
	var req WorkflowReleaseRequest
	if err := decodeWorkflowRelease(w, r, &req, []string{"execution_id", "wait_id", "revision", "request_id", "reason"}, "port"); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Operator, _ = OperatorIdentity(r.Context())
	svc, ok := s.svc.(WorkflowReleaseService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "workflow release requires the daemon")
		return
	}
	receipt, err := svc.WorkflowRelease(r.PathValue("id"), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, receipt)
}

func (s *Server) handleDeploymentRelease(w http.ResponseWriter, r *http.Request) {
	var req DeploymentReleaseRequest
	if err := decodeWorkflowRelease(w, r, &req, []string{"repository", "environment", "commit", "event_id"}); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := req.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Operator, _ = OperatorIdentity(r.Context())
	svc, ok := s.svc.(WorkflowReleaseService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "deployment release requires the daemon")
		return
	}
	receipt, err := svc.DeploymentRelease(req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, receipt)
}

func (s *Server) handleWorkflowRestart(w http.ResponseWriter, r *http.Request) {
	s.handleAction(w, r, s.svc.WorkflowRestart)
}

func (s *Server) handleWorkflowRestartPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	nodes := r.URL.Query()["node"]
	if len(nodes) != 1 || nodes[0] == "" {
		writeJSONError(w, http.StatusBadRequest, "exactly one nonempty node is required")
		return
	}
	svc, ok := s.svc.(WorkflowRestartFromService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "workflow restart from a node requires the daemon")
		return
	}
	preview, err := svc.WorkflowRestartPreview(r.PathValue("id"), nodes[0])
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

// The selected-node restart has its own path: an older daemon would ignore a
// body on the entry-restart route and restart at entry.
func (s *Server) handleWorkflowRestartFrom(w http.ResponseWriter, r *http.Request) {
	var req WorkflowRestartFromRequest
	if err := decodeWorkflowRelease(w, r, &req, []string{"node", "preview_token"}); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Node == "" || req.PreviewToken == "" {
		writeJSONError(w, http.StatusBadRequest, "node and preview_token must not be empty")
		return
	}
	svc, ok := s.svc.(WorkflowRestartFromService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "workflow restart from a node requires the daemon")
		return
	}
	info, err := svc.WorkflowRestartFrom(r.PathValue("id"), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleWorkflowRecover(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ExecutionID string `json:"execution_id"`
		Revision    uint64 `json:"revision"`
	}
	if err := decodeWorkflowRelease(w, r, &body, []string{"execution_id", "revision"}); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.ExecutionID == "" {
		writeJSONError(w, http.StatusBadRequest, "execution_id must not be empty")
		return
	}
	s.handleAction(w, r, func(id string) error { return s.svc.WorkflowRecover(id, body.ExecutionID, body.Revision) })
}
