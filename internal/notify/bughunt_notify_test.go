package notify

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type bugHuntNotifyTransport func(*http.Request) (*http.Response, error)

func (f bugHuntNotifyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestBugHuntHTTPRetryDelay(t *testing.T) {
	tg := &Telegram{ChannelName: "tg", Token: "fixture", ChatID: "42", BaseURL: "https://example.invalid"}
	mm := &Mattermost{ChannelName: "mm", URL: "https://example.invalid/hooks/fixture"}
	const telegramDelay = `{"ok":false,"parameters":{"retry_after":7}}`
	for _, tc := range []struct {
		name, header, body string
		ch                 Channel
		delay              time.Duration
	}{
		{name: "delta seconds", ch: mm, header: "3", delay: 3 * time.Second},
		{name: "HTTP date", ch: mm, header: "date", delay: 4 * time.Second},
		{name: "past date", ch: mm, header: "past", delay: time.Second},
		{name: "Telegram body", ch: tg, body: telegramDelay, delay: 7 * time.Second},
		{name: "Telegram uses larger delay", ch: tg, header: "9", body: telegramDelay, delay: 9 * time.Second},
		{name: "invalid date still uses body", ch: tg, header: "later", body: telegramDelay, delay: 7 * time.Second},
		{name: "short delay keeps local backoff", ch: mm, header: "0", delay: time.Second},
		{name: "Telegram body only interpreted by Telegram", ch: mm, body: telegramDelay, delay: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var attempts []time.Time
				var results []string
				client := &http.Client{Transport: bugHuntNotifyTransport(func(*http.Request) (*http.Response, error) {
					now := time.Now()
					attempts = append(attempts, now)
					r := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}
					if len(attempts) == 1 {
						r.StatusCode = http.StatusTooManyRequests
						r.Body = io.NopCloser(strings.NewReader(tc.body))
						header := tc.header
						switch header {
						case "date":
							header = now.Add(4 * time.Second).UTC().Format(http.TimeFormat)
						case "past":
							header = now.Add(-time.Second).UTC().Format(http.TimeFormat)
						}
						r.Header.Set("Retry-After", header)
					}
					return r, nil
				})}
				d := New(Options{Channels: []Channel{tc.ch}, Client: client, OnResult: func(_, result string) { results = append(results, result) }})
				w := d.workers[tc.ch.Name()]
				w.ctx = t.Context()
				d.deliver(w, tc.ch, w.routeChanged, testEvent(), deliverySettings{attempts: 2, backoff: time.Second, timeout: 5 * time.Second})
				require.Len(t, attempts, 2)
				require.Equal(t, tc.delay, attempts[1].Sub(attempts[0]))
				require.Equal(t, []string{ResultOK}, results)
			})
		})
	}
}

func TestBugHuntHTTPRetryDelayIsCancellable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts int
		var results []string
		client := &http.Client{Transport: bugHuntNotifyTransport(func(*http.Request) (*http.Response, error) {
			attempts++
			return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"60"}}, Body: http.NoBody}, nil
		})}
		mm := &Mattermost{ChannelName: "mm", URL: "https://example.invalid/hooks/fixture"}
		d := New(Options{Channels: []Channel{mm}, Client: client, OnResult: func(_, result string) { results = append(results, result) }})
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		start := time.Now()
		w := d.workers[mm.Name()]
		w.ctx = ctx
		d.deliver(w, mm, w.routeChanged, testEvent(), deliverySettings{attempts: 2, backoff: time.Second, timeout: 5 * time.Second})
		require.Equal(t, 2*time.Second, time.Since(start))
		require.Equal(t, 1, attempts)
		require.Equal(t, []string{ResultFailed}, results)
	})
}

func TestBugHuntMattermostLiteralFormatting(t *testing.T) {
	mm := &Mattermost{ChannelName: "mm", URL: "https://example.invalid/hooks/fixture"}
	e := testEvent()
	e.Fields.Title = "Review notes for @channel"
	e.Fields.Summary = "Markdown sample: [reference](https://example.invalid/reference)\n````\n@all @here @reviewer\n````"
	req, err := mm.Request(t.Context(), e)
	require.NoError(t, err)
	text := readBody(t, req)["text"].(string)
	require.Equal(t, "`````\n"+strings.ReplaceAll(e.Text(), "@", "@\u200b")+"\n`````", text)
	for _, mention := range []string{"@channel", "@all", "@here", "@reviewer"} {
		require.NotContains(t, text, mention)
	}
}
