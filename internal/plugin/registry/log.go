package registry

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

const logLimit = 10 << 20

func (r *Registry) logger(name string) *slog.Logger {
	if r.logsDir == "" {
		return nil
	}
	if r.logFiles == nil {
		dir, lock, err := claimLogDir(filepath.Join(r.logsDir, "plugins"))
		if err != nil {
			if r.log != nil {
				r.log.Warn("opening plugin log directory failed", "err", err)
			}
			return nil
		}
		r.logsDir, r.logLock = dir, lock
		r.logFiles = make(map[string]*logFile)
		if lock == nil && r.log != nil {
			r.log.Info("using a separate plugin log directory", "path", dir)
		}
	}
	writer := r.logFiles[name]
	if writer == nil {
		writer = &logFile{path: filepath.Join(r.logsDir, pluginLogName(name)), log: r.log}
		r.logFiles[name] = writer
	}
	return slog.New(slog.NewTextHandler(writer, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func (r *Registry) closeLogs() {
	// A Lua call can time out before its log write finishes.
	for _, f := range r.logFiles {
		f.mu.Lock()
		f.closed = true
		f.mu.Unlock()
	}
	if r.logLock != nil {
		_ = r.logLock.Close()
	}
}

func claimLogDir(dir string) (string, *os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	// Keep the lock file across restarts so every registry locks the same inode.
	lock, err := os.OpenFile(filepath.Join(dir, ".owner.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err == nil {
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return dir, lock, nil
		}
		_ = lock.Close()
	}
	privateDir, fallbackErr := os.MkdirTemp(dir, ".registry-")
	if fallbackErr != nil {
		return "", nil, errors.Join(err, fallbackErr)
	}
	return privateDir, nil, nil
}

func pluginLogName(name string) string {
	// Keep hashed names separate from plain names, even on a case-insensitive filesystem.
	if len(name) <= 255-len(".log.1") && strings.IndexFunc(name, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.'
	}) == -1 {
		return name + ".log"
	}
	return fmt.Sprintf("~%x.log", sha256.Sum256([]byte(name)))
}

type logFile struct {
	path   string
	log    *slog.Logger
	mu     sync.Mutex
	closed bool
}

func (f *logFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return 0, os.ErrClosed
	}
	n, err := f.write(p)
	f.mu.Unlock()
	if err != nil && f.log != nil {
		f.log.Warn("writing plugin log failed", "path", f.path, "err", err)
	}
	return n, err
}

func (f *logFile) write(p []byte) (int, error) {
	size := len(p)
	if size > logLimit {
		const suffix = " [truncated]\n"
		p = append(append(make([]byte, 0, logLimit), p[:logLimit-len(suffix)]...), suffix...)
	}
	info, err := os.Stat(f.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			return 0, err
		}
	case err != nil:
		return 0, err
	case info.Size()+int64(len(p)) > logLimit:
		if err := os.Rename(f.path, f.path+".1"); err != nil {
			return 0, err
		}
	}
	file, err := os.OpenFile(f.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := file.Write(p)
	if n == len(p) {
		n = size
	}
	return n, errors.Join(err, file.Close())
}
