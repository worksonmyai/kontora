package fixture

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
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
	op      string
	request any
	result  outcome
	err     error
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
