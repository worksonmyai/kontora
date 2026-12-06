package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type pluginChannel struct {
	channel *pluginwire.Channel
	plugins registry.Caller
	route   *registry.NotificationRoute
}

func (c pluginChannel) Name() string { return c.channel.Name }

func (pluginChannel) Request(context.Context, notify.Event) (*http.Request, error) {
	return nil, errors.New("plugin channels require Deliver")
}

func (c pluginChannel) Deliver(ctx context.Context, e notify.Event) (bool, time.Duration, error) {
	if c.plugins == nil {
		name, _, _ := strings.Cut(c.channel.Type, "/")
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
	if errors.Is(err, registry.ErrNotificationRouteChanged) {
		return false, 0, notify.ErrRouteChanged
	}
	if err == nil {
		return false, 0, nil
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
