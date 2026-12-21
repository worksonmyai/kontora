package lua

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
)

// MemoryState stores raw JSON so a missing key stays distinct from a JSON null.
type MemoryState struct {
	mu       sync.Mutex
	data     stateData
	bound    bool
	readOnly bool
}

func NewMemoryState(initial map[string]json.RawMessage) (*MemoryState, error) {
	s := &MemoryState{}
	s.data.Values = make(map[string]json.RawMessage, len(initial))
	for key, value := range initial {
		if err := ValidateJSONValue(value); err != nil {
			return nil, fmt.Errorf("key %q: %w", key, err)
		}
		s.data.Values[key] = bytes.Clone(value)
	}
	return s, nil
}

// CheckVersion validates the fixture's initial values after the worker reads the package descriptor.
func (s *MemoryState) CheckVersion(version int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bound {
		return s.data.checkVersion(version)
	}
	if version > 0 {
		data := s.data
		data.Version = version
		_, err := data.encodeVersioned()
		return err
	}
	return nil
}

// StateSnapshot never repairs or archives damaged state on a view read.
func (o Options) StateSnapshot(ctx context.Context) (*MemoryState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var data stateData
	if s := o.MemoryState; s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		data = s.data.clone()
		if !s.bound {
			data.Version = o.StateVersion
		}
	} else if o.StateDir != "" {
		var err error
		data, err = readState(ctx, stateFilePath(o.StateDir))
		if err != nil {
			return nil, err
		}
	}
	if err := data.checkVersion(o.StateVersion); err != nil {
		return nil, err
	}
	data.Version = o.StateVersion
	data.expire(o.stateNow())
	// The view must see the same keys even if a deadline passes during rendering.
	data.Expires = nil
	return &MemoryState{data: data, bound: true, readOnly: true}, nil
}

// Values are immutable. Writers replace the bytes and readers get a copy.
func (s stateData) clone() stateData {
	s.Values = maps.Clone(s.Values)
	s.Expires = maps.Clone(s.Expires)
	return s
}

func (o Options) memoryAccess(ctx context.Context, r stateOperation, observer stateObserver) (json.RawMessage, error) {
	s := o.MemoryState
	result, changed, err := s.transact(ctx, o, r)
	if changed && observer != nil {
		observer.PluginStateChanged()
	}
	return result, err
}

func (s *MemoryState) transact(ctx context.Context, o Options, r stateOperation) (json.RawMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	// Fixture assertions read the shared state without loading the package again.
	fixtureRead := r.op == "get" && o.FixtureClock != nil && o.StateVersion == 0
	if s.bound && !fixtureRead {
		if err := s.data.checkVersion(o.StateVersion); err != nil {
			return nil, false, err
		}
	}
	data := s.data
	write := r.op != "get" && r.op != "scan"
	if write && s.readOnly {
		return nil, false, errors.New("state snapshot is read-only")
	}
	if write || len(data.Expires) > 0 {
		data = data.clone()
	}
	data.Version = o.StateVersion
	result, changed, err := data.run(r, o.stateNow())
	if err != nil || !changed {
		return result, false, err
	}
	if data.Version > 0 {
		if _, err := data.encodeVersioned(); err != nil {
			return nil, false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	s.data, s.bound = data, true
	return nil, true, nil
}

// ValidateJSONValue checks whether the runtime can decode a value before a VM exists.
func ValidateJSONValue(data []byte) error {
	value, err := unmarshalLuaJSON(data)
	if err != nil {
		return err
	}
	return checkJSONDepth(value, jsonDepth)
}

func checkJSONDepth(value any, remaining int) error {
	if remaining == 0 {
		return errJSONDepth
	}
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			if err := checkJSONDepth(item, remaining-1); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, item := range value {
			if err := checkJSONDepth(item, remaining-1); err != nil {
				return err
			}
		}
	}
	return nil
}
