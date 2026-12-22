package configload

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func validatePackageBindings(entry config.Plugin, desc pluginwire.Descriptor) error {
	if err := entry.Providers.ValidateRequests(desc.Permissions); err != nil {
		return err
	}
	if err := desc.ValidateEventDeclarations(); err != nil {
		return err
	}
	// A package can offer subscriptions on boards that have no routes or webhooks.
	// Only configured routes and webhooks need subscribe grants.
	for _, permission := range desc.Permissions {
		if strings.HasPrefix(permission, "events.publish:") && !slices.Contains(entry.Grants, permission) {
			return fmt.Errorf("missing grant for %s", permission)
		}
	}
	for _, grant := range entry.Grants {
		if strings.HasPrefix(grant, "events.") && !slices.Contains(desc.Permissions, grant) {
			return fmt.Errorf("package did not request %s", grant)
		}
	}
	for _, endpoint := range slices.Sorted(maps.Keys(entry.Webhooks)) {
		if err := validateWebhook(entry.Webhooks[endpoint], desc, entry.Grants); err != nil {
			return fmt.Errorf("webhooks[%q]: %w", endpoint, err)
		}
	}
	return validateCollectionRequests(entry, desc)
}

func subscriptionTopic(desc pluginwire.Descriptor, id string) (string, error) {
	for _, sub := range desc.Subscriptions {
		if sub.ID != id {
			continue
		}
		if sub.Topic == "" || !sub.Durable {
			return "", fmt.Errorf("subscription %q must be a durable topic subscription", id)
		}
		return sub.Topic, nil
	}
	return "", fmt.Errorf("unknown subscription %q", id)
}

func validateWebhook(hook config.PluginWebhook, desc pluginwire.Descriptor, grants []string) error {
	topic, err := subscriptionTopic(desc, hook.Subscription)
	if err != nil {
		return err
	}
	if !slices.Contains(grants, "events.subscribe:"+topic) {
		return fmt.Errorf("missing grant for events.subscribe:%s", topic)
	}
	if hook.WakeMode == "" {
		return nil
	}
	if !slices.ContainsFunc(desc.Topics[topic].Fields, func(f pluginwire.Field) bool {
		return f.Name == "commit" && f.Required && f.Type == "string"
	}) {
		return fmt.Errorf("to use wake_mode, topic %q must declare commit as a required string field", topic)
	}
	for _, wait := range desc.WaitModes {
		if wait.Mode == hook.WakeMode {
			if !slices.Contains(wait.Inputs, "commit") && !slices.Contains(wait.Inputs, "delivery.commit") {
				return fmt.Errorf("wake_mode %q must support the commit or delivery.commit input", hook.WakeMode)
			}
			return nil
		}
	}
	return fmt.Errorf("unknown wake_mode %q", hook.WakeMode)
}

// Config checks each target instance and its grant before loading packages.
// Compare contracts only after every package has passed its own declaration checks.
func validateEventRoutes(entries map[string]config.Plugin, descriptors map[string]pluginwire.Descriptor) error {
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[name]
		for _, topic := range slices.Sorted(maps.Keys(entry.EventRoutes)) {
			for _, target := range entry.EventRoutes[topic] {
				instance, id, _ := strings.Cut(target, "/")
				if err := validateEventContract(topic, descriptors[name].Topics[topic], descriptors[instance], id); err != nil {
					return &config.PluginCandidateError{
						Name: name, Path: entry.SourcePath(),
						Err: fmt.Errorf("plugin %q event_routes[%q] to %q: %w", name, topic, target, err),
					}
				}
			}
		}
	}
	return nil
}

func validateEventContract(topic string, contract pluginwire.Contract, subscriber pluginwire.Descriptor, id string) error {
	input, err := subscriptionTopic(subscriber, id)
	if err != nil {
		return err
	}
	if input != topic {
		return fmt.Errorf("subscription %q expects topic %q", id, input)
	}
	if !contract.Equal(subscriber.Topics[input]) {
		return fmt.Errorf("topic contract mismatch")
	}
	return nil
}
