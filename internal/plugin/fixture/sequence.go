package fixture

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// Sequence owns one set of offline hosts. Each step uses a fresh worker, but
// the worker's parent keeps the clock and in-memory state for the whole run.
type Sequence struct {
	*Fixture
	Grants []string
	Steps  []Step
	clock  lua.FixtureClock
}

type Step struct {
	Method  string                     `json:"method"`
	ID      string                     `json:"id"`
	Input   json.RawMessage            `json:"input"`
	With    json.RawMessage            `json:"with"`
	Advance time.Duration              `json:"advance"`
	Expect  json.RawMessage            `json:"expect"`
	Result  json.RawMessage            `json:"result"`
	Error   *failure                   `json:"error"`
	State   map[string]json.RawMessage `json:"state"`
	Absent  []string                   `json:"absent"`
}

type failure struct {
	Contains   string         `json:"contains"`
	Permanent  *bool          `json:"permanent"`
	RetryAfter *time.Duration `json:"retry_after"`
}

var decodeDurations = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFunc(func(raw []byte, dst *time.Duration) error {
	var text string
	if err := jsonv2.Unmarshal(raw, &text); err != nil {
		return err
	}
	d, err := time.ParseDuration(text)
	*dst = d
	return err
}))

func LoadSequence(path string) (*Sequence, error) {
	data, err := readFile(path)
	if err != nil {
		return nil, fmt.Errorf("read plugin fixture %q: %w", path, err)
	}
	return ParseSequence(path, data)
}

func ParseSequence(path string, data []byte) (*Sequence, error) {
	if len(data) > maxSize {
		return nil, errors.New("fixture exceeds 4 MiB")
	}
	var input struct {
		Version    int             `json:"version"`
		PluginWith json.RawMessage `json:"plugin_with"`
		Env        json.RawMessage `json:"env"`
		State      json.RawMessage `json:"state"`
		Clock      time.Time       `json:"clock"`
		Grants     []string        `json:"grants"`
		Steps      []Step          `json:"steps"`
	}
	input.Clock = time.Unix(0, 0).UTC()
	if err := jsonv2.Unmarshal(data, &input, jsonv2.RejectUnknownMembers(true), decodeDurations); err != nil {
		return nil, fmt.Errorf("plugin fixture %q: %w", path, err)
	}
	if input.Version != 2 || len(input.Steps) == 0 || len(input.Steps) > 256 {
		return nil, errors.New("plugin test requires fixture version 2 with 1 to 256 steps")
	}
	if err := pluginwire.CheckList("grants", input.Grants, pluginwire.ValidPermission); err != nil {
		return nil, err
	}
	f, err := newFixture(envelope{Version: input.Version, Input: json.RawMessage(`{}`), PluginWith: input.PluginWith, Env: input.Env, State: input.State})
	if err != nil {
		return nil, err
	}
	return &Sequence{Fixture: f, Steps: input.Steps, Grants: input.Grants, clock: lua.FixtureClock{Now: input.Clock.UTC()}}, nil
}

func (s *Sequence) Options() lua.Options {
	opts := s.Fixture.Options()
	opts.FixtureClock = &s.clock
	return opts
}

func (s *Sequence) Now() time.Time { return s.clock.Now }

// Begin installs a step's transcript before dispatch. The caller must finish
// the previous callback and check its assertions before advancing the clock.
func (s *Sequence) Begin(step Step) error {
	if step.Advance < 0 || s.clock.Elapsed+step.Advance < 0 {
		return errors.New("advance must be a nonnegative duration within the clock range")
	}
	if step.Error != nil {
		if step.Result != nil {
			return errors.New("cannot expect both result and error")
		}
		if step.Error.Contains == "" || step.Error.RetryAfter != nil && *step.Error.RetryAfter < 0 {
			return errors.New("error requires nonempty contains and optional nonnegative retry_after")
		}
	}
	if step.Input == nil {
		step.Input = json.RawMessage(`{}`)
	}
	if !hasKind(step.Input, '{') || step.With != nil && !hasKind(step.With, '{') {
		return errors.New("input and with must be JSON objects")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	offset := s.offset + len(s.expect)
	expect, err := parseExpectations(step.Expect, s.version, offset)
	if err != nil {
		return err
	}
	for i, call := range expect {
		if err := call.validateFieldGrants(s.Grants); err != nil {
			return fmt.Errorf("fixture expectation %d: %w", i+1, err)
		}
	}
	switch step.Method {
	case "tool":
		if len(expect) != 0 {
			return errors.New("tool fixtures cannot expect host calls")
		}
	case pluginwire.TelegramRender, pluginwire.TelegramClick:
		if len(expect) != 0 {
			return errors.New("fixtures for Telegram handlers cannot expect host calls")
		}
	case "job":
		if err := step.validateJob(s.Grants, expect); err != nil {
			return err
		}
	case "view":
		if err := step.validateView(s.Grants); err != nil {
			return err
		}
	}
	s.clock.Now = s.clock.Now.Add(step.Advance)
	s.clock.Elapsed += step.Advance
	s.Input, s.With = step.Input, step.With
	s.expect, s.offset, s.next, s.failed = expect, offset, 0, nil
	return nil
}

// CheckStep never prints actual values, host requests or Lua tracebacks: all
// three can contain credentials. Host mismatches cannot be caught by Lua or
// matched by an expected callback failure.
func (s *Sequence) CheckStep(ctx context.Context, step Step, result any, callErr error) error {
	if err := s.Check(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := step.Error.check(callErr); err != nil {
		return err
	}
	if step.Result != nil {
		actual, err := json.Marshal(result)
		if err != nil || !sameValue(step.Result, actual) {
			return errors.New("callback result did not match")
		}
	}
	opts := s.Options()
	for _, key := range slices.Sorted(maps.Keys(step.State)) {
		actual, err := opts.AccessState(ctx, "get", key, nil, nil)
		if err != nil || !sameValue(step.State[key], actual) {
			return fmt.Errorf("state key %q did not match", key)
		}
	}
	for _, key := range step.Absent {
		actual, err := opts.AccessState(ctx, "get", key, nil, nil)
		if err != nil || actual != nil {
			return fmt.Errorf("expected state key %q to be absent", key)
		}
	}
	return nil
}

func sameValue(want, got json.RawMessage) bool {
	a, err := decodeShape(want)
	if err != nil {
		return false
	}
	b, err := decodeShape(got)
	return err == nil && reflect.DeepEqual(a, b)
}

func (f *failure) check(err error) error {
	if f == nil {
		if err != nil {
			return errors.New("unexpected callback failure")
		}
		return nil
	}
	if err == nil {
		return errors.New("expected callback failure, got success")
	}
	if !strings.Contains(err.Error(), f.Contains) {
		return errors.New("callback error did not contain expected text")
	}
	detail, ok := errors.AsType[*pluginwire.CallError](err)
	if f.Permanent != nil && (!ok || *f.Permanent != detail.Permanent) {
		return errors.New("callback error permanent did not match")
	}
	if f.RetryAfter != nil && (!ok || *f.RetryAfter != detail.RetryAfter) {
		return errors.New("callback error retry_after did not match")
	}
	return nil
}
