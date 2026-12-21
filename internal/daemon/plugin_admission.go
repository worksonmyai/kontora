package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

type topicSubscriptionKey struct{}

var errEventDenied = &pluginwire.ResourceError{Code: "denied", Message: "event route or permission unavailable"}

func (h *pluginHost) Emit(ctx context.Context, req pluginwire.EmitRequest) (pluginwire.EventAcceptance, error) {
	var empty pluginwire.EventAcceptance
	if err := req.Validate(); err != nil {
		return empty, &pluginwire.ResourceError{Code: "invalid", Message: err.Error()}
	}
	if ctx.Value(activeSubscriberKey{}) != nil {
		return empty, errEventDenied
	}
	d := h.d
	// Reload holds automationMu from journal reconciliation through registry publication.
	if err := lockWithContext(ctx, &d.automationMu); err != nil {
		return empty, err
	}
	defer d.automationMu.Unlock()
	routes := d.pluginSubscriptions.Load()
	if routes == nil || d.pluginJournal == nil {
		return empty, registry.ErrUnavailable
	}
	p := routes.plugins[h.name]
	if p.Generation == "" || p.Generation != registry.PublisherGeneration(ctx) || !slices.Contains(p.Grants, "events.publish:"+req.Topic) {
		return empty, errEventDenied
	}
	// Like resource writes, an emit can use a literal ID instead of the command ID.
	peer, err := d.pluginPeerScope(ctx)
	if err != nil {
		return empty, err
	}
	scope := peer + "plugin:" + h.name + "/" + req.Topic
	// The publishing worker supplies normalized data, including defaults.
	accepted, err := d.admitTopic(scope, req.RequestID, req.Data, func() ([]event.Delivery, error) {
		ctx, err := h.writeContext(ctx)
		if err != nil {
			return nil, errEventDenied
		}
		contract := p.Descriptor.Topics[req.Topic]
		data, err := contract.ValidateData(req.Data)
		if err != nil {
			return nil, &pluginwire.ResourceError{Code: "invalid", Message: err.Error()}
		}
		e := event.Event{Kind: event.Kind(req.Topic), Version: contract.Version, Data: data, Plugin: h.name, ViaPlugin: true, TriggerChain: botTriggerChain(ctx)}
		ids := d.config().Plugins[h.name].EventRoutes[req.Topic]
		return routes.topicDeliveries(e, contract, ids, "")
	})
	if errors.Is(err, event.ErrAdmissionConflict) {
		return empty, &pluginwire.ResourceError{Code: "conflict", Message: "event request ID already used with different data"}
	}
	if _, ok := errors.AsType[*pluginwire.ResourceError](err); err != nil && !ok {
		return empty, &pluginwire.ResourceError{Code: "unavailable", Message: "could not persist event; retry with the same request ID"}
	}
	return accepted, err
}

func (d *Daemon) AdmitPluginWebhook(ctx context.Context, req web.PluginWebhookRequest) (pluginwire.EventAcceptance, error) {
	var empty pluginwire.EventAcceptance
	if err := lockWithContext(ctx, &d.automationMu); err != nil {
		return empty, err
	}
	defer d.automationMu.Unlock()
	binding, ok := d.config().Plugins[req.Plugin].Webhooks[req.Endpoint]
	if !ok || !req.Verify(os.Getenv(binding.SecretEnv)) {
		return empty, web.ErrWebhookDenied
	}
	scope := "webhook:" + req.Plugin + "/" + req.Endpoint
	accepted, err := d.admitTopic(scope, req.DeliveryID, req.Body, func() ([]event.Delivery, error) {
		routes := d.pluginSubscriptions.Load()
		if routes == nil {
			return nil, registry.ErrUnavailable
		}
		id := req.Plugin + "/" + binding.Subscription
		sub := routes.byID[id]
		if sub.topic == "" || sub.name != req.Plugin {
			return nil, web.ErrWebhookDenied
		}
		contract := routes.plugins[req.Plugin].Descriptor.Topics[sub.topic]
		data, err := contract.ValidateData(req.Body)
		if err != nil {
			return nil, web.ErrWebhookInvalid
		}
		var wake string
		if binding.WakeMode != "" {
			wake = req.Plugin + "/" + binding.WakeMode
		}
		e := event.Event{Kind: event.Kind(sub.topic), Version: contract.Version, Data: data}
		return routes.topicDeliveries(e, contract, []string{id}, wake)
	})
	switch {
	case errors.Is(err, event.ErrAdmissionConflict):
		return empty, web.ErrWebhookConflict
	case errors.Is(err, errEventDenied):
		return empty, web.ErrWebhookDenied
	}
	return accepted, err
}

// The journal saves the original routes and ancestry. Retries never publish to the bus.
func (d *Daemon) admitTopic(scope, requestID string, payload []byte, prepare func() ([]event.Delivery, error)) (pluginwire.EventAcceptance, error) {
	if d.pluginJournal == nil {
		return pluginwire.EventAcceptance{}, registry.ErrUnavailable
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(payload))
	id, err := d.pluginJournal.AdmitFunc(scope, requestID, fingerprint, prepare)
	return pluginwire.EventAcceptance{EventID: id}, err
}

func (routes *pluginSubscriptions) topicDeliveries(e event.Event, contract pluginwire.Contract, ids []string, wake string) ([]event.Delivery, error) {
	if len(ids) == 0 {
		return nil, errEventDenied
	}
	e.ID, e.At = rand.Text(), time.Now().UTC()
	deliveries := make([]event.Delivery, 0, len(ids))
	for _, id := range ids {
		sub := routes.byID[id]
		p := routes.plugins[sub.name]
		if sub.topic != string(e.Kind) || !slices.Contains(p.Grants, "events.subscribe:"+sub.topic) ||
			!contract.Equal(p.Descriptor.Topics[sub.topic]) || !acceptsPluginEvent(sub.name, e) {
			return nil, errEventDenied
		}
		deliveries = append(deliveries, event.Delivery{Route: sub.Route, Event: e, WakeMode: wake})
	}
	return deliveries, nil
}
