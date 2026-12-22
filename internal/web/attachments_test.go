package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/attachments"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/tmux"
)

type attachmentMockService struct {
	*mockService
	store  *attachments.Store
	ticket string
	files  map[string]attachments.Attachment
}

func (m *attachmentMockService) StageAttachment(_ context.Context, body io.Reader, meta attachments.Meta) (attachments.Staged, error) {
	return m.store.Stage(body, meta, nowForTest())
}

func (m *attachmentMockService) OpenTicketAttachment(_ context.Context, ticketID, attachmentID string) (string, attachments.Meta, error) {
	a, ok := m.files[attachmentID]
	if !ok || ticketID != m.ticket {
		return "", attachments.Meta{}, ErrTicketNotFound
	}
	path, err := m.store.Path(ticketID, "gen", a.ID, a.Meta)
	return path, a.Meta, err
}

func uploadRequest(t *testing.T, srv *Server, token, contentType string, meta attachments.Meta, body []byte) (int, []byte) {
	t.Helper()
	q := url.Values{"name": {meta.Name}, "size": {strconv.FormatInt(meta.Size, 10)}, "sha256": {meta.SHA256}}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s/api/attachments?%s", srv.Addr(), q.Encode()), bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, data
}

func TestAttachmentUploadAndDownload(t *testing.T) {
	data := append([]byte("PK\x03\x04\x00\xff"), bytes.Repeat([]byte{0, 1, 0xfe}, 1000)...)
	sum := sha256.Sum256(data)
	meta := attachments.Meta{Name: "chat settings.zip", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	files, err := attachments.Open(t.TempDir(), "/board")
	require.NoError(t, err)
	svc := &attachmentMockService{mockService: &mockService{}, store: files, ticket: "kon-abcd", files: map[string]attachments.Attachment{}}
	const token = "synthetic-test-token"
	srv := startTestServer(t, svc, NewSSEBroker(), token, tmux.DefaultSessionName)

	status, _ := uploadRequest(t, srv, "", "application/octet-stream", meta, data)
	assert.Equal(t, http.StatusUnauthorized, status)
	status, _ = uploadRequest(t, srv, token, "text/plain", meta, data)
	assert.Equal(t, http.StatusUnsupportedMediaType, status, "a CORS-simple type cannot carry file bytes")
	status, _ = uploadRequest(t, srv, token, "application/octet-stream", meta, data[:len(data)-1])
	assert.Equal(t, http.StatusBadRequest, status)
	bad := meta
	bad.Name = "../escape.zip"
	status, _ = uploadRequest(t, srv, token, "application/octet-stream", bad, data)
	assert.Equal(t, http.StatusBadRequest, status)

	status, body := uploadRequest(t, srv, token, "application/octet-stream", meta, data)
	require.Equal(t, http.StatusCreated, status, string(body))
	var staged attachments.Staged
	require.NoError(t, json.Unmarshal(body, &staged))
	published, err := files.Publish("kon-abcd", "gen", map[string]attachments.Staged{"handoff": staged}, nowForTest())
	require.NoError(t, err)
	svc.files[published["handoff"].ID] = published["handoff"]

	download := func(path, auth string) (int, http.Header, []byte) {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s%s", srv.Addr(), path), nil)
		require.NoError(t, err)
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header, body
	}
	path := "/api/tickets/kon-abcd/files/" + published["handoff"].ID
	status, _, body = download(path, "")
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.NotContains(t, string(body), "PK")
	status, header, body := download(path, token)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, data, body)
	assert.Equal(t, "application/octet-stream", header.Get("Content-Type"))
	assert.Equal(t, `attachment; filename="chat settings.zip"`, header.Get("Content-Disposition"))
	assert.Equal(t, "nosniff", header.Get("X-Content-Type-Options"))

	status, _, body = download("/api/tickets/kon-efgh/files/"+published["handoff"].ID, token)
	assert.Equal(t, http.StatusNotFound, status)
	assert.NotContains(t, string(body), "PK")

	blob := filepath.Join(filepath.Dir(mustAttachmentPath(t, files, published["handoff"])), published["handoff"].ID)
	require.NoError(t, os.WriteFile(blob, bytes.Repeat([]byte("x"), len(data)), 0o600))
	status, _, body = download(path, token)
	assert.Equal(t, http.StatusBadRequest, status, "corrupt bytes are never served")
	assert.NotContains(t, string(body), "xxxx")
}

func mustAttachmentPath(t *testing.T, files *attachments.Store, a attachments.Attachment) string {
	t.Helper()
	path, err := files.Path("kon-abcd", "gen", a.ID, a.Meta)
	require.NoError(t, err)
	return path
}

func nowForTest() time.Time { return time.Now() }

type captureMockService struct {
	*mockService
	t     *testing.T
	files map[string]string
}

func (m *captureMockService) OpenTicketCapture(_ context.Context, ticketID, invocationID, captureID string) (string, runoutput.Capture, error) {
	path, ok := m.files[ticketID+"/"+invocationID+"/"+captureID]
	if !ok {
		return "", runoutput.Capture{}, ErrTicketNotFound
	}
	info, err := os.Stat(path)
	require.NoError(m.t, err)
	return path, runoutput.Capture{ID: captureID, Path: "out/" + filepath.Base(path), Size: info.Size(), SHA256: "ab"}, nil
}

func TestTicketCaptureServesOnlyPreviewableFormatsInline(t *testing.T) {
	dir := t.TempDir()
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, data, 0o600))
		return p
	}
	svc := &captureMockService{mockService: &mockService{}, t: t, files: map[string]string{
		"kon-abcd/inv-1/artifacts-0": write("shot.png", png),
		"kon-abcd/inv-1/documents-0": write("report.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)),
		"kon-abcd/inv-1/documents-1": write("page.html", []byte("<!doctype html><script>alert(1)</script>")),
	}}
	const token = "synthetic-test-token"
	srv := startTestServer(t, svc, NewSSEBroker(), token, tmux.DefaultSessionName)
	get := func(path, auth string) (int, http.Header, []byte) {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s%s", srv.Addr(), path), nil)
		require.NoError(t, err)
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header, body
	}
	t.Run("viewer requires authentication and serves only the shell", func(t *testing.T) {
		status, _, _ := get("/api/artifact-viewer", "")
		require.Equal(t, http.StatusUnauthorized, status)
		status, header, body := get("/api/artifact-viewer?source=untrusted", token)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, artifactViewerCSP, header.Get("Content-Security-Policy"))
		assert.Equal(t, "SAMEORIGIN", header.Get("X-Frame-Options"))
		assert.Equal(t, artifactViewer, string(body))
	})
	for _, tc := range []struct {
		name, path, auth    string
		status              int
		contentType, inline string
	}{
		{"no token", "/api/tickets/kon-abcd/runs/inv-1/files/artifacts-0?view=1", "", http.StatusUnauthorized, "", ""},
		{"image preview", "/api/tickets/kon-abcd/runs/inv-1/files/artifacts-0?view=1", token, http.StatusOK, "image/png", "inline"},
		{"image download", "/api/tickets/kon-abcd/runs/inv-1/files/artifacts-0", token, http.StatusOK, "application/octet-stream", "attachment"},
		{"svg is never inline", "/api/tickets/kon-abcd/runs/inv-1/files/documents-0?view=1", token, http.StatusOK, "application/octet-stream", "attachment"},
		{"html is never inline", "/api/tickets/kon-abcd/runs/inv-1/files/documents-1?view=1", token, http.StatusOK, "application/octet-stream", "attachment"},
		{"other ticket", "/api/tickets/kon-efgh/runs/inv-1/files/artifacts-0", token, http.StatusNotFound, "", ""},
		{"other run", "/api/tickets/kon-abcd/runs/inv-2/files/artifacts-0", token, http.StatusNotFound, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, header, body := get(tc.path, tc.auth)
			require.Equal(t, tc.status, status, string(body))
			if tc.status != http.StatusOK {
				assert.NotContains(t, string(body), "PNG")
				return
			}
			assert.Equal(t, tc.contentType, header.Get("Content-Type"))
			assert.Contains(t, header.Get("Content-Disposition"), tc.inline+";")
			assert.Equal(t, "default-src 'none'; sandbox", header.Get("Content-Security-Policy"))
			assert.Equal(t, "no-store", header.Get("Cache-Control"))
		})
	}
}

func TestServiceErrorReportsFileLimitsAs413(t *testing.T) {
	for _, err := range []error{
		fmt.Errorf("%w: the ticket's files total 300 bytes", attachments.ErrTooLarge),
		fmt.Errorf("%w: %w", ErrInvalidState, attachments.ErrTooLarge),
	} {
		rec := httptest.NewRecorder()
		writeServiceError(rec, err)
		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, err.Error())
	}
}
