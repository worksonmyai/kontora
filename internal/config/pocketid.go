package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// PocketID is resolved once at startup and deliberately not part of Config.
type PocketID struct {
	IssuerURL    string
	ClientID     string
	ClientSecret string
}

// LoadPocketID loads native sign-in credentials without including file contents
// or configured values in diagnostics. Both the YAML and any credential files
// must be private regular files at absolute paths.
func LoadPocketID(path string) (PocketID, error) {
	data, err := readPocketIDFile(path, 64*1024)
	if err != nil {
		return PocketID{}, fmt.Errorf("read Pocket ID config: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil || len(doc.Content) != 1 ||
		doc.Content[0].Kind != yaml.MappingNode || doc.Content[0].ShortTag() != "!!map" {
		// YAML parser errors can quote arbitrary parts of the document.
		return PocketID{}, errors.New("expected a YAML mapping in the Pocket ID config")
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return PocketID{}, errors.New("expected one YAML document in the Pocket ID config")
	}

	var creds PocketID
	dest := map[string]*string{
		"issuer_url": &creds.IssuerURL, "client_id": &creds.ClientID, "client_secret": &creds.ClientSecret,
	}
	fields := doc.Content[0].Content
	for i := 0; i < len(fields); i += 2 {
		key, value := fields[i], fields[i+1]
		out, known := dest[key.Value]
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || !known {
			return PocketID{}, errors.New("unknown field in the Pocket ID config")
		}
		if *out != "" {
			return PocketID{}, fmt.Errorf("duplicate %s in the Pocket ID config", key.Value)
		}
		if key.Value == "issuer_url" {
			if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!str" || !validPocketIDIssuer(value.Value) {
				return PocketID{}, errors.New("issuer_url must be an HTTPS URL without user info, query or fragment")
			}
			*out = value.Value
			continue
		}
		*out, err = pocketIDCredential(value)
		if err != nil {
			return PocketID{}, fmt.Errorf("read Pocket ID %s: %w", key.Value, err)
		}
	}
	if creds.IssuerURL == "" || creds.ClientID == "" || creds.ClientSecret == "" {
		return PocketID{}, errors.New("set issuer_url, client_id and client_secret in the Pocket ID config")
	}
	return creds, nil
}

func validPocketIDIssuer(issuer string) bool {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(issuer, "?#") || strings.ContainsFunc(issuer, unicode.IsSpace) || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	return true
}

func pocketIDCredential(value *yaml.Node) (string, error) {
	var line string
	switch {
	case value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str":
		line = value.Value
	case value.Kind == yaml.MappingNode && value.ShortTag() == "!!map" && len(value.Content) == 2:
		key, path := value.Content[0], value.Content[1]
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || key.Value != "file" ||
			path.Kind != yaml.ScalarNode || path.ShortTag() != "!!str" {
			return "", errors.New("expected a string or a mapping with one file key")
		}
		data, err := readPocketIDFile(path.Value, 8*1024)
		if err != nil {
			return "", fmt.Errorf("file: %w", err)
		}
		line = string(data)
	default:
		return "", errors.New("expected a string or a mapping with one file key")
	}
	if withoutLF, ok := strings.CutSuffix(line, "\n"); ok {
		line = strings.TrimSuffix(withoutLF, "\r")
	}
	if !utf8.ValidString(line) || strings.TrimSpace(line) == "" || strings.ContainsFunc(line, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) {
		return "", errors.New("must contain one nonempty line")
	}
	return line, nil
}

func readPocketIDFile(path string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return nil, errors.New("path must be absolute")
	}
	unreadable := errors.New("could not read file")
	check := func(info os.FileInfo) error {
		if !info.Mode().IsRegular() {
			return errors.New("must be a regular file, not a symlink")
		}
		if mode := info.Mode().Perm(); mode&0o077 != 0 || mode&0o400 == 0 {
			return errors.New("must be owner-readable with no group or other permissions (e.g. 0600)")
		}
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, unreadable
	}
	if err := check(info); err != nil {
		return nil, err
	}
	// Recheck on the descriptor in case the path was replaced; neither a
	// symlink nor a FIFO introduced between Lstat and Open can redirect/block us.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, unreadable
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, unreadable
	}
	if err := check(info); err != nil {
		return nil, err
	}
	if err := checkPocketIDFileACL(file); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, unreadable
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("must be at most %d KiB", limit/1024)
	}
	return data, nil
}
