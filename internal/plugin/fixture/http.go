package fixture

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
)

type httpResult struct {
	Status    int         `json:"status"`
	Headers   http.Header `json:"headers"`
	Body      string      `json:"body"`
	BodyError string      `json:"body_error"`
}

type fixtureTransport struct{ f *Fixture }

func (t fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		defer req.Body.Close()
		var err error
		body, err = io.ReadAll(req.Body)
		if err != nil {
			_, mismatch := t.f.match("http.request", nil)
			return nil, mismatch
		}
	}
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	result, err := t.f.match("http.request", map[string]any{
		"method": req.Method, "url": req.URL.String(), "host": host, "headers": req.Header, "body": string(body),
	})
	if err != nil {
		return nil, err
	}
	r := result.http
	var reader io.Reader = strings.NewReader(r.Body)
	if r.BodyError != "" {
		reader = io.MultiReader(reader, failedBody{httpFailure(r.BodyError, "read failed")})
	}
	return &http.Response{StatusCode: r.Status, Header: r.Headers, Body: io.NopCloser(reader)}, nil
}

type failedBody struct{ err error }

func (r failedBody) Read([]byte) (int, error) { return 0, r.err }

func parseHTTPResult(raw json.RawMessage) (outcome, error) {
	value, err := decodeShape(raw)
	if err != nil {
		return outcome{}, err
	}
	if err := validateFields(value,
		required("status", intRange(100, 999)), required("headers", stringLists), required("body", is[string]),
		field{name: "body_error", optional: true, valid: func(value any) bool {
			name, ok := value.(string)
			return ok && httpFailure(name, "read failed") != nil
		}},
	); err != nil {
		return outcome{}, err
	}
	var result httpResult
	if err := jsonv2.Unmarshal(raw, &result); err != nil {
		return outcome{}, err
	}
	header := make(http.Header, len(result.Headers))
	seen := make(map[string]bool, len(result.Headers))
	for name, values := range result.Headers {
		lower := strings.ToLower(name)
		if seen[lower] {
			return outcome{}, errors.New("headers contain duplicate names that differ only by case")
		}
		seen[lower] = true
		header[http.CanonicalHeaderKey(name)] = values
	}
	result.Headers = header
	return outcome{http: result}, nil
}

func stringLists(value any) bool {
	object, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for _, item := range object {
		if !listOf[string](item) {
			return false
		}
	}
	return true
}

func httpFailure(name, fallback string) error {
	switch name {
	case "context canceled":
		return context.Canceled
	case "context deadline exceeded":
		return context.DeadlineExceeded
	case "connection refused":
		return syscall.ECONNREFUSED
	case "network timeout":
		return os.ErrDeadlineExceeded
	case fallback:
		return errors.New(fallback)
	}
	return nil
}
