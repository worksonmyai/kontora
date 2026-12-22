package artifact

import (
	"errors"
	"html"
	"regexp"
	"strings"

	"github.com/evanw/esbuild/pkg/api"
)

// Keep the author's document verbatim (including SVG, template contents and
// global classic scripts). Scan tags for resource declarations, skipping
// comments and raw-text bodies. This is a build diagnostic, not a sanitizer.
var (
	htmlStart = regexp.MustCompile(`(?is)^\s*(<!doctype\s+html\s*>)?\s*(?:<html\b[^>]*>\s*)?(?:<head\b[^>]*>)?`)
	htmlTag   = regexp.MustCompile(`(?is)<!--.*?-->|<([a-z][\w:-]*)((?:[^"'<>]|"[^"]*"|'[^']*')*)>`)
	htmlAttr  = regexp.MustCompile(`(?s)\s+([^\s=/>]+)\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
	endScript = regexp.MustCompile(`(?i)</script\s*>`)
	endStyle  = regexp.MustCompile(`(?i)</style\s*>`)
)

func buildHTML(source, assets string) ([]byte, error) {
	start := htmlStart.FindStringSubmatchIndex(source)
	prefix := source[:start[1]]
	if start[2] == -1 {
		prefix = "<!doctype html>" + prefix
	}
	if !strings.HasPrefix(strings.TrimSpace(source), "<") {
		return nil, errors.New("artifact.html:1: expected HTML markup")
	}
	view := viewport
	hasMarkup := false
	for pos := 0; pos < len(source); {
		tag := htmlTag.FindStringSubmatchIndex(source[pos:])
		if tag == nil {
			break
		}
		if tag[2] == -1 { // comment
			pos += tag[1]
			continue
		}
		hasMarkup = true
		name := strings.ToLower(source[pos+tag[2] : pos+tag[3]])
		attrs := attributes(source[pos+tag[4] : pos+tag[5]])
		if err := checkAttributes(name, attrs); err != nil {
			return nil, sourceError("artifact.html", source, pos+tag[0], err.Error())
		}
		if name == "meta" && strings.EqualFold(attrs["name"], "viewport") {
			view = ""
		}
		pos += tag[1]
		if name == "script" || name == "style" {
			next, err := checkBlock(source, pos, name, attrs["type"])
			if err != nil {
				return nil, err
			}
			pos = next
		}
	}
	if !hasMarkup {
		return nil, errors.New("artifact.html:1: expected an HTML element")
	}
	return []byte(prefix + pagePolicy + view + assets + source[start[1]:]), nil
}

func attributes(text string) map[string]string {
	attrs := make(map[string]string)
	for _, pair := range htmlAttr.FindAllStringSubmatch(text, -1) {
		attrs[strings.ToLower(pair[1])] = strings.TrimSpace(html.UnescapeString(strings.Trim(pair[2], `"'`)))
	}
	return attrs
}

func inlineURL(url string) bool {
	return strings.HasPrefix(url, "#") || strings.HasPrefix(strings.ToLower(url), "data:")
}

func checkAttributes(name string, attrs map[string]string) error {
	if name == "base" || (name == "meta" && strings.EqualFold(attrs["http-equiv"], "refresh")) {
		return errors.New("base URLs and redirects are not allowed in offline artifacts")
	}
	for key, value := range attrs {
		switch key {
		case "src", "srcset", "poster", "href", "xlink:href", "background", "action", "formaction":
		case "data":
			if name != "object" {
				continue
			}
		case "fill", "stroke", "filter", "clip-path", "mask", "marker-start", "marker-mid", "marker-end":
			if hasExternalURL(value) {
				return errors.New("external SVG resource is not allowed")
			}
			continue
		case "style":
			if strings.Contains(strings.ToLower(value), "url(") {
				if _, err := bundle("a{"+value+"}", "style.css", api.LoaderCSS, "", api.FormatDefault); err != nil {
					return err
				}
			}
			continue
		default:
			continue
		}
		if !inlineURL(value) || name == "script" || name == "link" || key == "srcset" {
			return errors.New("external " + name + " " + key + " is not allowed; inline resources instead")
		}
	}
	return nil
}

func checkBlock(source string, pos int, name, kind string) (int, error) {
	end := endScript
	if name == "style" {
		end = endStyle
	}
	closeTag := end.FindStringIndex(source[pos:])
	if closeTag == nil {
		return 0, sourceError("artifact.html", source, pos, "missing </"+name+">")
	}
	// Preserve source lines in the compiler's diagnostics.
	body := strings.Repeat("\n", strings.Count(source[:pos], "\n")) + source[pos:pos+closeTag[0]]
	next := pos + closeTag[1]
	if name == "style" {
		_, err := bundle(body, "artifact.html", api.LoaderCSS, "", api.FormatDefault)
		return next, err
	}
	format := api.FormatDefault
	switch strings.ToLower(kind) {
	case "application/json", "application/ld+json":
		return next, nil
	case "module":
		format = api.FormatESModule
	case "", "application/javascript", "text/javascript":
	default:
		return 0, sourceError("artifact.html", source, pos, "unsupported script type")
	}
	if err := checkScript(body, "artifact.html", api.LoaderJS); err != nil {
		return 0, err
	}
	_, err := bundle(body, "artifact.html", api.LoaderJS, "", format)
	return next, err
}
