package pluginwire

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const WebViewKindHumanReviewQueue = "human_review_queue"

const maxWebViewLabelRunes = 64

var webViewIDPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)

func ValidateWebViews(views []WebViewDescriptor) error {
	seen := make(map[string]bool, len(views))
	for i, v := range views {
		switch {
		case !webViewIDPattern.MatchString(v.ID):
			return fmt.Errorf("web_views[%d].id must be a lowercase slug starting with a letter (for example, review-outcomes)", i+1)
		case seen[v.ID]:
			return fmt.Errorf("web_views[%d]: duplicate id %q", i+1, v.ID)
		case v.Kind != WebViewKindHumanReviewQueue:
			return fmt.Errorf("web_views[%d].kind: unknown kind %q", i+1, v.Kind)
		case !validWebViewLabel(v.Label):
			return fmt.Errorf("web_views[%d].label must be 1 to %d characters of plain text without surrounding whitespace", i+1, maxWebViewLabelRunes)
		}
		seen[v.ID] = true
	}
	return nil
}

func validWebViewLabel(label string) bool {
	return label != "" && strings.TrimSpace(label) == label && utf8.ValidString(label) &&
		utf8.RuneCountInString(label) <= maxWebViewLabelRunes &&
		!strings.ContainsFunc(label, func(r rune) bool { return !unicode.IsGraphic(r) })
}
