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
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type Store struct{ Dir string }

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
	if len(id) > 128 || strings.TrimSpace(id) == "" || strings.ContainsAny(id, "\r\n\x00") {
		return Record{}, false, &pluginwire.ResourceError{Code: "invalid", Message: "request_id must contain 1 to 128 bytes"}
	}
	normalized := input.Clone()
	if err := normalized.Canonicalize(jsontext.CanonicalizeRawInts(false), jsontext.CanonicalizeRawFloats(false)); err != nil {
		return Record{}, false, err
	}
	record := Record{RequestID: id, Operation: operation, Fingerprint: fmt.Sprintf("%x", sha256.Sum256(normalized)), Started: time.Now().UTC()}
	err := s.save(namespace, record, true)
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

func (s Store) Finish(namespace string, record Record, result json.RawMessage, failure *pluginwire.ResourceError) error {
	record.Finished = time.Now().UTC()
	record.Result, record.Error = result, failure
	return s.save(namespace, record, false)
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
		err = os.Link(file.Name(), path)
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
