package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// TelegramReview lets the listed users complete a review from its notification.
type TelegramReview struct {
	AllowedUserIDs []string `yaml:"allowed_user_ids" json:"allowed_user_ids"`
	Handler        string   `yaml:"handler,omitempty" json:"handler,omitempty"`
}

var telegramReviewFields = map[string]bool{"allowed_user_ids": true, "handler": true}

func (r *TelegramReview) UnmarshalYAML(node *yaml.Node) error {
	type plain TelegramReview
	if err := node.Decode((*plain)(r)); err != nil {
		return err
	}
	return checkYAMLFields(node, "config.TelegramReview", telegramReviewFields)
}

func (c *Config) validateTelegramReview(ch NotifyChannel) error {
	r := ch.Review
	if r == nil {
		return nil
	}
	// Taps are matched against the number Telegram reports, so an @username
	// or a padded number could never match.
	if id, ok := telegramID(ch.ChatID); !ok || id == 0 {
		return fmt.Errorf("chat_id %q must be a numeric chat ID", ch.ChatID)
	}
	if len(r.AllowedUserIDs) == 0 {
		return errors.New("allowed_user_ids must list at least one Telegram user ID")
	}
	seen := make(map[string]bool, len(r.AllowedUserIDs))
	for _, user := range r.AllowedUserIDs {
		if id, ok := telegramID(user); !ok || id <= 0 {
			return fmt.Errorf("allowed_user_ids: %q must be a positive numeric user ID", user)
		}
		if seen[user] {
			return fmt.Errorf("allowed_user_ids: %q is listed twice", user)
		}
		seen[user] = true
	}
	if r.Handler == "" {
		return nil
	}
	instance, id, _ := strings.Cut(r.Handler, "/")
	if instance == "" || !pluginwire.ValidLocalID(id) {
		return fmt.Errorf("handler: expected plugin/handler, got %q", r.Handler)
	}
	if err := c.checkPluginType(r.Handler); err != nil {
		return fmt.Errorf("handler: %w", err)
	}
	if c.Plugins[instance].Package == "" {
		return fmt.Errorf("handler: plugin %q requires an API 2 package", instance)
	}
	if _, err := c.catalog.TelegramHandler(r.Handler); err != nil {
		return fmt.Errorf("handler: %w", err)
	}
	return nil
}

func telegramID(s string) (int64, bool) {
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && strconv.FormatInt(id, 10) == s
}
