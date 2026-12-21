package session

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/worksonmyai/kontora/internal/runoutput"
)

// Capture limits apply to the copies `kontora result` keeps. A larger file
// stays a path reference.
const (
	MaxCaptureBytes      int64 = 100 << 20
	MaxInvocationCapture int64 = 250 << 20
	captureDirSuffix           = ".files"
	captureManifestName        = "manifest.json"
)

var (
	// ErrCaptureMismatch means the bytes of a reported path do not match the
	// sha256 the result declares for it.
	ErrCaptureMismatch = errors.New("reported file does not match its sha256")
	captureIDPattern   = regexp.MustCompile(`^(artifacts|documents)-[0-9]{1,4}$`)
)

type captureManifest struct {
	Invocation    string              `json:"invocation"`
	OutputsSHA256 string              `json:"outputs_sha256"`
	Files         []runoutput.Capture `json:"files"`
}

// CaptureDir is where the captures of the invocation with this result path live.
func CaptureDir(resultPath string) string { return resultPath + captureDirSuffix }

// RemoveCaptures deletes every capture directory under dir and keeps the
// logs and result files beside them.
func RemoveCaptures(dir string) error {
	var removed []error
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil
		case err != nil:
			return err
		case path != dir && d.IsDir() && strings.HasSuffix(d.Name(), captureDirSuffix):
			removed = append(removed, os.RemoveAll(path))
			return filepath.SkipDir
		}
		return nil
	})
	return errors.Join(append(removed, err)...)
}

// SafeInvocationID reports whether id can name a file under a logs directory.
func SafeInvocationID(id string) bool { return id != "" && safeInvocationComponent(id) }

// ValidCaptureID reports whether id can name a file in a capture directory.
func ValidCaptureID(id string) bool { return captureIDPattern.MatchString(id) }

func outputsDigest(outputs *runoutput.Outputs) (string, error) {
	data, err := json.Marshal(outputs)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

type capturePath struct {
	output string
	index  int
	path   string
	sha256 string
	media  string
}

func capturePaths(outputs *runoutput.Outputs) []capturePath {
	var out []capturePath
	for i, a := range outputs.Artifacts {
		if a.Path != "" {
			out = append(out, capturePath{"artifacts", i, a.Path, strings.ToLower(a.SHA256), a.MediaType})
		}
	}
	for i, d := range outputs.Documents {
		if d.Path != "" {
			out = append(out, capturePath{"documents", i, d.Path, "", ""})
		}
	}
	return out
}

// CaptureOutputs copies every regular file the outputs name by path from
// the invocation's worktree into its capture directory. It runs before the
// result is published, so the daemon never has to read the worktree. A
// path that is missing, not a regular file, outside the worktree or over
// the limit stays a reference only. A file whose bytes contradict a declared
// sha256 refuses the whole result.
func CaptureOutputs(inv Invocation, outputs *runoutput.Outputs) (int, error) {
	return captureOutputs(inv, outputs, MaxInvocationCapture)
}

func CaptureReview(inv Invocation, outputs *runoutput.Outputs) (int, error) {
	return captureOutputs(inv, outputs, MaxReviewBytes)
}

func captureOutputs(inv Invocation, outputs *runoutput.Outputs, limit int64) (int, error) {
	if inv.Worktree == "" || outputs == nil {
		return 0, nil
	}
	paths := capturePaths(outputs)
	if len(paths) == 0 {
		return 0, nil
	}
	digest, err := outputsDigest(outputs)
	if err != nil {
		return 0, err
	}
	final := CaptureDir(inv.ResultPath)
	if m, err := readCaptureManifest(final); err == nil {
		_, resultErr := os.Lstat(inv.ResultPath)
		if m.OutputsSHA256 == digest || resultErr == nil {
			// An identical resubmission, or a result that is already accepted, keeps the first capture.
			return len(m.Files), nil
		}
	}
	root, err := filepath.EvalSymlinks(inv.Worktree)
	if err != nil {
		return 0, nil
	}
	if err := os.MkdirAll(filepath.Dir(inv.ResultPath), 0o700); err != nil {
		return 0, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(inv.ResultPath), filepath.Base(final)+".tmp-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(tmp)
	m := captureManifest{Invocation: inv.ID, OutputsSHA256: digest}
	var total int64
	for _, p := range paths {
		c, err := captureOne(root, tmp, p, limit-total)
		if err != nil {
			return 0, err
		}
		if c != nil {
			total += c.Size
			m.Files = append(m.Files, *c)
		}
	}
	if len(m.Files) == 0 {
		return 0, nil
	}
	if err := writeCaptureManifest(tmp, m); err != nil {
		return 0, err
	}
	if _, err := os.Lstat(final); err == nil {
		old := final + ".old-" + randomSuffix()
		if err := os.Rename(final, old); err != nil {
			return 0, err
		}
		defer os.RemoveAll(old)
	}
	if err := os.Rename(tmp, final); err != nil {
		return 0, err
	}
	return len(m.Files), syncDir(filepath.Dir(final))
}

func captureOne(root, dir string, p capturePath, budget int64) (*runoutput.Capture, error) {
	full := filepath.Join(root, filepath.FromSlash(p.path))
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil || (resolved != root && !strings.HasPrefix(resolved, root+string(filepath.Separator))) {
		return nil, nil
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxCaptureBytes || info.Size() > budget {
		return nil, nil
	}
	src, err := os.Open(resolved)
	if err != nil {
		return nil, nil
	}
	defer src.Close()
	id := p.output + "-" + strconv.Itoa(p.index)
	dst, err := os.OpenFile(filepath.Join(dir, id), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, min(MaxCaptureBytes, budget)+1))
	syncErr := dst.Sync()
	closeErr := dst.Close()
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		return nil, err
	}
	if n > MaxCaptureBytes || n > budget {
		_ = os.Remove(filepath.Join(dir, id))
		return nil, nil
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if p.sha256 != "" && p.sha256 != sum {
		return nil, fmt.Errorf("outputs.%s[%d]: %w: %s", p.output, p.index, ErrCaptureMismatch, p.path)
	}
	media := p.media
	if media == "" {
		media, _, _ = strings.Cut(mime.TypeByExtension(path.Ext(p.path)), ";")
	}
	return &runoutput.Capture{ID: id, Output: p.output, Index: p.index, Path: p.path, Size: n, SHA256: sum, MediaType: media}, nil
}

// ReadCaptures returns the captures that belong to exactly this invocation
// and these accepted outputs, after checking every file. A capture written
// for different outputs, or a file that changed, is not returned.
func ReadCaptures(inv Invocation, outputs *runoutput.Outputs) ([]runoutput.Capture, error) {
	if outputs == nil || inv.ResultPath == "" {
		return nil, nil
	}
	dir := CaptureDir(inv.ResultPath)
	m, err := readCaptureManifest(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	digest, err := outputsDigest(outputs)
	if err != nil {
		return nil, err
	}
	if m.Invocation != inv.ID || m.OutputsSHA256 != digest {
		return nil, fmt.Errorf("capture does not belong to the accepted result")
	}
	wanted := map[string]capturePath{}
	for _, p := range capturePaths(outputs) {
		wanted[p.output+"-"+strconv.Itoa(p.index)] = p
	}
	var out []runoutput.Capture
	for _, c := range m.Files {
		p, ok := wanted[c.ID]
		if !ok || !ValidCaptureID(c.ID) || p.path != c.Path || p.output != c.Output || p.index != c.Index ||
			slices.ContainsFunc(out, func(o runoutput.Capture) bool { return o.ID == c.ID }) {
			return nil, fmt.Errorf("capture manifest does not match the accepted outputs")
		}
		if err := VerifyCapture(filepath.Join(dir, c.ID), c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// CapturePath returns the verified file of capture c for the invocation
// with this result path.
func CapturePath(resultPath string, c runoutput.Capture) (string, error) {
	if !ValidCaptureID(c.ID) {
		return "", os.ErrNotExist
	}
	p := filepath.Join(CaptureDir(resultPath), c.ID)
	return p, VerifyCapture(p, c)
}

// VerifyCapture checks that the file at p is regular and has c's size and digest.
func VerifyCapture(p string, c runoutput.Capture) error {
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != c.Size {
		return fmt.Errorf("capture %s changed", c.ID)
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != c.SHA256 {
		return fmt.Errorf("capture %s changed", c.ID)
	}
	return nil
}

func readCaptureManifest(dir string) (captureManifest, error) {
	var m captureManifest
	data, err := os.ReadFile(filepath.Join(dir, captureManifestName))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, err
	}
	return m, nil
}

func writeCaptureManifest(dir string, m captureManifest) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, captureManifestName), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	if err := errors.Join(writeErr, syncErr, f.Close()); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func randomSuffix() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
