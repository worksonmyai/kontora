package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const (
	webhookTestURL    = "http://127.0.0.1/api/plugin-webhooks/forge-ci/checks"
	webhookTestSecret = "private-endpoint-secret"
	webhookTestBody   = " {\"commit\": \"abc\"}\n"
)

type webhookStub struct {
	mockService
	calls    int
	accepted []PluginWebhookRequest
	operator bool
	failure  error
}

func (s *webhookStub) AdmitPluginWebhook(ctx context.Context, req PluginWebhookRequest) (pluginwire.EventAcceptance, error) {
	s.calls++
	_, s.operator = OperatorIdentity(ctx)
	if !req.Verify(webhookTestSecret) {
		return pluginwire.EventAcceptance{}, ErrWebhookDenied
	}
	if s.failure != nil {
		return pluginwire.EventAcceptance{}, s.failure
	}
	s.accepted = append(s.accepted, req)
	return pluginwire.EventAcceptance{EventID: "saved-1"}, nil
}

func signedWebhook(body string, when time.Time) *http.Request {
	r := httptest.NewRequest(http.MethodPost, webhookTestURL, strings.NewReader(body))
	ts := strconv.FormatInt(when.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(webhookTestSecret))
	mac.Write([]byte("v1\nforge-ci/checks\n" + ts + "\ndelivery-1\n" + body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Kontora-Delivery-ID", "delivery-1")
	r.Header.Set("X-Kontora-Timestamp", ts)
	r.Header.Set("X-Kontora-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return r
}

func serveWebhook(srv *Server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, r)
	return w
}

func TestPluginWebhookTransport(t *testing.T) {
	authority := WithAuthority(AuthorityConfig{Operators: []OperatorCredential{{ID: "alice", Token: "operator-token"}}})
	for _, tc := range []struct {
		name, token string
		options     []ServerOption
	}{
		{"open", "", nil},
		{"shared token", "web-token", nil},
		{"operator", "", []ServerOption{authority}},
		{"Pocket ID", "", []ServerOption{WithPocketID(&PocketID{})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &webhookStub{}
			srv := automationTestServer(t, svc, tc.token, tc.options...)
			unsigned := signedWebhook(webhookTestBody, time.Now())
			unsigned.Header.Del(webhookSignatureHeader)
			unsigned.Header.Set("Authorization", "Bearer web-token")
			unsigned.Header.Set(OperatorTokenHeader, "operator-token")
			require.Equal(t, http.StatusUnauthorized, serveWebhook(srv, unsigned).Code)
			require.Zero(t, svc.calls)

			r := signedWebhook(webhookTestBody, time.Now())
			if tc.name == "operator" {
				r.Header.Set(OperatorTokenHeader, "operator-token")
			}
			w := serveWebhook(srv, r)
			require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
			require.JSONEq(t, `{"event_id":"saved-1"}`, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.Empty(t, w.Header().Values("Set-Cookie"))
			require.False(t, svc.operator)
			require.Len(t, svc.accepted, 1)
			got := svc.accepted[0]
			require.Equal(t, "forge-ci", got.Plugin)
			require.Equal(t, "checks", got.Endpoint)
			require.Equal(t, "delivery-1", got.DeliveryID)
			require.Equal(t, webhookTestBody, string(got.Body))
			require.False(t, got.Verify("other secret"))
		})
	}
}

func TestPluginWebhookAuthentication(t *testing.T) {
	svc := &webhookStub{}
	srv := automationTestServer(t, svc, "")
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
	}{
		{"plugin", func(r *http.Request) { r.URL.Path = "/api/plugin-webhooks/other/checks" }},
		{"endpoint", func(r *http.Request) { r.URL.Path = "/api/plugin-webhooks/forge-ci/other" }},
		{"raw body", func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(strings.TrimSpace(webhookTestBody))) }},
		{"delivery ID", func(r *http.Request) { r.Header.Set(webhookDeliveryHeader, "delivery-2") }},
		{"timestamp", func(r *http.Request) {
			r.Header.Set(webhookTimestampHeader, strconv.FormatInt(time.Now().Unix()-10, 10))
		}},
		{"missing ID", func(r *http.Request) { r.Header.Del(webhookDeliveryHeader) }},
		{"missing timestamp", func(r *http.Request) { r.Header.Del(webhookTimestampHeader) }},
		{"duplicate ID", func(r *http.Request) { r.Header.Add(webhookDeliveryHeader, "delivery-1") }},
		{"duplicate timestamp", func(r *http.Request) { r.Header.Add(webhookTimestampHeader, r.Header.Get(webhookTimestampHeader)) }},
		{"duplicate signature", func(r *http.Request) { r.Header.Add(webhookSignatureHeader, r.Header.Get(webhookSignatureHeader)) }},
		{"bad signature", func(r *http.Request) { r.Header.Set(webhookSignatureHeader, "sha256="+strings.Repeat("0", 64)) }},
		{"short signature", func(r *http.Request) { r.Header.Set(webhookSignatureHeader, "sha256=deadbeef") }},
		{"nondecimal timestamp", func(r *http.Request) { r.Header.Set(webhookTimestampHeader, "+"+r.Header.Get(webhookTimestampHeader)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := signedWebhook(webhookTestBody, time.Now())
			tc.change(r)
			w := serveWebhook(srv, r)
			require.Equal(t, http.StatusUnauthorized, w.Code)
			require.Empty(t, svc.accepted)
		})
	}
	synctest.Test(t, func(t *testing.T) {
		for _, skew := range []int{-301, 301} {
			r := signedWebhook(webhookTestBody, time.Now().Add(time.Duration(skew)*time.Second))
			require.Equal(t, http.StatusUnauthorized, serveWebhook(srv, r).Code)
		}
		r := signedWebhook(webhookTestBody, time.Now().Add(-5*time.Minute))
		require.Equal(t, http.StatusAccepted, serveWebhook(srv, r).Code)
		time.Sleep(time.Second)
		require.False(t, svc.accepted[0].Verify(webhookTestSecret))
	})
}

func TestPluginWebhookIsolation(t *testing.T) {
	r := signedWebhook(webhookTestBody, time.Now())
	require.Equal(t, http.StatusNotFound, serveWebhook(automationTestServer(t, &mockService{}, ""), r).Code)
	svc := &webhookStub{}
	srv := automationTestServer(t, svc, "")
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
		status int
	}{
		{"operator route", func(r *http.Request) { r.Method, r.URL.Path = "GET", "/api/config" }, 403},
		{"peer", func(r *http.Request) { r.URL.Path = "/api/peer/v1/plugin-webhooks/forge-ci/checks" }, 403},
		{"remote board", func(r *http.Request) { r.URL.Path = "/api/servers/server-ci/plugin-webhooks/forge-ci/checks" }, 403},
		{"host", func(r *http.Request) { r.Host = "elsewhere.invalid" }, 403},
		{"origin", func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.invalid") }, 403},
		{"wrong method", func(r *http.Request) { r.Method = "GET" }, 405},
		{"wrong media type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"ambiguous media type", func(r *http.Request) { r.Header.Add("Content-Type", "text/plain") }, 415},
		{"encoded body", func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }, 415},
		{"query", func(r *http.Request) { r.URL.RawQuery = "token=operator-token" }, 400},
		{"escaped slash", func(r *http.Request) { r.URL.RawPath = "/api/plugin-webhooks/forge-ci%2Fchecks" }, 400},
		{"traversal", func(r *http.Request) { r.URL.Path = "/api/plugin-webhooks/../checks" }, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := signedWebhook(webhookTestBody, time.Now())
			tc.change(r)
			w := serveWebhook(srv, r)
			require.Equal(t, tc.status, w.Code)
			require.Zero(t, svc.calls)
		})
	}
}

func TestPluginWebhookData(t *testing.T) {
	svc := &webhookStub{}
	srv := automationTestServer(t, svc, "web-token")
	atLimit := `{}` + strings.Repeat(" ", (32<<10)-2)
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"empty", "", 400},
		{"null", "null", 400},
		{"array", "[]", 400},
		{"trailing object", `{} {}`, 400},
		{"duplicate key", `{"a":1,"a":2}`, 400},
		{"nested duplicate", `{"list":[{"a":1,"\u0061":2}]}`, 400},
		{"invalid UTF-8", "{\"a\":\"\xff\"}", 400},
		{"too large", atLimit + " ", 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := signedWebhook(tc.body, time.Now())
			r.ContentLength = -1
			require.Equal(t, tc.status, serveWebhook(srv, r).Code)
			require.Zero(t, svc.calls)
		})
	}
	require.Equal(t, http.StatusAccepted, serveWebhook(srv, signedWebhook(atLimit, time.Now())).Code)
}

func TestPluginWebhookAdmissionErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{ErrWebhookDenied, 401}, {ErrWebhookConflict, 409}, {ErrWebhookInvalid, 400}, {errors.New("disk full"), 503},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			svc := &webhookStub{failure: fmt.Errorf("%s: %w", webhookTestSecret, tc.err)}
			srv := automationTestServer(t, svc, "")
			w := serveWebhook(srv, signedWebhook(webhookTestBody, time.Now()))
			require.Equal(t, tc.status, w.Code)
			require.NotContains(t, w.Body.String(), webhookTestSecret)
			require.NotContains(t, w.Body.String(), "disk full")
			if tc.status == http.StatusServiceUnavailable {
				require.Equal(t, "1", w.Header().Get("Retry-After"))
			}
		})
	}
}

func TestPluginWebhookRateLimit(t *testing.T) {
	srv := automationTestServer(t, &webhookStub{}, "")
	synctest.Test(t, func(t *testing.T) {
		responses := make(chan int, webhookRequestsPerSec)
		for i := range webhookRequestsPerSec {
			go func() {
				path := fmt.Sprintf("/api/plugin-webhooks/p%d/checks", i)
				responses <- automationRequest(srv, "POST", path, `{}`, nil).Code
			}()
		}
		for range webhookRequestsPerSec {
			require.Equal(t, http.StatusUnauthorized, <-responses)
		}
		w := serveWebhook(srv, signedWebhook(webhookTestBody, time.Now()))
		require.Equal(t, http.StatusTooManyRequests, w.Code)
		require.Equal(t, "1", w.Header().Get("Retry-After"))
		time.Sleep(time.Second)
		require.Equal(t, http.StatusAccepted, serveWebhook(srv, signedWebhook(webhookTestBody, time.Now())).Code)
	})
}
