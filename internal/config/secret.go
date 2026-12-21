package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

// WebTokenSource is the configured source. A token read from a file or the
// server environment never enters Config.
type WebTokenSource struct {
	Literal string
	File    string
}

func unalias(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}

func invalidWebTokenSource() error {
	return errors.New("web.token must be a scalar or a mapping with one file key and an absolute or ~/ path")
}

func (s *WebTokenSource) UnmarshalYAML(node *yaml.Node) error {
	node = unalias(node)
	switch {
	case node.IsZero(), node.Kind == yaml.ScalarNode:
		var literal string
		if err := node.Decode(&literal); err != nil {
			return invalidWebTokenSource()
		}
		*s = WebTokenSource{Literal: literal}
	case node.Kind == yaml.MappingNode:
		if node.ShortTag() != "!!map" || len(node.Content) != 2 {
			return invalidWebTokenSource()
		}
		key, path := unalias(node.Content[0]), unalias(node.Content[1])
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || key.Value != "file" ||
			path.Kind != yaml.ScalarNode || path.ShortTag() != "!!str" ||
			!validTokenFilePath(path.Value) {
			return invalidWebTokenSource()
		}
		*s = WebTokenSource{File: path.Value}
	default:
		return invalidWebTokenSource()
	}
	return nil
}

func (s WebTokenSource) MarshalYAML() (any, error) {
	if s.File != "" {
		return map[string]string{"file": s.File}, nil
	}
	return s.Literal, nil
}

func validateWebTokenHeader(value, source string) error {
	if strings.ContainsFunc(value, func(r rune) bool { return (r < ' ' && r != '\t') || r == 0x7f }) {
		return fmt.Errorf("%s contains an invalid HTTP header character", source)
	}
	return nil
}

// ResolveToken selects the daemon's startup credential. The caller supplies
// a trimmed override. Files are read only for an enabled listener.
func (w Web) ResolveToken(override string) (string, error) {
	if override != "" {
		if err := validateWebTokenHeader(override, ServerTokenEnvVar); err != nil {
			return "", err
		}
		return override, nil
	}
	if w.Token.File == "" {
		return w.Token.Literal, nil
	}
	if w.Enabled == nil || !*w.Enabled {
		return "", nil
	}
	value, err := readWebTokenFile(ExpandTilde(w.Token.File))
	if err != nil {
		return "", fmt.Errorf("web.token file %q: %w", w.Token.File, err)
	}
	return value, nil
}

func validTokenFilePath(path string) bool {
	return (filepath.IsAbs(path) || strings.HasPrefix(path, "~/")) && !strings.ContainsRune(path, 0)
}

// ReadPeerToken reads only the configured file. A web login override must never supply a peer credential.
func ReadPeerToken(path string) (string, error) {
	return readWebTokenFile(ExpandTilde(path))
}

const maxWebTokenFileSize = 8 * 1024

func readWebTokenFile(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("path must resolve to an absolute path")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("must be a regular file")
	}
	// The path may now point to a different file. Do not block on a FIFO.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("must be a regular file")
	}
	tooLarge := errors.New("must be at most 8 KiB")
	if info.Size() > maxWebTokenFileSize {
		return "", tooLarge
	}
	data, err := io.ReadAll(io.LimitReader(file, maxWebTokenFileSize))
	if err != nil {
		return "", err
	}
	if len(data) == maxWebTokenFileSize {
		// Check for growth without reading past the limit. A pseudo-file with
		// an unreported size may also have been cut off.
		info, err := file.Stat()
		if err != nil {
			return "", err
		}
		if info.Size() != maxWebTokenFileSize {
			return "", tooLarge
		}
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		return "", errors.New("is empty")
	}
	if strings.ContainsFunc(value, func(r rune) bool { return r < '!' || r > '~' }) {
		return "", errors.New("must contain only printable ASCII without spaces")
	}
	return value, nil
}

// ResolveSecret reads the credential a notification channel names. It lives
// here so the daemon, which builds the channel, and `kontora doctor`, which
// predicts whether it will build, answer the question the same way: the two had
// drifted, and doctor reported a file holding one newline as fine.
//
// Nothing stores the result: no token enters Config, which is what `kontora
// config` prints and what a reload re-decodes.
//
// An empty result is not an error here. Config validation requires a source
// for Telegram, Mattermost, and plugin channel types that require a credential.
func (c NotifyChannel) ResolveSecret() (string, error) {
	switch {
	case c.SecretEnv != "":
		v := os.Getenv(c.SecretEnv)
		if v == "" {
			return "", fmt.Errorf("$%s is empty or unset", c.SecretEnv)
		}
		return v, nil
	case c.SecretFile != "":
		path := ExpandTilde(c.SecretFile)
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("reading %s: %w", path, err)
		}
		v := strings.TrimSpace(string(data))
		if v == "" {
			return "", fmt.Errorf("%s is empty", path)
		}
		return v, nil
	default:
		return "", nil
	}
}

// SecretSource names where a channel's credential comes from, for a log line or
// a doctor row. It is the name of the source, never the value.
func (c NotifyChannel) SecretSource() string {
	switch {
	case c.SecretEnv != "":
		return "$" + c.SecretEnv
	case c.SecretFile != "":
		return c.SecretFile
	default:
		return "none"
	}
}
