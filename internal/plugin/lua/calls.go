package lua

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	glua "github.com/yuin/gopher-lua"
)

type (
	PluginContext = pluginwire.PluginContext
	ProbeInput    = pluginwire.ProbeInput
	ProbeResult   = pluginwire.ProbeResult
	ActionInput   = pluginwire.ActionInput
	ActionResult  = pluginwire.ActionResult
	Channel       = pluginwire.Channel
	CallError     = pluginwire.CallError
)

type callbackAttemptKey struct{}

// WithCallbackAttempt reports when a call reaches the Lua handler, after input conversion.
func WithCallbackAttempt(ctx context.Context, mark func()) context.Context {
	return context.WithValue(ctx, callbackAttemptKey{}, mark)
}

func MarkCallbackAttempt(ctx context.Context) {
	if mark, ok := ctx.Value(callbackAttemptKey{}).(func()); ok {
		mark()
	}
}

type raisedError struct {
	message    string
	permanent  bool
	retryAfter time.Duration
}

type workflowResult struct {
	Port    string          `json:"port"`
	Summary string          `json:"summary"`
	Output  string          `json:"output"`
	Outputs json.RawMessage `json:"outputs"`
	Data    json.RawMessage `json:"data"`
}

func (v *vm) workflowBindings(handler portHandler, bindings map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if len(handler.produces) > 0 {
		v.credentials = make(map[string]bool)
	}
	return pluginwire.ValidateBindings(handler.accepts, bindings)
}

func (v *vm) resultData(result workflowResult, handler portHandler, api2 bool) (json.RawMessage, error) {
	if result.Data == nil {
		return nil, nil
	}
	if !api2 {
		return nil, errors.New(`unknown object member name "data": requires API 2`)
	}
	data, err := pluginwire.ValidateResultData(handler.produces, result.Port, result.Data)
	if err != nil {
		return nil, err
	}
	if err := v.checkCredentials(data); err != nil {
		return nil, err
	}
	return data, nil
}

func (v *vm) containsCredential(value string) bool {
	for secret := range v.credentials {
		if strings.Contains(value, secret) {
			return true
		}
	}
	return false
}

func (v *vm) checkCredentials(data json.RawMessage) error {
	if len(v.credentials) == 0 {
		return nil
	}
	// Compare decoded strings because JSON can escape characters in a credential.
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for dec.PeekKind() != 0 {
		token, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if token.Kind() != '"' {
			continue
		}
		if kind, n := dec.StackIndex(dec.StackDepth()); kind == '{' && n%2 == 1 {
			continue // The contract already fixes the object keys.
		}
		if v.containsCredential(token.String()) {
			return errors.New("data cannot contain credentials")
		}
	}
	return nil
}

func (r workflowResult) decodeOutputs(api2 bool) (*runoutput.Outputs, error) {
	if r.Outputs == nil {
		return nil, nil
	}
	if !api2 {
		return nil, errors.New(`unknown object member name "outputs": requires API 2`)
	}
	if r.Port == "" {
		return nil, errors.New("outputs require a completed probe with a declared port")
	}
	return session.DecodeOutputs(r.Outputs)
}

func (p *Plugin) Probe(ctx context.Context, input ProbeInput) (ProbeResult, error) {
	ctx = pluginwire.WithScope(ctx, pluginwire.Scope{Ticket: input.TicketID})
	api2 := p.opts.PackageFiles != nil
	var execState execCallState
	if api2 {
		ctx = context.WithValue(ctx, execCallKey{}, &execState)
	} else {
		input.DeliveryRepository, input.PreviousOutputs, input.Bindings = "", nil, nil
	}
	input.Settings = settingsOrEmpty(input.Settings)
	input.Plugin.Settings = settingsOrEmpty(input.Plugin.Settings)
	var result ProbeResult
	err := p.call(ctx, "probe", 60*time.Second, func(v *vm) error {
		wait, ok := v.waits[p.localType(input.Mode)]
		if !ok {
			return fmt.Errorf("unknown wait mode %q", input.Mode)
		}
		bindings, err := v.workflowBindings(wait, input.Bindings)
		if err != nil {
			return err
		}
		input.Bindings = bindings
		return v.invoke(wait.fn, []any{input}, 1, func(value glua.LValue) error {
			result, err = v.probeResult(value, wait, api2)
			return err
		})
	})
	if execState.uncertain != nil {
		return ProbeResult{}, errors.Join(err, execState.uncertain)
	}
	if err != nil {
		return ProbeResult{}, err
	}
	return result, nil
}

func (v *vm) probeResult(value glua.LValue, wait portHandler, api2 bool) (ProbeResult, error) {
	if value == glua.LNil {
		return ProbeResult{}, nil
	}
	if err := v.json.checkObject(value); err != nil {
		return ProbeResult{}, err
	}
	var result struct {
		workflowResult
		RetryAfter string `json:"retry_after"`
	}
	if err := v.json.decodeResult(v.L.Context(), value, &result); err != nil {
		return ProbeResult{}, err
	}
	if result.Port != "" && !slices.Contains(wait.ports, result.Port) {
		return ProbeResult{}, fmt.Errorf("returned undeclared port %q", result.Port)
	}
	var after time.Duration
	if result.RetryAfter != "" {
		var err error
		after, err = retryDelay(result.RetryAfter)
		if err != nil {
			return ProbeResult{}, err
		}
	}
	outputs, err := result.decodeOutputs(api2)
	if err != nil {
		return ProbeResult{}, err
	}
	data, err := v.resultData(result.workflowResult, wait, api2)
	if err != nil {
		return ProbeResult{}, err
	}
	return ProbeResult{Port: result.Port, Summary: result.Summary, Output: result.Output, Outputs: outputs, Data: data, RetryAfter: after}, nil
}

func (p *Plugin) Action(ctx context.Context, input ActionInput) (ActionResult, error) {
	ctx = pluginwire.WithScope(ctx, pluginwire.Scope{Ticket: input.TicketID})
	execState := new(execCallState)
	ctx = context.WithValue(ctx, execCallKey{}, execState)
	api2 := p.opts.PackageFiles != nil
	if !api2 {
		input.Commit, input.Repository, input.PreviousOutputs, input.Bindings = "", "", nil, nil
	}
	input.Settings = settingsOrEmpty(input.Settings)
	input.Plugin.Settings = settingsOrEmpty(input.Plugin.Settings)
	var result ActionResult
	err := p.call(ctx, "action", 60*time.Second, func(v *vm) error {
		action, ok := v.actions[p.localType(input.Mode)]
		if !ok {
			return fmt.Errorf("unknown action mode %q", input.Mode)
		}
		bindings, err := v.workflowBindings(action, input.Bindings)
		if err != nil {
			return err
		}
		input.Bindings = bindings
		v.enablePublishing(p)
		return v.invoke(action.fn, []any{input}, glua.MultRet, func(value glua.LValue) error {
			result, err = v.actionResult(value, action, api2)
			return err
		})
	})
	// Lua can catch host errors, but it cannot turn uncertain cleanup into success.
	if execState.uncertain != nil {
		return ActionResult{}, errors.Join(err, execState.uncertain)
	}
	if err != nil {
		return ActionResult{}, err
	}
	return result, nil
}

func (v *vm) actionResult(value glua.LValue, action portHandler, api2 bool) (ActionResult, error) {
	if err := v.json.checkObject(value); err != nil {
		return ActionResult{}, err
	}
	var result workflowResult
	if err := v.json.decodeResult(v.L.Context(), value, &result); err != nil {
		return ActionResult{}, err
	}
	if result.Port == "" {
		return ActionResult{}, errors.New("action result requires a port")
	}
	if !slices.Contains(action.ports, result.Port) {
		return ActionResult{}, fmt.Errorf("returned undeclared port %q", result.Port)
	}
	outputs, err := result.decodeOutputs(api2)
	if err != nil {
		return ActionResult{}, err
	}
	data, err := v.resultData(result, action, api2)
	if err != nil {
		return ActionResult{}, err
	}
	return ActionResult{Port: result.Port, Summary: result.Summary, Output: result.Output, Outputs: outputs, Data: data}, nil
}

func (p *Plugin) HandleEvent(ctx context.Context, e event.Event, plugin PluginContext) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return p.call(ctx, "on."+string(e.Kind), 0, func(v *vm) error {
		fn := v.events[e.Kind]
		if fn == nil {
			return fmt.Errorf("no handler for event %q", e.Kind)
		}
		var input any = e
		if plugin.APIVersion != 0 {
			plugin.Settings = settingsOrEmpty(plugin.Settings)
			input = struct {
				event.Event
				Plugin PluginContext `json:"plugin"`
			}{e, plugin}
		}
		return v.invoke(fn, []any{input}, 1, func(value glua.LValue) error {
			if value != glua.LNil {
				return errors.New("event handler must return nil")
			}
			return nil
		})
	})
}

func (p *Plugin) Deliver(ctx context.Context, channel Channel, event pluginwire.Event) error {
	channel.Settings = settingsOrEmpty(channel.Settings)
	channel.Plugin.Settings = settingsOrEmpty(channel.Plugin.Settings)
	return p.call(ctx, "deliver", 10*time.Second, func(v *vm) error {
		fn := v.channels[p.localType(channel.Type)]
		if fn == nil {
			return fmt.Errorf("unknown channel type %q", channel.Type)
		}
		return v.invoke(fn, []any{channel, event}, glua.MultRet, nil)
	})
}

func (p *Plugin) Doctor(ctx context.Context, plugin PluginContext) ([]pluginwire.DoctorRow, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	plugin.Settings = settingsOrEmpty(plugin.Settings)
	var rows []pluginwire.DoctorRow
	err := p.call(ctx, "doctor", 0, func(v *vm) error {
		if v.doctor == nil {
			return nil
		}
		return v.invoke(v.doctor, []any{plugin}, 1, func(value glua.LValue) error {
			t, ok := value.(*glua.LTable)
			if !ok {
				return errors.New("doctor must return a list of rows")
			}
			items, err := tableArray[*glua.LTable](ctx, t, "doctor rows")
			if err != nil {
				return err
			}
			rows = make([]pluginwire.DoctorRow, len(items))
			for i, row := range items {
				rows[i], err = v.doctorRow(ctx, row)
				if err != nil {
					return fmt.Errorf("doctor row %d: %w", i+1, err)
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (v *vm) doctorRow(ctx context.Context, value *glua.LTable) (pluginwire.DoctorRow, error) {
	if err := v.json.checkObject(value); err != nil {
		return pluginwire.DoctorRow{}, err
	}
	var row struct {
		Level  string  `json:"level"`
		Name   string  `json:"name"`
		Detail *string `json:"detail"`
	}
	if err := v.json.decodeResult(ctx, value, &row); err != nil {
		return pluginwire.DoctorRow{}, err
	}
	if row.Name == "" {
		return pluginwire.DoctorRow{}, errors.New("name must be a nonempty string")
	}
	if row.Detail == nil {
		return pluginwire.DoctorRow{}, errors.New("detail must be a string")
	}
	switch strings.ToUpper(row.Level) {
	case "OK", "WARN", "FAIL":
		return pluginwire.DoctorRow{Level: row.Level, Name: row.Name, Detail: *row.Detail}, nil
	default:
		return pluginwire.DoctorRow{}, fmt.Errorf("unknown level %q; use ok, warn, or fail", row.Level)
	}
}

func settingsOrEmpty(settings json.RawMessage) json.RawMessage {
	if len(settings) == 0 {
		return json.RawMessage(`{}`)
	}
	return settings
}

func (p *Plugin) localType(name string) string {
	return strings.TrimPrefix(name, p.opts.Name+"/")
}

func (p *Plugin) call(ctx context.Context, method string, fallback time.Duration, invoke func(*vm) error) (err error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, fallback)
		defer cancel()
	}
	wrap := func(err error) error {
		prefix := pluginSource(p.opts.Name, p.path) + " " + method
		if call, ok := err.(*CallError); ok {
			return &CallError{Permanent: call.Permanent, RetryAfter: call.RetryAfter, Err: fmt.Errorf("%s: %w", prefix, call.Err)}
		}
		return &CallError{Err: fmt.Errorf("%s: %w", prefix, err)}
	}
	if err := p.acquire(ctx); err != nil {
		return wrap(err)
	}
	defer func() { <-p.lock }()
	defer func() {
		if failure := recover(); failure != nil {
			p.reset()
			err = fmt.Errorf("recovered Go panic: %v", failure)
		}
		if err != nil {
			err = wrap(err)
		}
	}()
	if p.chunk == nil {
		return errClosed
	}
	if p.vm == nil {
		loadCtx, cancel := context.WithTimeout(ctx, loadTimeout)
		v, _, err := p.start(loadCtx)
		cancel()
		if err != nil {
			return err
		}
		p.vm = v
	}
	return p.run(ctx, invoke)
}

func (p *Plugin) run(ctx context.Context, invoke func(*vm) error) error {
	v := p.vm
	v.inCall = true
	v.L.SetContext(ctx)
	defer func() {
		v.inCall = false
		v.emitTopics = nil
		v.credentials = nil
		v.L.RemoveContext()
	}()
	err := invoke(v)
	if api, ok := errors.AsType[*glua.ApiError](err); ok {
		if api.Type == glua.ApiErrorPanic {
			p.reset()
		}
		err = v.scriptError(api)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		p.reset()
		if err != nil {
			return fmt.Errorf("%w: %v", ctxErr, err)
		}
		return ctxErr
	}
	if v.panicked != nil {
		p.reset()
		return v.panicked
	}
	return err
}

func (v *vm) invoke(fn *glua.LFunction, args []any, returns int, read func(glua.LValue) error) error {
	L := v.L
	ctx := L.Context()
	top := L.GetTop()
	defer L.SetTop(top)
	L.Push(fn)
	for _, arg := range args {
		data, err := json.Marshal(arg)
		if err != nil {
			return fmt.Errorf("encode input: %w", err)
		}
		value, err := v.json.decode(ctx, data)
		if err != nil {
			return fmt.Errorf("decode input: %w", err)
		}
		L.Push(value)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	MarkCallbackAttempt(ctx)
	if err := L.PCall(len(args), returns, nil); err != nil {
		return err
	}
	var err error
	switch {
	case read != nil && L.GetTop() != top+1:
		err = errors.New("handler must return exactly one result")
	case read != nil:
		err = read(L.Get(-1))
	case L.GetTop() != top:
		err = errors.New("deliver must not return a result")
	}
	if err != nil && fn.Proto != nil {
		return fmt.Errorf("%s:%d: invalid result from handler defined here: %w", fn.Proto.SourceName, fn.Proto.LineDefined, err)
	}
	return err
}

func (v *vm) scriptError(err error) *CallError {
	api, ok := errors.AsType[*glua.ApiError](err)
	if !ok {
		return &CallError{Err: err}
	}
	if api.Object == v.json.null {
		return &CallError{Err: fmt.Errorf("raised k.json.null\n%s", api.StackTrace)}
	}
	switch obj := api.Object.(type) {
	case *glua.LUserData:
		if raised, ok := obj.Value.(raisedError); ok {
			return &CallError{Permanent: raised.permanent, RetryAfter: raised.retryAfter,
				Err: fmt.Errorf("%s\n%s", raised.message, api.StackTrace)}
		}
	case glua.LString:
		if api.Type == glua.ApiErrorPanic {
			return &CallError{Err: fmt.Errorf("recovered Go panic: %s", api)}
		}
		return &CallError{Err: errors.New(api.Error())}
	}
	return &CallError{Err: fmt.Errorf("raised %s\n%s", api.Object.Type(), api.StackTrace)}
}

func retryDelay(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("retry_after must be a nonnegative duration string such as %q; got %q", "30s", s)
	}
	return d, nil
}

func (j jsonValues) decodeResult(ctx context.Context, value glua.LValue, dst any) error {
	data, err := j.encode(ctx, value)
	if err != nil {
		return fmt.Errorf("encode result: %w", err)
	}
	return jsonv2.Unmarshal(data, dst, jsonv2.RejectUnknownMembers(true))
}
