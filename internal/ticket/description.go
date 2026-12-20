package ticket

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// SplitDescription keeps the Notes heading and all later sections in the raw tail.
func SplitDescription(body string) (description, tail string) {
	lines := strings.Split(body, "\n")
	start, _ := notesSection(lines)
	if start < 0 {
		return body, ""
	}
	offset := 0
	for _, line := range lines[:start-1] {
		offset += len(line) + 1
	}
	return body[:offset], body[offset:]
}

// EditRevision excludes Notes. Lengths keep the fields distinct even when a
// description contains the same separators as the frontmatter.
func (t *Ticket) EditRevision() string {
	description, _ := SplitDescription(t.Body)
	h := sha256.New()
	for _, value := range []string{description, t.Pipeline, t.Path, t.Agent, t.Branch, t.BaseBranch} {
		fmt.Fprintf(h, "%d:", len(value))
		h.Write([]byte(value))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func ValidateDescription(description string) error {
	if _, tail := SplitDescription(description); tail != "" {
		return fmt.Errorf("description must not contain a ## Notes heading")
	}
	return nil
}

// SetDescription replaces the description without changing the raw tail.
func (t *Ticket) SetDescription(description string) error {
	if err := ValidateDescription(description); err != nil {
		return err
	}
	_, tail := SplitDescription(t.Body)
	// Keep the heading on its own line. Existing separator bytes belong to the prefix.
	if tail != "" && description != "" && !strings.HasSuffix(description, "\n") {
		description += "\n"
	}
	t.SetBody(description + tail)
	return nil
}
