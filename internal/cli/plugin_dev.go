package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/watcher"
)

// DevPlugin publishes only rendered fixture results. Browser requests cannot
// run callbacks, choose package files or connect to a configured board.
func DevPlugin(ctx context.Context, w io.Writer, target string) error {
	path := config.ExpandTilde(strings.TrimPrefix(target, "package:"))
	if path == "" {
		return errors.New("plugin dev requires a package directory")
	}
	root, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	watch, err := watcher.NewBatch(150*time.Millisecond, nil)
	if err != nil {
		return err
	}
	defer func() { _ = watch.Close() }()
	dirs := make(map[string]os.FileInfo)
	if _, err := watchDevPackage(watch, root, dirs); err != nil {
		return err
	}
	page, err := renderDevPackage(ctx, root)
	if err != nil {
		return fmt.Errorf("cannot preview package: %q", err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	preview := &devPreview{host: listener.Addr().String()}
	preview.page.Store(&devPage{body: page})
	server := &http.Server{Handler: preview, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	defer func() { _ = server.Close() }()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	if _, err := fmt.Fprintf(w, "Plugin preview: http://%s/\n", preview.host); err != nil {
		return err
	}

	// A directory replacement can remove its watch before the backend reports the new directory.
	topology := time.NewTicker(time.Second)
	defer topology.Stop()
	var watchFailed bool
	for {
		var checkDirs bool
		select {
		case <-ctx.Done():
			return nil
		case err := <-done:
			return err
		case err := <-watch.Errors():
			fmt.Fprintf(w, "Package watcher: %q\n", err)
			watch.Signal()
			continue
		case <-topology.C:
			checkDirs = true
		case <-watch.Events():
		}
		changed, err := watchDevPackage(watch, root, dirs)
		if checkDirs && !changed && watchFailed == (err != nil) {
			continue
		}
		watchFailed = err != nil
		var next []byte
		if err == nil {
			next, err = renderDevPackage(ctx, root)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			fmt.Fprintf(w, "Reload rejected: %q\n", err)
		} else {
			page = next
		}
		preview.page.Store(&devPage{body: page, rejected: err != nil})
	}
}

type devPage struct {
	body     []byte
	rejected bool
}

type devPreview struct {
	host string
	page atomic.Pointer[devPage]
}

func (p *devPreview) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != p.host || r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Read-only preview", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	page := p.page.Load()
	_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Kontora plugin preview</title>`)
	if page.rejected {
		_, _ = io.WriteString(w, `<p role="alert">Reload rejected. Showing the last successful preview. See the terminal for details.</p>`)
	}
	_, _ = w.Write(page.body)
}

func watchDevPackage(w *watcher.Watcher, root string, dirs map[string]os.FileInfo) (bool, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, errors.New("plugin dev requires a package directory")
	}
	next := watcher.PackageDirs(root, info)
	registered := make(map[string]bool, len(dirs))
	for _, path := range w.Dirs() {
		registered[path] = true
	}
	changed := false
	for path, old := range dirs {
		if current := next[path]; current == nil || !os.SameFile(old, current) || !registered[path] {
			if err := w.Remove(path); err != nil {
				return false, err
			}
			delete(dirs, path)
			changed = true
		}
	}
	for path, current := range next {
		if dirs[path] == nil {
			if err := w.Add(path); err != nil {
				_ = w.Remove(path)
				return false, err
			}
			dirs[path] = current
			changed = true
		}
	}
	return changed, nil
}
