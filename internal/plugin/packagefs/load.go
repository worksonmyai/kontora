// Package packagefs reads Lua packages without evaluating their code.
package packagefs

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	maxFiles = 256
	maxBytes = 4 << 20
	entry    = "plugin.lua"
)

// Digest is the SHA-256 of the exact bytes that Pack writes. Workers must use
// Files instead of reopening paths after verification.
type Snapshot struct {
	Files  map[string][]byte
	Digest [sha256.Size]byte
}

func Load(path string) (Snapshot, error) {
	snapshot, err := load(path)
	if err != nil {
		return Snapshot{}, fmt.Errorf("load package %q: %w", path, err)
	}
	return snapshot, nil
}

func installedPath(path string) bool {
	return strings.EqualFold(filepath.Base(filepath.Dir(path)), "packages")
}

func load(path string) (Snapshot, error) {
	if path == "" {
		return Snapshot{}, errors.New("missing package path")
	}
	path = filepath.Clean(path)
	if installedPath(path) {
		return installed(filepath.Dir(path), filepath.Base(path))
	}
	file, err := openAt(unix.AT_FDCWD, path)
	if err != nil {
		return Snapshot{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	b := newBuilder()
	if info.IsDir() {
		err = b.walk(file, "")
	} else {
		err = b.addFile(entry, file, info)
	}
	if err != nil {
		return Snapshot{}, err
	}
	return b.snapshot(sourcePackage)
}

// Open each child relative to its open parent. A symlink swapped in between
// ReadDir and Openat must not redirect a read outside the package.
func openAt(parent int, name string) (*os.File, error) {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}

type builder struct {
	files map[string][]byte
	seen  map[string]string
	left  int64
	dirs  int
}

func newBuilder() *builder {
	return &builder{files: make(map[string][]byte), seen: make(map[string]string), left: maxBytes}
}

func (b *builder) walk(dir *os.File, prefix string) error {
	for {
		children, err := dir.ReadDir(32)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, child := range children {
			name := prefix + child.Name()
			if child.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("package contains symlink %q", name)
			}
			if err := b.readChild(dir, child.Name(), name); err != nil {
				return fmt.Errorf("package entry %q: %w", name, err)
			}
		}
	}
}

func (b *builder) readChild(parent *os.File, base, name string) error {
	file, err := openAt(int(parent.Fd()), base)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return b.addFile(name, file, info)
	}
	if !validName(name, true) {
		return fmt.Errorf("invalid directory %q", name)
	}
	b.seen[strings.ToLower(name)+"/"] = name
	b.dirs++
	if b.dirs > maxFiles {
		return errors.New("too many package directories")
	}
	return b.walk(file, name+"/")
}

func (b *builder) addFile(name string, file *os.File, info fs.FileInfo) error {
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular file")
	}
	if name == manifestName || strings.HasPrefix(name, "deps/") || name == "app.yaml" || strings.HasPrefix(name, "prompts/") {
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink != 1 {
			return errors.New("dependency and application files must not be hard links")
		}
	}
	return b.add(name, info.Size(), file)
}

var portableName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*(/[a-zA-Z0-9_][a-zA-Z0-9_.-]*)*$`)

func validName(name string, dir bool) bool {
	if len(name) > 100 || !portableName.MatchString(name) {
		return false
	}
	root, rest, nested := strings.Cut(name, "/")
	switch root {
	case "lib", "deps":
		return dir || nested && strings.HasSuffix(name, ".lua")
	case "tests":
		return dir || nested
	case "prompts":
		if dir {
			return !nested
		}
		return !strings.Contains(rest, "/") && strings.HasSuffix(rest, ".md")
	default:
		return !dir && (name == entry || name == manifestName || name == "app.yaml")
	}
}

// Linux and macOS must agree on which file a module name selects.
func (b *builder) reserve(name string) error {
	key := strings.ToLower(name)
	if prev, ok := b.seen[key]; ok {
		return fmt.Errorf("duplicate package path %q (already saw %q)", name, prev)
	}
	b.seen[key] = name
	return nil
}

func (b *builder) add(name string, size int64, src io.Reader) error {
	if !validName(name, false) {
		return fmt.Errorf("invalid package path %q: expected plugin.lua, lib/**/*.lua, tests/**, dependencies.json, deps/**/*.lua, app.yaml or prompts/*.md", name)
	}
	if len(b.files) >= maxFiles {
		return fmt.Errorf("package exceeds %d files", maxFiles)
	}
	if size < 0 || size > b.left {
		return fmt.Errorf("package exceeds %d bytes", maxBytes)
	}
	if err := b.reserve(name); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(src, size+1))
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return fmt.Errorf("size of %q changed while reading", name)
	}
	b.left -= size
	b.files[name] = data
	return nil
}

func (b *builder) snapshot(form packageForm) (Snapshot, error) {
	if _, ok := b.files[entry]; !ok {
		return Snapshot{}, errors.New("package is missing plugin.lua")
	}
	if err := b.dependencies(form); err != nil {
		return Snapshot{}, fmt.Errorf("%s: %w", manifestName, err)
	}
	h := sha256.New()
	if err := writeArchive(h, b.files); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Files: b.files, Digest: [sha256.Size]byte(h.Sum(nil))}, nil
}
