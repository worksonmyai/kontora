package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// bodyPrefix is how much of a rejected response is logged. A token error says
// what is wrong in its first line, and the rest is noise in a daemon log.
const bodyPrefix = 200

// maxDrain caps how much of an accepted response is read before the body is
// closed.
const maxDrain = 1 << 20

// post builds one JSON request. Channels call it per attempt: an http.Request
// carries its body as a reader, so reusing one across attempts would send an
// empty body the second time.
func post(ctx context.Context, method, url string, body []byte, hdr map[string]string) (*http.Request, error) {
	if method == "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	// In name order: Header.Set canonicalizes the name, so two keys differing
	// only in case land on one header and map order would decide which value
	// went out.
	for _, k := range slices.Sorted(maps.Keys(hdr)) {
		req.Header.Set(k, hdr[k])
	}
	return req, nil
}

func (d *Dispatcher) deliver(w *channelWorker, ch Channel, routeChanged <-chan struct{}, e Event, settings deliverySettings) {
	backoff := settings.backoff
	for attempt := 1; ; attempt++ {
		if err := d.checkRoute(w, routeChanged); err != nil {
			d.stopDelivery(w.name, e, err)
			return
		}
		retry, after, err := d.attempt(w.ctx, ch, e, settings.timeout)
		if err == nil {
			d.log.Info("notification sent",
				"channel", ch.Name(), "ticket", e.TicketID, "status", e.To, "attempts", attempt)
			d.result(ch.Name(), ResultOK)
			return
		}
		if errors.Is(err, ErrRouteChanged) {
			if stopped := d.checkRoute(w, routeChanged); stopped != nil {
				err = stopped
			}
			d.stopDelivery(w.name, e, err)
			return
		}
		if !retry || attempt >= settings.attempts {
			d.log.Warn("notification failed, dropping",
				"channel", ch.Name(), "ticket", e.TicketID, "status", e.To,
				"attempts", attempt, "err", err)
			d.result(ch.Name(), ResultFailed)
			return
		}
		select {
		case <-w.ctx.Done():
		case <-routeChanged:
		case <-time.After(max(backoff, after)):
		}
		backoff *= 2
	}
}

func (d *Dispatcher) stopDelivery(name string, e Event, err error) {
	if errors.Is(err, ErrRouteChanged) {
		d.log.Warn("notification stopped on reload", "channel", name, "ticket", e.TicketID, "status", e.To)
		d.result(name, ResultStoppedOnReload)
		return
	}
	d.result(name, ResultFailed)
}

func (d *Dispatcher) attempt(ctx context.Context, ch Channel, e Event, timeout time.Duration) (retry bool, after time.Duration, err error) {
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if deliverer, ok := ch.(Deliverer); ok {
		retry, after, err := deliverer.Deliver(attemptCtx, e)
		return retry && ctx.Err() == nil, after, err
	}
	req, err := ch.Request(attemptCtx, e)
	if err != nil {
		return false, 0, fmt.Errorf("building request: %w", redactURL(err))
	}
	resp, err := d.client.Do(req)
	if err != nil {
		// A cancelled daemon is not a transport failure worth retrying.
		return ctx.Err() == nil, 0, redactURL(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// Drained so the connection can be reused, capped so a runaway body
		// cannot be read forever.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrain))
		return false, 0, nil
	}
	limit := int64(bodyPrefix)
	_, telegram := ch.(*Telegram)
	rateLimited := resp.StatusCode == http.StatusTooManyRequests
	if rateLimited && telegram {
		limit = telegramErrorLimit
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit))
	if rateLimited {
		after = retryAfterHeader(resp.Header.Get("Retry-After"), time.Now())
		if telegram && readErr == nil && int64(len(body)) < limit {
			after = max(after, telegramRetryAfter(body))
		}
	}
	err = fmt.Errorf("http %d: %s", resp.StatusCode, bytes.TrimSpace(body[:min(len(body), bodyPrefix)]))
	return rateLimited || resp.StatusCode >= 500, after, err
}

func retryAfterHeader(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		return retryAfterSeconds(seconds)
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(0, at.Sub(now))
	}
	return 0
}

func retryAfterSeconds(seconds uint64) time.Duration {
	if seconds > uint64(math.MaxInt64/int64(time.Second)) {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// redactURL strips the request URL out of an error before it can be logged.
// http.Client and url.Parse both fail with a *url.Error, whose Error() embeds
// the URL, and that URL is the credential: the bot token is in the path for
// telegram, and for mattermost the whole incoming-webhook URL is the secret.
func redactURL(err error) error {
	if uerr, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Errorf("%s: %w", uerr.Op, uerr.Err)
	}
	return err
}

// errNoCredential is what a channel returns when the daemon handed it an empty
// secret. It cannot happen through the config path, which drops such a channel
// before the dispatcher sees it.
var errNoCredential = errors.New("channel has no credential")
