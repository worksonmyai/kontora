package pluginwire

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func ValidateRequestID(id string) error {
	if len(id) > 128 || strings.TrimSpace(id) == "" || strings.ContainsAny(id, "\r\n\x00") {
		return &ResourceError{Code: "invalid", Message: "request_id must contain 1 to 128 bytes"}
	}
	return nil
}

type ResourceWrite struct {
	ID        string                     `json:"id"`
	Source    string                     `json:"source"`
	Revision  string                     `json:"revision"`
	RequestID string                     `json:"request_id"`
	Options   map[string]json.RawMessage `json:",embed"`
	Note      NoteRequest                `json:"-"`
}

// The host supplies any generated creation ID before this check.
func DecodeResourceWrite(op string, input json.RawMessage) (ResourceWrite, error) {
	var r ResourceWrite
	def, ok := LookupResource(op)
	if !ok || !def.Mutation || def.Records() {
		return r, errors.New("unknown resource write")
	}
	if op == "tickets.create" {
		r.Source = "primary"
	}
	if err := jsonv2.Unmarshal(input, &r); err != nil {
		return r, err
	}
	if err := ValidateRequestID(r.RequestID); err != nil {
		return r, err
	}
	if r.Source == "" {
		return r, errors.New("source is required")
	}
	if r.Source != "primary" {
		return r, &ResourceError{Code: "denied", Message: "secondary sources are read-only"}
	}
	if op == "tickets.create" {
		if r.ID != "" || r.Revision != "" {
			return r, errors.New("creation does not accept id or revision")
		}
	} else if strings.TrimSpace(r.ID) == "" || strings.TrimSpace(r.Revision) == "" {
		return r, errors.New("id and revision are required")
	} else if !strings.HasPrefix(op, "automations.") && !ticket.IsSafeID(r.ID) {
		return r, errors.New("invalid ticket id")
	}
	for name, raw := range r.Options {
		if raw.Kind() == 'n' {
			return r, fmt.Errorf("%s cannot be null", name)
		}
	}
	// The daemon can use a wider request type internally. Only fields in the
	// plugin contract may reach that handler.
	request, err := def.decodeRequest(input)
	if err != nil {
		return r, err
	}
	if note, ok := request.(*NoteRequest); ok {
		r.Note = *note
		if _, present := r.Options["body"]; present {
			if _, present := r.Options["text"]; present {
				return r, errors.New("body and text cannot be combined")
			}
			r.Note.Text = r.Note.Body
		}
		if strings.TrimSpace(r.Note.Text) == "" {
			return r, errors.New("a note body is required")
		}
	}
	return r, nil
}

func (r ResourceWrite) DecodeOptions(options any) error {
	data, err := jsonv2.Marshal(r.Options)
	if err != nil {
		return err
	}
	return jsonv2.Unmarshal(data, options, jsonv2.RejectUnknownMembers(true))
}

type ResourceDefinition struct {
	Name        string
	Grant       string
	NarrowGrant string
	Request     reflect.Type
	Response    reflect.Type
	Mutation    bool
	Nullable    bool
}

func (d ResourceDefinition) decodeRequest(input json.RawMessage) (any, error) {
	if input.Kind() != '{' {
		return nil, errors.New("expected a request object")
	}
	request := reflect.New(d.Request).Interface()
	if err := jsonv2.Unmarshal(input, request, jsonv2.RejectUnknownMembers(true)); err != nil {
		if errors.Is(err, jsonv2.ErrUnknownName) {
			return nil, fmt.Errorf("unknown field: %w", err)
		}
		return nil, err
	}
	if r, ok := request.(interface{ validate() error }); ok {
		if err := r.validate(); err != nil {
			return nil, err
		}
	}
	return request, nil
}

func (d ResourceDefinition) ValidateRequest(input json.RawMessage) error {
	return d.ValidateReadOptions(input, nil)
}

// ValidateReadOptions lets the parent worker check dynamic read permissions
// against the package's effective grants, including for offline hosts. Record
// writes use it too, because their static grant does not name a collection.
func (d ResourceDefinition) ValidateReadOptions(input json.RawMessage, allowed map[string]bool) error {
	request, err := d.decodeRequest(input)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := jsonv2.Unmarshal(input, &fields); err != nil {
		return err
	}
	for _, field := range reflect.VisibleFields(d.Request) {
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" { // Embedded request; its promoted fields are checked below.
			continue
		}
		value, present := fields[name]
		if !present && options == "" {
			return fmt.Errorf("missing field %q", name)
		}
		if present && value.Kind() == 'n' {
			return fmt.Errorf("%s cannot be null", name)
		}
	}
	if collection, tickets, ok := recordAccess(request); ok && allowed != nil {
		if !allowed[d.Grant+":"+collection] || tickets && !allowed["tickets.read"] {
			return &ResourceError{Code: "denied", Message: d.Name + ": collection or ticket permission denied"}
		}
	} else if allowed != nil {
		var keys []string
		switch r := request.(type) {
		case *GetTicketRequest:
			keys = r.Fields
		case *QueryTicketsRequest:
			keys = r.Keys()
		}
		for _, key := range keys {
			if !allowed["tickets.fields.read:"+key] {
				return &ResourceError{Code: "denied", Message: "ticket field permission denied"}
			}
		}
	}
	if r, ok := request.(*RunRequest); ok {
		if r.InvocationID == "" && (r.Stage == "" || r.Run == nil || *r.Run < 0) || r.InvocationID != "" && (r.Stage != "" || r.Run != nil) {
			return errors.New("provide either invocation_id or stage and a nonnegative run")
		}
	}
	return nil
}

// Fixtures can omit unused response fields, but a supplied field must match
// the daemon's type. The JSON decoder otherwise accepts null for every type.
func (d ResourceDefinition) ValidateResponse(data json.RawMessage) error {
	return jsonv2.Unmarshal(data, reflect.New(d.Response).Interface(), jsonv2.RejectUnknownMembers(true), jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(d.checkNull)))
}

func (d ResourceDefinition) checkNull(dec *jsontext.Decoder, dst any) error {
	if dec.PeekKind() != 'n' {
		return errors.ErrUnsupported
	}
	t := reflect.TypeOf(dst).Elem()
	if t.Kind() == reflect.Interface || t == reflect.TypeFor[JSONNull]() || dec.StackDepth() == 0 && d.Nullable {
		return errors.ErrUnsupported
	}
	// StackPointer identifies the pending field after its name was read. For
	// an array it still points at the previous value, not the next element.
	if kind, _ := dec.StackIndex(dec.StackDepth()); kind == '{' && d.nullableResponseField(dec.StackPointer()) {
		return errors.ErrUnsupported
	}
	return errors.New("unexpected null")
}

// NullableField reports whether a typed field can contain JSON null. Omission
// (Lua nil) and an explicit null (k.json.null) are independent of each other.
func NullableField(f reflect.StructField) bool {
	return f.Tag.Get("nullable") == "true"
}

// Resolve the full path: e.g. WorkflowWaits.wait can be null, but
// GraphExecution.wait is omitted when there is no wait.
func (d ResourceDefinition) nullableResponseField(path jsontext.Pointer) bool {
	t := d.Response
	nullable := false
fields:
	for key := range path.Tokens() {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
			t, nullable = t.Elem(), false
			continue
		}
		if t.Kind() == reflect.Struct {
			for f := range t.Fields() {
				if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == key {
					t, nullable = f.Type, NullableField(f)
					continue fields
				}
			}
		}
		return false
	}
	return nullable
}

func (d ResourceDefinition) Granted(allowed map[string]bool) bool {
	anyScoped := func(prefix string) bool {
		for grant, enabled := range allowed {
			if enabled && strings.HasPrefix(grant, prefix+":") && ValidPermission(grant) {
				return true
			}
		}
		return false
	}
	// The worker can reject callers with no scoped grant up front. The daemon
	// checks ownership and the exact ticket fields or collection.
	if d.Name == "tickets.patch_fields" {
		return allowed[d.Grant] && anyScoped("tickets.fields.write")
	}
	if d.Records() {
		return anyScoped(d.Grant)
	}
	return d.Grant != "" && (allowed[d.Grant] || d.NarrowGrant != "" && allowed[d.NarrowGrant])
}

// Views render snapshots. New callback kinds must opt in to live board access.
func (d ResourceDefinition) AllowsCallback(kind string) bool {
	switch kind {
	case "action", "probe", "deliver", "event", "doctor", "hook", "subscription", "schedule", "command":
		return d.Name != ""
	default:
		return false
	}
}

func read[Req, Res any](name, grant string) ResourceDefinition {
	return ResourceDefinition{Name: name, Grant: grant, Request: reflect.TypeFor[Req](), Response: reflect.TypeFor[Res]()}
}

func write[Req, Res any](name, grant, narrow string) ResourceDefinition {
	d := read[Req, Res](name, grant)
	d.Mutation, d.NarrowGrant = true, narrow
	return d
}

var resourceDefinitions = []ResourceDefinition{
	read[GetTicketRequest, TicketInfo]("tickets.get", "tickets.read"),
	read[ListTicketsRequest, []TicketInfo]("tickets.list", "tickets.read"),
	read[QueryTicketsRequest, TicketPage]("tickets.query", "tickets.read"),
	write[CreateTicketRequest, TicketChange]("tickets.create", "tickets.write", ""),
	write[UpdateTicketRequest, TicketChange]("tickets.update", "tickets.write", "tickets.edit"),
	write[PatchTicketFieldsRequest, TicketChange]("tickets.patch_fields", "tickets.write", ""),
	write[RelationRequest, TicketChange]("tickets.depend", "tickets.write", "tickets.relations"),
	write[RelationRequest, TicketChange]("tickets.undepend", "tickets.write", "tickets.relations"),
	write[RelationRequest, TicketChange]("tickets.link", "tickets.write", "tickets.relations"),
	write[RelationRequest, TicketChange]("tickets.unlink", "tickets.write", "tickets.relations"),
	write[ParentRequest, TicketChange]("tickets.parent", "tickets.write", "tickets.relations"),
	write[WriteRequest, TicketChange]("tickets.pause", "tickets.write", "tickets.pause"),
	write[NoteRequest, TicketChange]("tickets.note", "tickets.write", "tickets.note"),
	write[WriteRequest, TicketChange]("tickets.run", "tickets.run", ""),
	write[ScheduleTicketRequest, TicketChange]("tickets.schedule", "tickets.run", ""),
	write[WriteRequest, TicketChange]("tickets.retry", "tickets.run", ""),
	write[WriteRequest, TicketChange]("tickets.complete_review", "tickets.run", ""),
	read[GetRecordRequest, RecordInfo]("records.get", recordReadGrant),
	read[QueryRecordsRequest, RecordPage]("records.query", recordReadGrant),
	write[PutRecordRequest, RecordChange]("records.put", recordWriteGrant, ""),
	write[DeleteRecordRequest, RecordChange]("records.delete", recordWriteGrant, ""),
	read[RunRequest, RunInfo]("runs.get", "runs.read"),
	read[ReadRequest, []RunInfo]("runs.list", "runs.read"),
	{Name: "runs.outputs", Grant: "runs.read", Request: reflect.TypeFor[RunRequest](), Response: reflect.TypeFor[runoutput.Outputs](), Nullable: true},
	read[RunRequest, ActivityInfo]("runs.activity", "runs.read"),
	read[ReadRequest, TicketCostInfo]("runs.cost", "runs.read"),
	read[ReadRequest, WorkflowInfo]("workflows.get", "workflows.read"),
	read[ReadRequest, WorkflowWaits]("workflows.waits", "workflows.read"),
	read[ReadRequest, WorkflowHistory]("workflows.history", "workflows.read"),
	write[ReleaseRequest, WorkflowReceipt]("workflows.release", "workflows.release", ""),
	read[ReadRequest, AutomationInfo]("automations.get", "automations.read"),
	read[ListRequest, []AutomationInfo]("automations.list", "automations.read"),
	read[ReadRequest, []AutomationRun]("automations.history", "automations.read"),
	write[RunAutomationRequest, AutomationRun]("automations.run", "automations.run", ""),
	write[StopAutomationRequest, AutomationRun]("automations.stop", "automations.run", ""),
	read[ListRequest, []ProjectInfo]("projects.list", "config.read"),
	read[ListRequest, []PipelineInfo]("pipelines.list", "config.read"),
	read[ListRequest, []AgentInfo]("agents.list", "config.read"),
}

func ResourceDefinitions() []ResourceDefinition { return slices.Clone(resourceDefinitions) }

func LookupResource(op string) (ResourceDefinition, bool) {
	for _, d := range resourceDefinitions {
		if d.Name == op {
			return d, true
		}
	}
	return ResourceDefinition{}, false
}

// ResourcePermissions preserves the original broad grants for existing callers.
func ResourcePermissions(op string) (grant string, mutation bool) {
	d, _ := LookupResource(op)
	return d.Grant, d.Mutation
}
