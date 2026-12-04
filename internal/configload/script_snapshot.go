package configload

import (
	"context"
	"crypto/sha256"
	"io"
	"path/filepath"
	"time"
)

// ScriptChanged compares a startup runtime's source with the file after the daemon attaches its watch.
func ScriptChanged(ctx context.Context, path string, hash [sha256.Size]byte) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	result := make(chan bool, 1)
	go func() {
		file, err := scriptFile(path).Open(filepath.Base(path))
		if err != nil {
			result <- true
			return
		}
		defer file.Close()
		digest := sha256.New()
		_, err = io.Copy(digest, file)
		result <- err != nil || [sha256.Size]byte(digest.Sum(nil)) != hash
	}()
	select {
	case changed := <-result:
		return changed
	case <-ctx.Done():
		return true
	}
}
