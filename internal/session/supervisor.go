package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// SupervisorResultVersion is the epic supervisor turn protocol. It is bound to
// one activated epic invocation and is never offered to children or graph nodes.
const SupervisorResultVersion = 4

const (
	OutcomeYield    = "yield"
	maxSupervisorID = 128
	maxWatched      = 64
	maxEvidence     = 256
)

// SupervisorQuestion asks the operator for one decision that changes required work.
type SupervisorQuestion struct {
	Text           string `json:"text"`
	Recommendation string `json:"recommendation,omitempty"`
}

// SupervisorEvidence ties a complete turn to the verified combined revision.
type SupervisorEvidence struct {
	Head         string                    `json:"head"`
	Verification string                    `json:"verification"`
	Children     []SupervisorChildEvidence `json:"children"`
}

// MarshalJSON writes an empty child list as [], which the strict decoder requires.
func (e SupervisorEvidence) MarshalJSON() ([]byte, error) {
	type plain SupervisorEvidence
	if e.Children == nil {
		e.Children = []SupervisorChildEvidence{}
	}
	return json.Marshal(plain(e))
}

// SupervisorChildEvidence names either an integrated commit or a disposition.
type SupervisorChildEvidence struct {
	ID          string `json:"id"`
	Commit      string `json:"commit,omitempty"`
	Disposition string `json:"disposition,omitempty"`
}

func validateSupervisorResult(result Result) error {
	switch result.Outcome {
	case OutcomeYield, "complete", "blocked":
	default:
		return fmt.Errorf("supervisor outcome must be yield, complete or blocked")
	}
	if !validResultText(result.Summary) || strings.TrimSpace(result.Summary) == "" {
		return fmt.Errorf("summary must be nonempty UTF-8 without NUL")
	}
	if !validResultText(result.NextStep) {
		return fmt.Errorf("next_step must be UTF-8 without NUL")
	}
	if result.Verdict != "" || result.Wait != nil {
		return fmt.Errorf("supervisor results do not accept verdict or wait")
	}
	if result.Outcome != "complete" && strings.TrimSpace(result.NextStep) == "" {
		return fmt.Errorf("%s result requires next_step", result.Outcome)
	}
	if result.Outcome != OutcomeYield && (result.Question != nil || result.Children != nil) {
		return fmt.Errorf("question and children are only supported on yield results")
	}
	if result.Outcome != "complete" && result.Evidence != nil {
		return fmt.Errorf("evidence is only supported on complete results")
	}
	switch result.Outcome {
	case OutcomeYield:
		return validateYield(result)
	case "complete":
		if result.Evidence == nil {
			return fmt.Errorf("complete supervisor result requires evidence")
		}
		return validateEvidence(*result.Evidence)
	}
	return nil
}

func validateYield(result Result) error {
	if result.Question == nil && len(result.Children) == 0 {
		return fmt.Errorf("yield requires a question, watched children, or both")
	}
	if q := result.Question; q != nil {
		if !validResultText(q.Text) || strings.TrimSpace(q.Text) == "" || !validResultText(q.Recommendation) {
			return fmt.Errorf("question text must be nonblank UTF-8 without NUL")
		}
	}
	if len(result.Children) > maxWatched {
		return fmt.Errorf("yield watches at most %d children", maxWatched)
	}
	seen := make(map[string]bool, len(result.Children))
	for _, id := range result.Children {
		if !supervisorID(id) || seen[id] {
			return fmt.Errorf("watched children must be distinct ticket IDs")
		}
		seen[id] = true
	}
	return nil
}

func validateEvidence(e SupervisorEvidence) error {
	if !hexRevision(e.Head) {
		return fmt.Errorf("evidence head must be a hexadecimal commit ID")
	}
	if !validResultText(e.Verification) || strings.TrimSpace(e.Verification) == "" {
		return fmt.Errorf("evidence verification must be nonblank")
	}
	if len(e.Children) > maxEvidence {
		return fmt.Errorf("evidence lists at most %d children", maxEvidence)
	}
	seen := make(map[string]bool, len(e.Children))
	for _, c := range e.Children {
		if !supervisorID(c.ID) || seen[c.ID] {
			return fmt.Errorf("evidence children must be distinct ticket IDs")
		}
		seen[c.ID] = true
		hasCommit, hasDisposition := c.Commit != "", strings.TrimSpace(c.Disposition) != ""
		if hasCommit == hasDisposition || !validResultText(c.Disposition) {
			return fmt.Errorf("evidence for %s requires exactly one of commit or disposition", c.ID)
		}
		if hasCommit && !hexRevision(c.Commit) {
			return fmt.Errorf("evidence commit for %s must be a hexadecimal commit ID", c.ID)
		}
	}
	return nil
}

func supervisorID(id string) bool {
	return len(id) <= maxSupervisorID && safeInvocationComponent(id)
}

func hexRevision(s string) bool {
	if len(s) < 7 || len(s) > 64 {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) })
}

func supervisorResultsEqual(a, b Result) bool {
	if (a.Question == nil) != (b.Question == nil) || (a.Question != nil && *a.Question != *b.Question) {
		return false
	}
	if !slices.Equal(a.Children, b.Children) || (a.Evidence == nil) != (b.Evidence == nil) {
		return false
	}
	if a.Evidence == nil {
		return true
	}
	return a.Evidence.Head == b.Evidence.Head && a.Evidence.Verification == b.Evidence.Verification &&
		slices.Equal(a.Evidence.Children, b.Evidence.Children)
}

// decodeSupervisorField decodes the version-4 structured fields with the same
// strictness as the top-level object: no unknown, duplicate or null members.
func decodeSupervisorField(key string, raw json.RawMessage, result *Result) error {
	switch key {
	case "question":
		fields, err := strictObject(raw, "question", "text", "recommendation")
		if err != nil {
			return err
		}
		q := &SupervisorQuestion{}
		if q.Text, err = strictString(fields, "text", "question"); err != nil {
			return err
		}
		if q.Recommendation, err = strictString(fields, "recommendation", "question"); err != nil {
			return err
		}
		result.Question = q
	case "children":
		ids, err := strictStrings(raw, "children")
		if err != nil {
			return err
		}
		result.Children = ids
	case "evidence":
		fields, err := strictObject(raw, "evidence", "head", "verification", "children")
		if err != nil {
			return err
		}
		e := &SupervisorEvidence{}
		if e.Head, err = strictString(fields, "head", "evidence"); err != nil {
			return err
		}
		if e.Verification, err = strictString(fields, "verification", "evidence"); err != nil {
			return err
		}
		if e.Children, err = decodeChildEvidence(fields["children"]); err != nil {
			return err
		}
		result.Evidence = e
	}
	return nil
}

func decodeChildEvidence(raw json.RawMessage) ([]SupervisorChildEvidence, error) {
	if raw == nil {
		return nil, fmt.Errorf("evidence requires children")
	}
	var items []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
		return nil, fmt.Errorf("evidence children must be an array")
	}
	out := make([]SupervisorChildEvidence, 0, len(items))
	for _, item := range items {
		fields, err := strictObject(item, "evidence child", "id", "commit", "disposition")
		if err != nil {
			return nil, err
		}
		var c SupervisorChildEvidence
		if c.ID, err = strictString(fields, "id", "evidence child"); err != nil {
			return nil, err
		}
		if c.Commit, err = strictString(fields, "commit", "evidence child"); err != nil {
			return nil, err
		}
		if c.Disposition, err = strictString(fields, "disposition", "evidence child"); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func strictObject(raw json.RawMessage, name string, allowed ...string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("%s must be a JSON object", name)
	}
	fields := make(map[string]json.RawMessage, len(allowed))
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || !slices.Contains(allowed, key) {
			return nil, fmt.Errorf("unknown %s field %q", name, token)
		}
		if _, dup := fields[key]; dup {
			return nil, fmt.Errorf("duplicate %s field %q", name, key)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, fmt.Errorf("decoding %s %s: %w", name, key, err)
		}
		fields[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("closing %s object: %w", name, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after %s object", name)
	}
	return fields, nil
}

func strictString(fields map[string]json.RawMessage, key, name string) (string, error) {
	raw, ok := fields[key]
	if !ok {
		return "", nil
	}
	return decodeStrictString(raw, name+" "+key)
}

func decodeStrictString(raw json.RawMessage, name string) (string, error) {
	if len(raw) == 0 || raw[0] != '"' || !validJSONUnicode(raw) {
		return "", fmt.Errorf("%s must be a valid Unicode string", name)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !validResultText(value) {
		return "", fmt.Errorf("%s must be UTF-8 without NUL", name)
	}
	return value, nil
}

func strictStrings(raw json.RawMessage, name string) ([]string, error) {
	var items []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
		return nil, fmt.Errorf("%s must be an array of strings", name)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		value, err := decodeStrictString(item, name)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}
