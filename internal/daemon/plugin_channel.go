package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/plugin/observe"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type pluginChannel struct {
	channel *pluginwire.Channel
	plugins registry.Caller
	route   *registry.NotificationRoute
	history *observe.Recorder
}

func (c pluginChannel) Name() string { return c.channel.Name }

func (pluginChannel) Request(context.Context, notify.Event) (*http.Request, error) {
	return nil, errors.New("plugin channels require Deliver")
}

func (c pluginChannel) StartAttempt(ctx context.Context, ticketID string, attempt int) (context.Context, func(notify.AttemptResult)) {
	name, _, _ := strings.CutLast(c.channel.Type, "/")
	ctx, collector := c.history.Start(ctx, pluginwire.Trigger{
		Plugin: name, Kind: "notification", Callback: c.channel.Type, TicketID: ticketID, Attempt: attempt,
	})
	return ctx, func(result notify.AttemptResult) {
		decision := pluginwire.Stopped
		switch {
		case result.Success:
			decision = pluginwire.Accepted
		case !result.RetryAt.IsZero():
			decision = pluginwire.Retry
		}
		collector.Finish(pluginwire.Resolution{Decision: decision, RetryAt: result.RetryAt})
	}
}

func (c pluginChannel) Deliver(ctx context.Context, e notify.Event) (bool, time.Duration, error) {
	collector := observe.From(ctx)
	if c.plugins == nil {
		collector.Outcome(pluginwire.Unavailable)
		name, _, _ := strings.CutLast(c.channel.Type, "/")
		return true, 0, fmt.Errorf("plugin %q is not loaded", name)
	}
	f := e.Fields
	event := pluginwire.Event{
		Kind: e.Kind, Ticket: e.TicketID, From: e.From, To: e.To, At: e.At,
		Title: f.Title, Stage: f.Stage, Branch: f.Branch, RepoPath: f.RepoPath,
		Project: f.Project, Summary: f.Summary, LastError: f.LastError, Question: f.Question,
		Text: e.Text(),
	}
	var err error
	if c.route != nil {
		err = c.plugins.(*registry.Registry).DeliverNotification(ctx, c.route, event)
	} else {
		err = c.plugins.Deliver(ctx, *c.channel, event)
	}
	switch {
	case err == nil:
		collector.Outcome(pluginwire.OK)
		return false, 0, nil
	case errors.Is(err, registry.ErrNotificationRouteChanged):
		collector.Outcome(pluginwire.Unavailable)
		return false, 0, notify.ErrRouteChanged
	case errors.Is(err, registry.ErrUnavailable):
		collector.Outcome(pluginwire.Unavailable)
	default:
		collector.Outcome(pluginwire.Error)
	}
	retry, after := true, time.Duration(0)
	if failure, ok := errors.AsType[*pluginwire.CallError](err); ok {
		retry, after = !failure.Permanent, failure.RetryAfter
	}
	if secret := c.channel.Secret; c.route == nil && secret != "" && strings.Contains(err.Error(), secret) {
		err = errors.New(strings.ReplaceAll(err.Error(), secret, "[redacted]"))
	}
	return retry, after, err
}
