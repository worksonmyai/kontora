package worker

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const telegramBudget = 3 * time.Second

func (p *Plugin) invokeTelegram(ctx context.Context, kind, id string, input json.RawMessage) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, telegramBudget)
	defer cancel()
	var out json.RawMessage
	if err := p.call(ctx, telegramBudget, request{Method: "invoke", Kind: kind, ID: id, Input: input}, &out); err != nil {
		return nil, err
	}
	if err := p.life.Err(); err != nil {
		return nil, err
	}
	return out, ctx.Err()
}

// isolatedKind reports whether kind runs without any host access.
func isolatedKind(kind string) bool { return kind == "tool" || pluginwire.IsTelegramKind(kind) }

func checkIsolatedResult(kind string, raw json.RawMessage) error {
	if kind == "tool" {
		return checkToolResult(raw)
	}
	return checkTelegramResult(kind, raw)
}

func checkTelegramResult(kind string, raw json.RawMessage) error {
	var err error
	if kind == pluginwire.TelegramRender {
		var result pluginwire.TelegramRenderResult
		if err = jsonv2.Unmarshal(raw, &result, jsonv2.RejectUnknownMembers(true)); err == nil {
			return result.Validate()
		}
	} else {
		var result pluginwire.TelegramClickResult
		err = jsonv2.Unmarshal(raw, &result, jsonv2.RejectUnknownMembers(true))
	}
	if err != nil {
		return errors.New("invalid Telegram handler result")
	}
	return nil
}
