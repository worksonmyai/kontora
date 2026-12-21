package lua

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// StateInfo counts live keys separately from expired keys still on disk.
type StateInfo struct {
	Exists  bool  `json:"exists"`
	Version int   `json:"version"`
	Keys    int   `json:"keys"`
	Expired int   `json:"expired"`
	Bytes   int64 `json:"bytes"`
}

func InspectState(ctx context.Context, dir string) (StateInfo, error) {
	if dir == "" {
		return StateInfo{}, errors.New("state directory is not configured")
	}
	s, err := readState(ctx, stateFilePath(dir))
	if err != nil {
		return StateInfo{}, err
	}
	info := StateInfo{Exists: s.Values != nil, Version: s.Version, Bytes: s.size}
	keys := len(s.Values)
	s.expire(time.Now())
	info.Keys = len(s.Values)
	info.Expired = keys - info.Keys
	return info, nil
}

// CheckStateVersion never creates a directory, repairs state or runs a migration.
func CheckStateVersion(ctx context.Context, dir string, version int) error {
	if dir == "" {
		return nil
	}
	s, err := readState(ctx, stateFilePath(dir))
	if err != nil {
		return fmt.Errorf("read plugin state: %w", err)
	}
	return s.checkVersion(version)
}

func (s stateData) checkVersion(want int) error {
	if want < 0 || want > maxLuaInteger {
		return errors.New("invalid state version")
	}
	if s.Values != nil && s.Version != want {
		return fmt.Errorf("stored state version %d does not match required state version %d; migrate state offline", s.Version, want)
	}
	return nil
}

// MigrateState checks the source version under the same lock as runtime writes.
// A nonempty backup path means the backup is complete, even on a later write error.
func MigrateState(ctx context.Context, dir string, from, to int, changes json.RawMessage) (string, error) {
	if dir == "" || from < 0 || to <= 0 || to > maxLuaInteger || from == to {
		return "", errors.New("migration requires a state directory and a different positive target version")
	}
	batch, err := parseBatch(changes)
	if err != nil {
		return "", err
	}
	path, err := resolveStateFile(ctx, stateFilePath(dir))
	if err != nil {
		return "", err
	}
	parent, _ := filepath.Split(path)
	if parent == "" {
		parent = "."
	}
	lock, err := lockStateDir(ctx, parent)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	s, err := readState(ctx, path)
	if err != nil {
		return "", err
	}
	if s.Values == nil {
		return "", errors.New("no plugin state to migrate")
	}
	if err := s.checkVersion(from); err != nil {
		return "", err
	}
	now := time.Now()
	s.expire(now)
	s.Version = to
	s.apply(batch, now)
	for _, value := range s.Values {
		if err := ValidateJSONValue(value); err != nil {
			return "", fmt.Errorf("invalid state value: %w", err)
		}
	}
	write, err := s.prepareWrite()
	if err != nil {
		return "", err
	}
	backup, err := backupState(ctx, lock, path)
	if err != nil {
		return "", fmt.Errorf("back up plugin state: %w", err)
	}
	return backup, writeState(ctx, lock, path, write, nil, nil)
}

func backupState(ctx context.Context, dir *os.File, path string) (string, error) {
	src, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer src.Close()
	file, err := os.CreateTemp(dir.Name(), "state.json.backup-*")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(file, contextReader{ctx, src})
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err == nil {
		err = dir.Sync()
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}
