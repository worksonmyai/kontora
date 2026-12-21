package packagefs

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// Each USTAR entry uses a 512-byte header and up to 511 bytes of padding.
// Two empty blocks terminate the archive.
const maxArchive = maxBytes + (maxFiles+1)*1024

func writeArchive(dst io.Writer, files map[string][]byte) error {
	w := tar.NewWriter(dst)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data := files[name]
		header := tar.Header{Name: name, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR, Size: int64(len(data)), Mode: 0o444}
		if err := w.WriteHeader(&header); err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	return w.Close()
}

// Pack never overwrites an existing file, including the source script.
func Pack(source, output string) (string, error) {
	snapshot, err := Load(source)
	if err != nil {
		return "", err
	}
	dir, err := os.Open(filepath.Dir(output))
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if _, err := publish(dir, filepath.Base(output), snapshot.Files); err != nil {
		return "", fmt.Errorf("pack %q: %w", output, err)
	}
	return hex.EncodeToString(snapshot.Digest[:]), nil
}

// Verify checks the package format. An empty expected digest only requests
// the digest of the local archive. Install always requires a trusted digest.
func Verify(path, expected string) (string, error) {
	snapshot, err := readArchive(unix.AT_FDCWD, path, expected)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(snapshot.Digest[:]), nil
}

func parseDigest(value string) (string, error) {
	if len(value) != 2*sha256.Size {
		return "", errors.New("expected a SHA-256 digest (64 hexadecimal digits)")
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", fmt.Errorf("invalid SHA-256 digest: %w", err)
	}
	return strings.ToLower(value), nil
}

func readArchive(parent int, path, expected string) (Snapshot, error) {
	file, err := openAt(parent, path)
	if err != nil {
		return Snapshot{}, err
	}
	defer file.Close()
	return verifyArchive(file, expected)
}

func verifyArchive(file *os.File, expected string) (Snapshot, error) {
	info, err := file.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxArchive {
		return Snapshot{}, fmt.Errorf("package archive must be a regular file of at most %d bytes", maxArchive)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxArchive+1))
	if err != nil {
		return Snapshot{}, err
	}
	if len(data) > maxArchive || int64(len(data)) != info.Size() {
		return Snapshot{}, errors.New("package archive changed size while reading")
	}
	digest := sha256.Sum256(data)
	if expected != "" {
		want, err := parseDigest(expected)
		if err != nil {
			return Snapshot{}, err
		}
		if hex.EncodeToString(digest[:]) != want {
			return Snapshot{}, fmt.Errorf("package SHA-256 mismatch: expected %s, got %x", want, digest)
		}
	}
	return decode(data, digest)
}

func decode(data []byte, digest [sha256.Size]byte) (Snapshot, error) {
	b := newBuilder()
	r := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Snapshot{}, fmt.Errorf("invalid package archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg || h.Format != tar.FormatUSTAR {
			return Snapshot{}, fmt.Errorf("expected a regular USTAR file at %q", h.Name)
		}
		if err := b.add(h.Name, h.Size, r); err != nil {
			return Snapshot{}, err
		}
	}
	snapshot, err := b.snapshot(packedPackage)
	if err != nil {
		return Snapshot{}, err
	}
	// The tar reader accepts trailing data and several encodings for the same
	// files. Only accept the bytes that Pack would produce for these files.
	if snapshot.Digest != digest {
		return Snapshot{}, errors.New("unexpected package encoding or trailing data; rebuild with kontora plugin pack")
	}
	return snapshot, nil
}
