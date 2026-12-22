package web

import (
	"io"
	"net/http"
)

const artifactViewerCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; frame-src data:; frame-ancestors 'self'; base-uri 'none'; form-action 'none'; worker-src 'none'"

// A sandboxed document can still navigate itself. Until both engines prevent
// outbound requests, only the trusted shell runs scripts, never the capture.
func serveArtifactViewer(w http.ResponseWriter, _ *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", artifactViewerCSP)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
	_, _ = io.WriteString(w, artifactViewer)
}

const artifactViewer = `<!doctype html><meta charset="utf-8"><title>Artifact source</title>
<style>html,body,iframe{border:0;margin:0;width:100%;height:100%;display:block;color-scheme:light dark}</style>
<iframe sandbox title="Saved HTML source"></iframe>
<script>
function show(event) {
  if (event.origin !== location.origin || event.source !== parent || typeof event.data?.source !== 'string') return;
  removeEventListener('message', show);
  const pre = document.createElement('pre');
  pre.style.cssText = 'white-space:pre-wrap;overflow-wrap:anywhere';
  pre.textContent = event.data.source;
  document.querySelector('iframe').srcdoc = '<!doctype html><style>html{color-scheme:light dark}</style>' + pre.outerHTML;
}
if (window !== parent) addEventListener('message', show);
</script>`
