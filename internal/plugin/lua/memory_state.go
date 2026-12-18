package lua

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

// MemoryState stores raw JSON so a missing key stays distinct from a JSON null.
type MemoryState struct {
	mu     sync.Mutex
	values map[string]json.RawMessage
}

func NewMemoryState(initial map[string]json.RawMessage) (*MemoryState, error) {
	s := &MemoryState{values: make(map[string]json.RawMessage, len(initial))}
	for key, value := range initial {
		if err := ValidateJSONValue(value); err != nil {
			return nil, fmt.Errorf("key %q: %w", key, err)
		}
		s.values[key] = bytes.Clone(value)
	}
	return s, nil
}

// StateSnapshot never repairs or archives damaged state on a view read.
func (o Options) StateSnapshot(ctx context.Context) (*MemoryState, error) {
	if s := o.MemoryState; s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return NewMemoryState(s.values)
	}
	if o.StateDir == "" {
		return NewMemoryState(nil)
	}
	values, err := readState(ctx, stateFilePath(o.StateDir))
	if err != nil {
		return nil, err
	}
	return &MemoryState{values: values}, nil
}

func (s *MemoryState) access(ctx context.Context, op, key string, data, previous json.RawMessage) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	value := s.values[key]
	switch op {
	case "get":
		return value, nil
	case "update":
		if !bytes.Equal(value, previous) {
			return nil, ErrStateChanged
		}
		fallthrough
	case "set":
		s.values[key] = data
	case "delete":
		delete(s.values, key)
	}
	return nil, nil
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
