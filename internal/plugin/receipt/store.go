// Package receipt records plugin requests before dispatch. A pending record
// survives a lost acknowledgement and prevents automatic repetition.
package receipt

import (
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type Store struct {
	Dir string
	// BeforePublish may guard the atomic link without holding a lock during fsync.
	BeforePublish func() (release func(), err error)
}

type Record struct {
	RequestID   string                    `json:"request_id"`
	Operation   string                    `json:"operation"`
	Fingerprint string                    `json:"fingerprint"`
	Started     time.Time                 `json:"started"`
	Finished    time.Time                 `json:"finished,omitzero"`
	Result      json.RawMessage           `json:"result,omitempty"`
	Error       *pluginwire.ResourceError `json:"error,omitempty"`
}

func (s Store) path(namespace, id string) string {
	return filepath.Join(s.Dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(namespace+"\x00"+id))))
}

func (s Store) Lookup(namespace, id string) (Record, error) {
	var record Record
	data, err := os.ReadFile(s.path(namespace, id))
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(data, &record); err != nil || record.RequestID != id || record.Fingerprint == "" {
		return Record{}, errors.New("invalid plugin request receipt")
	}
	return record, nil
}

func (s Store) Begin(namespace, id, operation string, input json.RawMessage) (Record, bool, error) {
	return s.create(namespace, id, operation, input, nil)
}

// Admit publishes the winning job ID and request fingerprint together. A replay
// returns that ID even if the caller prepared a different candidate.
func (s Store) Admit(namespace, id, operation string, input, result json.RawMessage) (Record, bool, error) {
	if result.Kind() != '{' || !result.IsValid() {
		return Record{}, false, errors.New("invalid job admission result")
	}
	return s.create(namespace, id, operation, input, result)
}

func (s Store) create(namespace, id, operation string, input, result json.RawMessage) (Record, bool, error) {
	if err := pluginwire.ValidateRequestID(id); err != nil {
		return Record{}, false, err
	}
	fingerprint, err := Fingerprint(input)
	if err != nil {
		return Record{}, false, err
	}
	record := Record{RequestID: id, Operation: operation, Fingerprint: fingerprint, Started: time.Now().UTC()}
	if result != nil {
		record.Result = result.Clone()
		record.Finished = record.Started
	}
	err = s.save(namespace, record, true)
	if !errors.Is(err, fs.ErrExist) {
		return record, err == nil, err
	}
	prior, err := s.Lookup(namespace, id)
	if err != nil {
		return Record{}, false, err
	}
	if prior.Operation != operation || prior.Fingerprint != record.Fingerprint {
		return Record{}, false, &pluginwire.ResourceError{Code: "conflict", Message: "request_id already used with different input"}
	}
	return prior, false, nil
}

func Fingerprint(input json.RawMessage) (string, error) {
	normalized := input.Clone()
	if err := normalized.Canonicalize(jsontext.CanonicalizeRawInts(false), jsontext.CanonicalizeRawFloats(false)); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(normalized)), nil
}

func (s Store) Finish(namespace string, record Record, result json.RawMessage, failure *pluginwire.ResourceError) error {
	record.Finished = time.Now().UTC()
	record.Result, record.Error = result, failure
	return s.save(namespace, record, false)
}

// Remove lets a request run again. Call it only if the request changed nothing.
func (s Store) Remove(namespace string, record Record) error {
	if err := os.Remove(s.path(namespace, record.RequestID)); err != nil {
		return err
	}
	return syncDir(s.Dir)
}

func (s Store) save(namespace string, record Record, create bool) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := os.Mkdir(s.Dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if create {
		if err := syncDir(filepath.Dir(s.Dir)); err != nil {
			return err
		}
	}
	file, err := os.CreateTemp(s.Dir, ".request-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	path := s.path(namespace, record.RequestID)
	if create {
		// Only one contender may publish the initial intent. Never replace a receipt here.
		var release func()
		if s.BeforePublish != nil {
			release, err = s.BeforePublish()
			if err != nil {
				return err
			}
		}
		err = os.Link(file.Name(), path)
		if release != nil {
			release()
		}
	} else {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		return err
	}
	return syncDir(s.Dir)
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
