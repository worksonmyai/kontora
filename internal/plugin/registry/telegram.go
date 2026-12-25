package registry

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const telegramBudget = 3 * time.Second

func (r *Registry) telegramHandler(name, id string) *entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.entries[name]
	if e == nil || e.Descriptor.APIVersion != 2 || e.life.Err() != nil ||
		!slices.Contains(e.Descriptor.TelegramHandlers, pluginwire.TelegramHandlerDescriptor{ID: id}) {
		return nil
	}
	return e
}

// LookupTelegramHandler returns the generation that owns the handler.
func (r *Registry) LookupTelegramHandler(qualified string) (string, bool) {
	e := r.telegramHandler(splitPluginType(qualified))
	if e == nil {
		return "", false
	}
	return e.identity.InstallID, true
}

func (r *Registry) RenderTelegramReview(ctx context.Context, qualified, generation string, input pluginwire.TelegramRenderInput) (pluginwire.TelegramRenderResult, error) {
	result, err := invokeTelegram[pluginwire.TelegramRenderResult](ctx, r, pluginwire.TelegramRender, qualified, generation, input)
	if err == nil {
		err = result.Validate()
	}
	if err != nil {
		return pluginwire.TelegramRenderResult{}, err
	}
	return result, nil
}

func (r *Registry) ClickTelegramReview(ctx context.Context, qualified, generation string, input pluginwire.TelegramClickInput) (pluginwire.TelegramClickResult, error) {
	return invokeTelegram[pluginwire.TelegramClickResult](ctx, r, pluginwire.TelegramClick, qualified, generation, input)
}

func invokeTelegram[T any](ctx context.Context, r *Registry, kind, qualified, generation string, input any) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, telegramBudget)
	defer cancel()
	var empty T
	name, id := splitPluginType(qualified)
	expected := r.telegramHandler(name, id)
	if expected == nil || expected.identity.InstallID != generation {
		return empty, ErrUnavailable
	}
	data, err := json.Marshal(input)
	if err != nil {
		return empty, err
	}
	result, err := call(ctx, r, name, kind, nil, expected, func(ctx context.Context, e *entry, _ pluginwire.PluginContext) (T, error) {
		raw, err := e.Runtime.Invoke(ctx, kind, id, data)
		if err != nil {
			return empty, err
		}
		var out T
		if jsonv2.Unmarshal(raw, &out, jsonv2.RejectUnknownMembers(true)) != nil {
			return empty, errors.New("invalid Telegram handler result")
		}
		return out, nil
	})
	// A runtime can finish after cancellation, even when it returns a valid result.
	if expected.life.Err() != nil {
		return empty, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err != nil {
		return empty, err
	}
	return result, nil
}
