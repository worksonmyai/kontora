package web

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	pathpkg "path"
	"strconv"
	"strings"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/runoutput"
)

// attachmentUploadPath is the one route that takes raw file bytes.
const attachmentUploadPath = "/api/attachments"

// AttachmentService keeps uploaded files and serves a ticket's files.
type AttachmentService interface {
	StageAttachment(ctx context.Context, body io.Reader, meta attachments.Meta) (attachments.Staged, error)
	OpenTicketAttachment(ctx context.Context, ticketID, attachmentID string) (path string, meta attachments.Meta, err error)
}

// handleStageAttachment reads exactly the declared bytes. The client names
// the file by its metadata; the daemon never reads a path from the request.
func (s *Server) handleStageAttachment(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.svc.(AttachmentService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "attached files require the daemon")
		return
	}
	q := r.URL.Query()
	size, err := strconv.ParseInt(q.Get("size"), 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "size must be a whole number of bytes")
		return
	}
	meta := attachments.Meta{Name: q.Get("name"), Size: size, SHA256: q.Get("sha256"), MediaType: q.Get("media_type")}
	if err := meta.Validate(); err != nil {
		writeAttachmentError(w, err)
		return
	}
	if r.ContentLength >= 0 && r.ContentLength != size {
		writeJSONError(w, http.StatusBadRequest, "Content-Length does not match the declared size")
		return
	}
	staged, err := svc.StageAttachment(r.Context(), http.MaxBytesReader(w, r.Body, size+1), meta)
	if err != nil {
		writeAttachmentError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, staged)
}

func writeAttachmentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, attachments.ErrTooLarge):
		writeJSONError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, attachments.ErrInvalid), errors.Is(err, attachments.ErrCorrupt):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, attachments.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "file not found")
	default:
		writeServiceError(w, err)
	}
}

// handleTicketAttachment serves a ticket's file as a download. The response
// is never rendered inline, whatever the file claims to be.
func (s *Server) handleTicketAttachment(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, ok := s.svc.(AttachmentService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "attached files require the daemon")
		return
	}
	path, meta, err := svc.OpenTicketAttachment(r.Context(), r.PathValue("id"), r.PathValue("attachment"))
	if err != nil {
		if errors.Is(err, ErrTicketNotFound) {
			writeJSONError(w, http.StatusNotFound, "file not found")
			return
		}
		writeAttachmentError(w, err)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "file not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() != meta.Size {
		writeJSONError(w, http.StatusNotFound, "file not found")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": meta.Name}))
	w.Header().Set("X-Kontora-SHA256", meta.SHA256)
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// CaptureService serves files Kontora captured from a run's reported outputs.
type CaptureService interface {
	OpenTicketCapture(ctx context.Context, ticketID, invocationID, captureID string) (path string, capture runoutput.Capture, err error)
}

// previewTypes are the formats a browser may show inline. The bytes decide,
// not the reported media type or name, and no format that can run script
// is ever on the list.
var previewTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true,
	"video/mp4": true, "video/webm": true,
}

// previewType is the inline type for a captured file's first bytes, or "".
func previewType(head []byte) string {
	t, _, _ := strings.Cut(http.DetectContentType(head), ";")
	if previewTypes[t] {
		return t
	}
	return ""
}

const captureCSP = "default-src 'none'; sandbox"

// handleTicketCapture serves a captured run file. With ?view=1 an image or
// video is served inline for a preview; every other file is a download.
func (s *Server) handleTicketCapture(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, ok := s.svc.(CaptureService)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "captured files require the daemon")
		return
	}
	path, c, err := svc.OpenTicketCapture(r.Context(), r.PathValue("id"), r.PathValue("invocation"), r.PathValue("capture"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "file not found")
		return
	}
	f, err := os.Open(path)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "file not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() != c.Size {
		writeJSONError(w, http.StatusNotFound, "file not found")
		return
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		writeJSONError(w, http.StatusNotFound, "file not found")
		return
	}
	name := pathpkg.Base(c.Path)
	w.Header().Set("X-Kontora-SHA256", c.SHA256)
	w.Header().Set("Content-Security-Policy", captureCSP)
	if preview := previewType(head[:n]); preview != "" && r.URL.Query().Get("view") == "1" {
		w.Header().Set("Content-Type", preview)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	http.ServeContent(w, r, "", info.ModTime(), f)
}
