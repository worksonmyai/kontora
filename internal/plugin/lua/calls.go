package lua

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	glua "github.com/yuin/gopher-lua"
)

type PluginContext struct {
	Name           string          `json:"name"`
	Instance       string          `json:"instance"`
	KontoraVersion string          `json:"kontora_version"`
	Settings       json.RawMessage `json:"settings"`
}

type ProbeInput struct {
	Plugin      PluginContext   `json:"plugin"`
	Mode        string          `json:"mode"`
	Settings    json.RawMessage `json:"settings"`
	WaitID      string          `json:"wait_id"`
	TicketID    string          `json:"ticket_id"`
	NodeID      string          `json:"node_id"`
	ExecutionID string          `json:"execution_id"`
	PollCount   int             `json:"poll_count"`
	EnteredAt   time.Time       `json:"entered_at"`
	Deadline    time.Time       `json:"deadline"`
	Worktree    string          `json:"worktree,omitempty"`
	RepoPath    string          `json:"repo_path,omitempty"`
	Repository  string          `json:"repository,omitempty"`
	Branch      string          `json:"branch,omitempty"`
	BaseBranch  string          `json:"base_branch,omitempty"`
	Commit      string          `json:"commit,omitempty"`
}

type ProbeResult struct {
	Port       string
	Summary    string
	Output     string
	RetryAfter time.Duration
}

type Channel struct {
	Plugin   PluginContext   `json:"plugin"`
	Name     string          `json:"name"`
	Type     string          `json:"type"`
	Settings json.RawMessage `json:"settings"`
	Secret   string          `json:"secret,omitempty"`
}

type CallError struct {
	Permanent  bool
	RetryAfter time.Duration
	Err        error
}

func (e *CallError) Error() string { return e.Err.Error() }
func (e *CallError) Unwrap() error { return e.Err }

type raisedError struct {
	message    string
	permanent  bool
	retryAfter time.Duration
}

func (p *Plugin) Probe(ctx context.Context, input ProbeInput) (ProbeResult, error) {
	input.Settings = settingsOrEmpty(input.Settings)
	input.Plugin.Settings = settingsOrEmpty(input.Plugin.Settings)
	var result ProbeResult
	err := p.call(ctx, "probe", 60*time.Second, func(v *vm) error {
		wait, ok := v.waits[p.localType(input.Mode)]
		if !ok {
			return fmt.Errorf("unknown wait mode %q", input.Mode)
		}
		return v.invoke(wait.fn, []any{input}, func(value glua.LValue) error {
			var err error
			result, err = v.probeResult(value, wait.ports)
			return err
		})
	})
	if err != nil {
		return ProbeResult{}, err
	}
	return result, nil
}

func (v *vm) probeResult(value glua.LValue, ports []string) (ProbeResult, error) {
	if value == glua.LNil {
		return ProbeResult{}, nil
	}
	if err := v.json.checkObject(value); err != nil {
		return ProbeResult{}, err
	}
	var result struct {
		Port       string `json:"port"`
		Summary    string `json:"summary"`
		Output     string `json:"output"`
		RetryAfter string `json:"retry_after"`
	}
	if err := v.json.decodeResult(v.L.Context(), value, &result); err != nil {
		return ProbeResult{}, err
	}
	if result.Port != "" && !slices.Contains(ports, result.Port) {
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
	return ProbeResult{Port: result.Port, Summary: result.Summary, Output: result.Output, RetryAfter: after}, nil
}

func (p *Plugin) Deliver(ctx context.Context, channel Channel, event pluginwire.Event) error {
	channel.Settings = settingsOrEmpty(channel.Settings)
	channel.Plugin.Settings = settingsOrEmpty(channel.Plugin.Settings)
	return p.call(ctx, "deliver", 10*time.Second, func(v *vm) error {
		fn := v.channels[p.localType(channel.Type)]
		if fn == nil {
			return fmt.Errorf("unknown channel type %q", channel.Type)
		}
		return v.invoke(fn, []any{channel, event}, nil)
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
		return v.invoke(v.doctor, []any{plugin}, func(value glua.LValue) error {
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
				if err := v.json.checkObject(row); err != nil {
					return fmt.Errorf("doctor row %d: %w", i+1, err)
				}
				if err := v.json.decodeResult(ctx, row, &rows[i]); err != nil {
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
			p.discard()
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
		v.L.RemoveContext()
	}()
	err := invoke(v)
	if api, ok := errors.AsType[*glua.ApiError](err); ok {
		if api.Type == glua.ApiErrorPanic {
			p.discard()
		}
		err = v.scriptError(api)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		p.discard()
		if err != nil {
			return fmt.Errorf("%w: %v", ctxErr, err)
		}
		return ctxErr
	}
	if v.panicked != nil {
		p.discard()
		return v.panicked
	}
	return err
}

func (v *vm) invoke(fn *glua.LFunction, args []any, read func(glua.LValue) error) error {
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
	returns := 1
	if read == nil {
		returns = glua.MultRet
	}
	if err := L.PCall(len(args), returns, nil); err != nil {
		return err
	}
	var err error
	if read != nil {
		err = read(L.Get(-1))
	} else if L.GetTop() != top {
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
