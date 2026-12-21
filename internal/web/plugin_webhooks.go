package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	webhookPrefix          = "/api/plugin-webhooks/"
	webhookDeliveryHeader  = "X-Kontora-Delivery-ID"
	webhookTimestampHeader = "X-Kontora-Timestamp"
	webhookSignatureHeader = "X-Kontora-Signature"
	webhookRequestsPerSec  = 60
)

var (
	ErrWebhookDenied   = errors.New("webhook authentication failed")
	ErrWebhookConflict = errors.New("webhook delivery ID already used for different data")
	ErrWebhookInvalid  = errors.New("invalid webhook data")
)

type PluginWebhookService interface {
	AdmitPluginWebhook(context.Context, PluginWebhookRequest) (pluginwire.EventAcceptance, error)
}

type PluginWebhookRequest struct {
	Plugin, Endpoint, DeliveryID string
	Body                         []byte
	timestamp                    int64
	signature                    []byte
}

// Verify checks the original bytes. The daemon must verify the request under
// the same lock that pins the endpoint and its subscription during admission.
func (r PluginWebhookRequest) Verify(secret string) bool {
	now := time.Now().Unix()
	if strings.TrimSpace(secret) == "" || r.timestamp < now-300 || r.timestamp > now+300 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "v1\n%s/%s\n%d\n%s\n", r.Plugin, r.Endpoint, r.timestamp, r.DeliveryID)
	mac.Write(r.Body)
	return hmac.Equal(r.signature, mac.Sum(nil))
}

// Each transport has one counter. Callers cannot bypass the limit or allocate
// new counters by changing the plugin name or credential.
type pluginRequestLimiter struct {
	mu    sync.Mutex
	start time.Time
	count int
}

func (l *pluginRequestLimiter) allow(requestsPerSec int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.start) >= time.Second {
		l.start, l.count = now, 0
	}
	if l.count >= requestsPerSec {
		return false
	}
	l.count++
	return true
}

func (s *Server) pluginWebhookTransport(next http.Handler) http.Handler {
	var limit pluginRequestLimiter
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target, webhook := strings.CutPrefix(r.URL.Path, webhookPrefix)
		if !webhook {
			// A webhook signature cannot authorize another route, even on an open board.
			if len(r.Header.Values(webhookSignatureHeader)) != 0 {
				writeJSONError(w, http.StatusForbidden, "webhook signatures only authorize plugin webhooks")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "webhooks require POST")
			return
		}
		if !limit.allow(webhookRequestsPerSec) {
			w.Header().Set("Retry-After", "1")
			writeJSONError(w, http.StatusTooManyRequests, "too many webhook requests")
			return
		}
		svc, ok := s.svc.(PluginWebhookService)
		if !ok || !validQualifiedPluginID(target) {
			http.NotFound(w, r)
			return
		}
		plugin, endpoint, _ := strings.Cut(target, "/")
		if r.URL.EscapedPath() != webhookPrefix+url.PathEscape(plugin)+"/"+endpoint || r.URL.RawQuery != "" {
			writeJSONError(w, http.StatusBadRequest, "invalid webhook URL")
			return
		}
		req := PluginWebhookRequest{Plugin: plugin, Endpoint: endpoint}
		if !req.readHeaders(r.Header) {
			writeJSONError(w, http.StatusUnauthorized, ErrWebhookDenied.Error())
			return
		}
		if len(r.Header.Values("Content-Type")) != 1 || len(r.Header.Values("Content-Encoding")) != 0 {
			writeJSONError(w, http.StatusUnsupportedMediaType, "webhooks require uncompressed application/json")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, pluginwire.MaxResultDataBytes))
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "webhook data exceeds 32 KiB")
			return
		}
		if err != nil || jsontext.Value(body).Kind() != '{' || !jsontext.Value(body).IsValid() {
			writeJSONError(w, http.StatusBadRequest, ErrWebhookInvalid.Error())
			return
		}
		req.Body = body
		result, err := svc.AdmitPluginWebhook(r.Context(), req)
		writeWebhookResponse(w, result, err)
	})
}

func (r *PluginWebhookRequest) readHeaders(h http.Header) bool {
	for _, key := range []string{webhookDeliveryHeader, webhookTimestampHeader, webhookSignatureHeader} {
		if len(h.Values(key)) != 1 {
			return false
		}
	}
	r.DeliveryID = h.Get(webhookDeliveryHeader)
	ts := h.Get(webhookTimestampHeader)
	stamp, err := strconv.ParseInt(ts, 10, 64)
	if !ValidPluginRequestID(r.DeliveryID) || err != nil || strconv.FormatInt(stamp, 10) != ts {
		return false
	}
	r.timestamp = stamp
	sig, ok := strings.CutPrefix(h.Get(webhookSignatureHeader), "sha256=")
	if !ok || len(sig) != 2*sha256.Size {
		return false
	}
	r.signature, err = hex.DecodeString(sig)
	return err == nil
}

func writeWebhookResponse(w http.ResponseWriter, result pluginwire.EventAcceptance, err error) {
	switch {
	case err == nil && result.EventID != "":
		writeJSON(w, http.StatusAccepted, result)
	case errors.Is(err, ErrWebhookDenied):
		writeJSONError(w, http.StatusUnauthorized, ErrWebhookDenied.Error())
	case errors.Is(err, ErrWebhookConflict):
		writeJSONError(w, http.StatusConflict, ErrWebhookConflict.Error())
	case errors.Is(err, ErrWebhookInvalid):
		writeJSONError(w, http.StatusBadRequest, ErrWebhookInvalid.Error())
	default:
		w.Header().Set("Retry-After", "1")
		writeJSONError(w, http.StatusServiceUnavailable, "webhook admission unavailable")
	}
}
