package lua

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxStateKeys       = 4096
	maxStateKeyBytes   = 256
	maxStateValueBytes = 256 << 10
	maxStateBytes      = 2 << 20
	maxBatchOps        = 256
	maxBatchBytes      = 1 << 20
	maxTTLSeconds      = 365 * 24 * 60 * 60
)

// A legacy plugin can use any object key. Only the versioned format wraps the object in an array.
type stateData struct {
	Version int                        `json:"version"`
	Values  map[string]json.RawMessage `json:"values"`
	Expires map[string]time.Time       `json:"expires,omitempty"`
	size    int64
}

func (s stateData) expire(now time.Time) {
	for key, deadline := range s.Expires {
		if !now.Before(deadline) {
			delete(s.Values, key)
			delete(s.Expires, key)
		}
	}
}

func (s stateData) checkQuotas() error {
	if len(s.Values) > maxStateKeys {
		return fmt.Errorf("state exceeds %d keys", maxStateKeys)
	}
	for key, value := range s.Values {
		if err := checkStateKey(key); err != nil {
			return err
		}
		if len(value) > maxStateValueBytes {
			return fmt.Errorf("state value exceeds %d bytes", maxStateValueBytes)
		}
	}
	return nil
}

func (s stateData) encodeVersioned() ([]byte, error) {
	if err := s.checkQuotas(); err != nil {
		return nil, err
	}
	data, err := jsonv2.Marshal([1]stateData{s}, jsonv2.Deterministic(true))
	if len(data) > maxStateBytes {
		return nil, fmt.Errorf("state exceeds %d bytes", maxStateBytes)
	}
	return data, err
}

func checkStateKey(key string) error {
	if key == "" || len(key) > maxStateKeyBytes || !utf8.ValidString(key) {
		return fmt.Errorf("state key must contain 1 to %d UTF-8 bytes", maxStateKeyBytes)
	}
	return nil
}

func (s stateData) scan(prefix string) (json.RawMessage, error) {
	type entry struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	var entries []entry
	for _, key := range slices.Sorted(maps.Keys(s.Values)) {
		if strings.HasPrefix(key, prefix) {
			entries = append(entries, entry{key, s.Values[key]})
		}
	}
	return jsonv2.Marshal(entries)
}

type stateChange struct {
	Op    string          `json:"op"`
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
	TTL   json.RawMessage `json:"ttl"`
	ttl   time.Duration
}

func parseBatch(data json.RawMessage) ([]stateChange, error) {
	if len(data) > maxBatchBytes {
		return nil, fmt.Errorf("state batch exceeds %d bytes", maxBatchBytes)
	}
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	if start, err := dec.ReadToken(); err != nil || start.Kind() != '[' {
		return nil, errors.New("state batch must be an array of set or delete operations")
	}
	// Reject excess operations before allocating a slice for the entire worker request.
	var batch []stateChange
	for dec.PeekKind() != ']' {
		if len(batch) >= maxBatchOps {
			return nil, fmt.Errorf("state batch exceeds %d operations", maxBatchOps)
		}
		var change stateChange
		if err := jsonv2.UnmarshalDecode(dec, &change, jsonv2.RejectUnknownMembers(true)); err != nil {
			return nil, fmt.Errorf("invalid state batch operation %d", len(batch)+1)
		}
		if err := change.validate(); err != nil {
			return nil, fmt.Errorf("state batch operation %d: %w", len(batch)+1, err)
		}
		batch = append(batch, change)
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after state batch")
	}
	return batch, nil
}

func (c *stateChange) validate() error {
	if err := checkStateKey(c.Key); err != nil {
		return err
	}
	switch c.Op {
	case "delete":
		if c.Value != nil || c.TTL != nil {
			return errors.New("delete does not accept a value or ttl")
		}
	case "set":
		if c.Value == nil {
			return errors.New("set requires a value")
		}
		if len(c.Value) > maxStateValueBytes {
			return fmt.Errorf("state value exceeds %d bytes", maxStateValueBytes)
		}
		if err := ValidateJSONValue(c.Value); err != nil {
			return err
		}
		if c.TTL != nil {
			var seconds int
			if jsonv2.Unmarshal(c.TTL, &seconds) != nil || seconds < 1 || seconds > maxTTLSeconds {
				return fmt.Errorf("ttl must be an integer from 1 to %d seconds", maxTTLSeconds)
			}
			c.ttl = time.Duration(seconds) * time.Second
		}
	default:
		return errors.New("expected set or delete")
	}
	return nil
}

func (s *stateData) apply(changes []stateChange, now time.Time) bool {
	changed := false
	for _, change := range changes {
		key := change.Key
		delete(s.Expires, key)
		if change.Op == "delete" {
			if _, ok := s.Values[key]; ok {
				changed = true
				delete(s.Values, key)
			}
			continue
		}
		changed = true
		s.Values[key] = bytes.Clone(change.Value)
		if change.ttl > 0 {
			if s.Expires == nil {
				s.Expires = make(map[string]time.Time)
			}
			s.Expires[key] = now.Add(change.ttl).UTC()
		}
	}
	return changed
}

type stateOperation struct {
	op, key  string
	previous json.RawMessage
	changes  []stateChange
}

func newStateOperation(version int, op, key string, data, previous json.RawMessage) (stateOperation, error) {
	r := stateOperation{op: op, key: key, previous: previous}
	if (op == "scan" || op == "batch") && version <= 0 {
		return r, errors.New("state scan and batch require a positive state_version")
	}
	switch op {
	case "scan":
		if key != "" {
			return r, checkStateKey(key)
		}
	case "batch":
		changes, err := parseBatch(data)
		r.changes = changes
		return r, err
	case "get":
		if version > 0 {
			return r, checkStateKey(key)
		}
	case "set", "update", "delete":
		c := stateChange{Op: op, Key: key, Value: data}
		if op == "update" {
			c.Op = "set"
		}
		if version > 0 {
			if err := c.validate(); err != nil {
				return r, err
			}
		}
		r.changes = []stateChange{c}
	default:
		return r, errors.New("unknown state operation")
	}
	return r, nil
}

func (s *stateData) run(r stateOperation, now time.Time) (json.RawMessage, bool, error) {
	s.expire(now)
	switch r.op {
	case "get":
		return bytes.Clone(s.Values[r.key]), false, nil
	case "scan":
		data, err := s.scan(r.key)
		return data, false, err
	case "update":
		if !bytes.Equal(s.Values[r.key], r.previous) {
			return nil, false, ErrStateChanged
		}
	}
	if s.Values == nil {
		s.Values = make(map[string]json.RawMessage)
	}
	return nil, s.apply(r.changes, now), nil
}

func (o *Options) stateNow() time.Time {
	if o.FixtureClock != nil {
		return o.FixtureClock.Now
	}
	return time.Now()
}
