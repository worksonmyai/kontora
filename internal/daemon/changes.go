package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/worksonmyai/kontora/internal/web"
)

// Parsed strings retain the Git output. Keep only the last comparison and
// skip it when the two commands return more than 1 MiB together.
const maxCachedChangesOutput = 1 << 20

type changesKey struct {
	repoPath, commonDir, baseCommit, branchCommit string
}

type cachedChanges struct {
	key       changesKey
	commits   []web.CommitInfo
	files     []web.FileChangeInfo
	cacheable bool
}

type changesFlight struct {
	done   chan struct{}
	result *cachedChanges
	err    error
}

type changesCache struct {
	mu      sync.Mutex
	last    *cachedChanges
	flights map[changesKey]*changesFlight
}

func (c *changesCache) get(key changesKey, compare func() (*cachedChanges, error)) (*cachedChanges, error) {
	c.mu.Lock()
	if last := c.last; last != nil && last.key == key {
		c.mu.Unlock()
		return last, nil
	}
	if flight := c.flights[key]; flight != nil {
		c.mu.Unlock()
		<-flight.done
		return flight.result, flight.err
	}
	if c.flights == nil {
		c.flights = make(map[changesKey]*changesFlight)
	}
	flight := &changesFlight{done: make(chan struct{})}
	c.flights[key] = flight
	c.mu.Unlock()

	flight.result, flight.err = compare()
	c.mu.Lock()
	delete(c.flights, key)
	if flight.err == nil && flight.result.cacheable {
		c.last = flight.result
	}
	close(flight.done)
	c.mu.Unlock()
	return flight.result, flight.err
}

// Grafts change ancestry. Attributes can change the line counts even when
// the file contents are identical.
func (key changesKey) canShare() bool {
	for _, name := range []string{"GIT_REPLACE_REF_BASE", "GIT_GRAFT_FILE", "GIT_SHALLOW_FILE", "GIT_ATTR_SOURCE"} {
		if _, ok := os.LookupEnv(name); ok {
			return false
		}
	}
	for _, path := range []string{
		filepath.Join(key.commonDir, "info", "grafts"),
		filepath.Join(key.commonDir, "info", "attributes"),
		filepath.Join(key.repoPath, ".gitattributes"),
	} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func (key changesKey) compare(git func(string, ...string) (string, error)) (*cachedChanges, error) {
	log, err := git(key.repoPath, "log", "--no-merges", "--format=%h%x09%s", key.baseCommit+".."+key.branchCommit, "--")
	if err != nil {
		return nil, err
	}
	numstat, err := git(key.repoPath, "diff", "--numstat", key.baseCommit+"..."+key.branchCommit, "--")
	if err != nil {
		return nil, err
	}
	// An attributes file can appear between rev-parse and diff.
	return &cachedChanges{
		key:       key,
		commits:   parseGitCommits(log),
		files:     parseGitNumstat(numstat),
		cacheable: len(log)+len(numstat) <= maxCachedChangesOutput && key.canShare(),
	}, nil
}

// A replacement or graft added after rev-parse must not enter the cache
// under the original commit IDs.
func runPlainChangesGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE="+os.DevNull, "GIT_SHALLOW_FILE=")
	out, err := cmd.Output()
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return "", fmt.Errorf("git %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(string(exit.Stderr)), err)
		}
		return "", err
	}
	return string(out), nil
}
