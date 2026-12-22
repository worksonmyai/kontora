package fixture

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type entry struct {
	Op      string          `json:"op"`
	Request json.RawMessage `json:"request"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

type expectation struct {
	op       string
	request  any
	readKeys []string
	result   outcome
	err      error
}

type outcome struct {
	http       httpResult
	exec       lua.ExecResult
	host       json.RawMessage
	acceptance pluginwire.EventAcceptance
}

func parseExpectations(raw json.RawMessage, version, offset int) ([]expectation, error) {
	if raw == nil {
		return nil, nil
	}
	if !hasKind(raw, '[') {
		return nil, errors.New("expect must be an array")
	}
	var entries []json.RawMessage
	if err := jsonv2.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("expect: %w", err)
	}
	expected := make([]expectation, len(entries))
	for i, raw := range entries {
		e, err := parseExpectation(raw, version, offset+i+1)
		if err != nil {
			return nil, fmt.Errorf("fixture expectation %d: %w", i+1, err)
		}
		expected[i] = e
	}
	return expected, nil
}

func parseExpectation(raw json.RawMessage, version, index int) (expectation, error) {
	var e entry
	if !hasKind(raw, '{') {
		return expectation{}, errors.New("entry must be an object")
	}
	if err := jsonv2.Unmarshal(raw, &e, jsonv2.RejectUnknownMembers(true)); err != nil {
		return expectation{}, err
	}
	specs := operations
	if version == 2 {
		specs = packageOperations
	}
	spec, known := specs[e.Op]
	def, resource := pluginwire.LookupResource(e.Op)
	if !known && !resource {
		return expectation{}, errors.New("op must name a supported operation")
	}
	if (e.Result == nil) == (e.Error == nil) {
		return expectation{}, fmt.Errorf("%s requires exactly one of result or error", e.Op)
	}
	object, err := e.requestObject(version, index)
	if err != nil {
		return expectation{}, fmt.Errorf("%s request: %w", e.Op, err)
	}
	// Single-call fixtures also accept package writes with a top-level request ID.
	_, hasID := object["request_id"]
	if !known || def.Mutation && hasID {
		err = e.validateResourceRequest(def, version)
		spec.result = resourceResult
	} else {
		err = e.validateHostRequest(object, spec.request, version)
	}
	if err != nil {
		return expectation{}, fmt.Errorf("%s request: %w", e.Op, err)
	}
	expected := expectation{op: e.Op, request: object}
	if e.Error != nil {
		if (resource || e.Op == "events.emit") && hasKind(e.Error, '{') {
			expected.err, err = parseResourceError(e.Error)
			if err != nil {
				return expectation{}, fmt.Errorf("%s error: %w", e.Op, err)
			}
			return expected, nil
		}
		var message string
		if err := jsonv2.Unmarshal(e.Error, &message); err != nil || message == "" {
			return expectation{}, fmt.Errorf("%s error must be a nonempty string", e.Op)
		}
		expected.err = errors.New(message)
		if e.Op == "http.request" {
			expected.err = httpFailure(message, "transport failed")
			if expected.err == nil {
				return expectation{}, errors.New("http.request error must name a supported transport failure")
			}
		}
		return expected, nil
	}
	expected.result, err = spec.result(e.Result)
	if err == nil && version == 2 && resource {
		err = def.ValidateResponse(e.Result)
		if err == nil && (e.Op == "tickets.get" || e.Op == "tickets.query" || e.Op == "tickets.list") {
			expected.readKeys, err = e.validateTicketRead()
		}
	}
	if err != nil {
		return expectation{}, fmt.Errorf("%s result: %w", e.Op, err)
	}
	return expected, nil
}

func (e *entry) requestObject(version, index int) (map[string]any, error) {
	req, err := decodeShape(e.Request)
	object, ok := req.(map[string]any)
	if err != nil || !ok {
		return nil, errors.New("must be a JSON object")
	}
	if e.Op == "tickets.create" {
		_, wrapped := object["request"]
		if wrapped && version == 2 {
			return nil, errors.New(`unknown field "request": give ticket fields directly`)
		}
		if _, supplied := object["request_id"]; !wrapped && !supplied {
			object["request_id"] = ticketRequestID(index)
			e.Request, err = json.Marshal(object)
		}
	}
	return object, err
}

func (e entry) validateHostRequest(object map[string]any, fields []field, version int) error {
	if version == 2 {
		switch e.Op {
		case "events.emit":
			var req pluginwire.EmitRequest
			if err := jsonv2.Unmarshal(e.Request, &req, jsonv2.RejectUnknownMembers(true)); err != nil {
				return err
			}
			return req.Validate()
		case "http.request":
			if _, named := object["provider"]; named {
				fields = []field{required("provider", is[string]), required("path", is[string]), required("method", is[string]), required("headers", envObject), required("body", is[string])}
			}
		case "exec":
			if _, named := object["profile"]; named {
				fields = []field{required("profile", is[string]), required("args", listOf[string])}
			}
		}
	}
	return validateFields(object, fields...)
}

func (e entry) validateResourceRequest(def pluginwire.ResourceDefinition, version int) error {
	if err := lua.ValidateResourceRequest(e.Op, e.Request); err != nil {
		return err
	}
	if def.Records() {
		return def.ValidateRequest(e.Request)
	}
	if def.Mutation {
		if _, err := pluginwire.DecodeResourceWrite(e.Op, e.Request); err != nil {
			return err
		}
	}
	if version == 2 {
		return def.ValidateRequest(e.Request)
	}
	return nil
}

// An offline host has no catalog. It can still enforce that projections are
// explicit, and that keys used only for filtering or sorting stay out of rows.
func (e entry) validateTicketRead() ([]string, error) {
	var req pluginwire.QueryTicketsRequest
	if err := jsonv2.Unmarshal(e.Request, &req); err != nil {
		return nil, err
	}
	if req.Active() && (req.Source != "" && req.Source != "primary" || len(req.Keys()) == 0) {
		return nil, errors.New("select ticket fields on the primary source")
	}
	var page pluginwire.TicketPage
	var err error
	switch e.Op {
	case "tickets.get":
		page.Tickets = make([]pluginwire.TicketInfo, 1)
		err = jsonv2.Unmarshal(e.Result, &page.Tickets[0])
	case "tickets.list":
		err = jsonv2.Unmarshal(e.Result, &page.Tickets)
	default:
		err = jsonv2.Unmarshal(e.Result, &page)
	}
	if err != nil {
		return nil, err
	}
	for _, row := range page.Tickets {
		for key := range row.Fields {
			if !slices.Contains(req.Fields, key) || row.Source != "" && row.Source != "primary" {
				return nil, fmt.Errorf("unselected ticket field %q", key)
			}
		}
	}
	return req.Keys(), nil
}

// A sequence has no installed instance, but even offline a successful patch
// must target one owner and have the exact grant for every changed field.
func (e expectation) validateFieldGrants(grants []string) error {
	if def, ok := pluginwire.LookupResource(e.op); ok && def.Records() {
		return e.validateRecordGrants(def, grants)
	}
	for _, key := range e.readKeys {
		if !slices.Contains(grants, "tickets.read") || !slices.Contains(grants, "tickets.fields.read:"+key) {
			return fmt.Errorf("%s requires tickets.read and tickets.fields.read:%s", e.op, key)
		}
	}
	if e.op == "tickets.patch_fields" && e.err == nil {
		return e.validatePatchGrants(grants)
	}
	return nil
}

func (e expectation) validateRecordGrants(def pluginwire.ResourceDefinition, grants []string) error {
	allowed := make(map[string]bool, len(grants))
	for _, grant := range grants {
		allowed[grant] = true
	}
	request, err := json.Marshal(e.request)
	if err != nil {
		return err
	}
	if err := def.ValidateReadOptions(request, allowed); err != nil {
		return err
	}
	if e.err == nil && !def.Mutation && !allowed["tickets.read"] {
		return e.validateNoRecordTickets(def)
	}
	return nil
}

func (e expectation) validateNoRecordTickets(def pluginwire.ResourceDefinition) error {
	var err error
	var page pluginwire.RecordPage
	if def.Name == "records.query" {
		err = jsonv2.Unmarshal(e.result.host, &page)
	} else {
		page.Records = make([]pluginwire.RecordInfo, 1)
		err = jsonv2.Unmarshal(e.result.host, &page.Records[0])
	}
	if err != nil {
		return err
	}
	for _, r := range page.Records {
		if len(r.Tickets) != 0 {
			return fmt.Errorf("%s returns ticket references only with tickets.read", def.Name)
		}
	}
	return nil
}

func (e expectation) validatePatchGrants(grants []string) error {
	if !slices.Contains(grants, "tickets.write") {
		return errors.New("tickets.patch_fields requires tickets.write")
	}
	req := e.request.(map[string]any)
	set, _ := req["set"].(map[string]any)
	unset, _ := req["unset"].([]any)
	keys := slices.Sorted(maps.Keys(set))
	for _, key := range unset {
		keys = append(keys, key.(string)) // Already validated by DecodeResourceWrite.
	}
	var owner string
	for _, key := range keys {
		instance, _, _ := strings.Cut(key, "/")
		if owner != "" && instance != owner {
			return errors.New("tickets.patch_fields must target a single owner")
		}
		owner = instance
		if !slices.Contains(grants, "tickets.fields.write:"+key) {
			return fmt.Errorf("tickets.patch_fields requires tickets.fields.write:%s", key)
		}
	}
	return nil
}

func (f *Fixture) match(op string, request any) (outcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed != nil {
		return outcome{}, f.failed
	}
	if f.next == len(f.expect) {
		f.failed = fmt.Errorf("fixture expectation %d: unexpected %s after end of transcript", f.next+1, op)
		return outcome{}, f.failed
	}
	e := f.expect[f.next]
	if op != e.op {
		f.failed = fmt.Errorf("fixture expectation %d (%s): got %s", f.next+1, e.op, op)
		return outcome{}, f.failed
	}
	data, err := jsonv2.Marshal(request)
	if err == nil {
		var actual any
		actual, err = decodeShape(data)
		if err == nil && reflect.DeepEqual(e.request, actual) {
			f.next++
			return e.result, e.err
		}
	}
	// Requests and encoding errors can contain credentials. Report only the operation and index.
	f.failed = fmt.Errorf("fixture expectation %d (%s): request did not match", f.next+1, op)
	return outcome{}, f.failed
}

func decodeShape(raw []byte) (any, error) {
	// Nonempty input is valid JSON from the fixture decoder or a marshaled request.
	// Preserve number spelling so 1 and 1.0 do not match.
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value any
	err := d.Decode(&value)
	return value, err
}

func hasKind(raw json.RawMessage, kind jsontext.Kind) bool {
	return raw.Kind() == kind
}

type operation struct {
	request []field
	result  func(json.RawMessage) (outcome, error)
}

var operations = map[string]operation{
	"http.request": {[]field{
		required("method", is[string]), required("url", is[string]), required("host", is[string]),
		required("headers", stringLists), required("body", is[string]),
	}, parseHTTPResult},
	"exec": {[]field{
		required("cmd", command), required("dir", is[string]), required("env", envObject),
		required("stdin", is[string]), required("timeout", duration), required("stdout_tail", intRange(0, 1<<20)),
	}, parseExecResult},
	"tickets.get":    {[]field{required("id", is[string])}, objectResult},
	"tickets.list":   {[]field{required("options", is[map[string]any])}, listResult},
	"tickets.create": {[]field{required("request", is[map[string]any])}, objectResult},
	"tickets.note":   {[]field{required("id", is[string]), required("body", is[string])}, voidResult},
	"tickets.move":   {[]field{required("id", is[string]), required("status", is[string])}, voidResult},
	"tickets.run":    {[]field{required("id", is[string])}, voidResult},
	"automations.run": {[]field{
		required("key", is[string]), required("options", automationOptions),
	}, objectResult},
}

var packageOperations = map[string]operation{
	"events.emit":  {result: parseEventAcceptance},
	"http.request": operations["http.request"],
	"exec":         operations["exec"],
}

type field struct {
	name     string
	optional bool
	valid    func(any) bool
}

func required(name string, valid func(any) bool) field {
	return field{name: name, valid: valid}
}

func validateFields(value any, fields ...field) error {
	object, ok := value.(map[string]any)
	if !ok {
		return errors.New("must be a JSON object")
	}
	seen := 0
	for _, field := range fields {
		item, found := object[field.name]
		if !found {
			if field.optional {
				continue
			}
			return fmt.Errorf("missing field %q", field.name)
		}
		if !field.valid(item) {
			return fmt.Errorf("invalid field %q", field.name)
		}
		seen++
	}
	if seen != len(object) {
		return errors.New("contains an unknown field")
	}
	return nil
}

func is[T any](value any) bool {
	_, ok := value.(T)
	return ok
}

func listOf[T any](value any) bool {
	list, ok := value.([]any)
	if !ok {
		return false
	}
	for _, item := range list {
		if !is[T](item) {
			return false
		}
	}
	return true
}

func intRange(lo, hi int) func(any) bool {
	return func(value any) bool {
		literal, ok := value.(json.Number)
		if !ok {
			return false
		}
		n, err := strconv.Atoi(string(literal))
		return err == nil && lo <= n && n <= hi
	}
}

func command(value any) bool {
	return listOf[string](value) && len(value.([]any)) > 0 && value.([]any)[0] != ""
}

func duration(value any) bool {
	text, ok := value.(string)
	d, err := time.ParseDuration(text)
	return ok && err == nil && d >= 0 && d.String() == text
}

func envObject(value any) bool {
	object, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for key, item := range object {
		value, ok := item.(string)
		if !ok || key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, '\x00') {
			return false
		}
	}
	return true
}

func parseEnv(raw json.RawMessage) (map[string]string, error) {
	if raw == nil {
		return nil, nil
	}
	if value, err := decodeShape(raw); err != nil || !envObject(value) {
		return nil, errors.New("env names must be nonempty and contain no '=' or NUL bytes; values must be strings without NUL bytes")
	}
	var env map[string]string
	err := jsonv2.Unmarshal(raw, &env)
	return env, err
}

func automationOptions(value any) bool {
	return validateFields(value,
		field{name: "request_id", optional: true, valid: is[string]},
		field{name: "input", optional: true, valid: func(any) bool { return true }},
	) == nil
}

func objectResult(raw json.RawMessage) (outcome, error) {
	if !hasKind(raw, '{') {
		return outcome{}, errors.New("must be an object")
	}
	return outcome{host: raw}, lua.ValidateJSONValue(raw)
}

func listResult(raw json.RawMessage) (outcome, error) {
	value, err := decodeShape(raw)
	if err != nil || !listOf[map[string]any](value) {
		return outcome{}, errors.New("must be an array of objects")
	}
	return outcome{host: raw}, lua.ValidateJSONValue(raw)
}

func voidResult(raw json.RawMessage) (outcome, error) {
	if !hasKind(raw, 'n') {
		return outcome{}, errors.New("must be null")
	}
	return outcome{}, nil
}
