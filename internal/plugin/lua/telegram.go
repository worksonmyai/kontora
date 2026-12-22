package lua

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"time"

	glua "github.com/yuin/gopher-lua"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const telegramTimeout = 3 * time.Second

// completeReview has no fields: the host already knows which tap it verified.
type completeReview struct{}

func (v *vm) describeTelegramHandlers(d *declaration, desc *pluginwire.Descriptor, names map[string]bool) error {
	tables := arrayOf[*glua.LTable](d, "telegram_handlers")
	if d.err != nil {
		return d.err
	}
	for i, t := range tables {
		item := declaration{ctx: d.ctx, table: t}
		item.checkKeys("id", "render", "on_click")
		id := item.text("id")
		render, click := field[*glua.LFunction](&item, "render"), field[*glua.LFunction](&item, "on_click")
		path := fmt.Sprintf("telegram_handlers[%d]", i+1)
		switch {
		case item.err != nil:
			return fmt.Errorf("%s: %w", path, item.err)
		case !pluginwire.ValidLocalID(id):
			return fmt.Errorf("%s: invalid id %q", path, id)
		case names[id]:
			return fmt.Errorf("%s: duplicate id %q", path, id)
		case render == nil || click == nil:
			return fmt.Errorf("%s: requires render and on_click functions", path)
		}
		names[id] = true
		v.callbacks[callbackKey{pluginwire.TelegramRender, id}] = callback{fn: render}
		v.callbacks[callbackKey{pluginwire.TelegramClick, id}] = callback{fn: click}
		desc.TelegramHandlers = append(desc.TelegramHandlers, pluginwire.TelegramHandlerDescriptor{ID: id})
	}
	return nil
}

func (v *vm) telegramModule() *glua.LTable {
	module := v.L.NewTable()
	module.RawSetString("review", v.telegramCall("k.telegram.review", pluginwire.TelegramRender, func(L *glua.LState) int {
		d := declaration{ctx: L.Context(), table: L.CheckTable(1)}
		d.checkKeys("heading", "done")
		layout := pluginwire.TelegramRenderResult{Heading: d.text("heading"), Done: d.flag("done")}
		if d.err == nil {
			d.err = layout.Validate()
		}
		if d.err != nil {
			L.RaiseError("k.telegram.review: %s", d.err)
		}
		return pushUserData(L, layout)
	}))
	module.RawSetString("complete_review", v.telegramCall("k.telegram.complete_review", pluginwire.TelegramClick, func(L *glua.LState) int {
		if L.GetTop() != 0 {
			L.RaiseError("k.telegram.complete_review takes no arguments: it completes the review that was tapped")
		}
		return pushUserData(L, completeReview{})
	}))
	return module
}

func pushUserData(state *glua.LState, value any) int {
	data := state.NewUserData()
	data.Value = value
	state.Push(data)
	return 1
}

func (v *vm) telegramCall(name, kind string, fn glua.LGFunction) *glua.LFunction {
	callback := "render"
	if kind == pluginwire.TelegramClick {
		callback = "on_click"
	}
	return v.L.NewFunction(func(L *glua.LState) int {
		if !v.inCall || v.isolatedKind != kind {
			L.RaiseError("%s is only available in a Telegram handler's %s callback", name, callback)
		}
		return fn(L)
	})
}

func (p *Plugin) invokeTelegram(ctx context.Context, kind, id string, raw json.RawMessage) (json.RawMessage, error) {
	if kind == pluginwire.TelegramRender {
		return invokeTelegram[pluginwire.TelegramRenderInput](ctx, p, kind, id, raw, func(value any) (pluginwire.TelegramRenderResult, error) {
			if value == nil {
				return pluginwire.TelegramRenderResult{Declined: true}, nil
			}
			layout, ok := value.(pluginwire.TelegramRenderResult)
			if !ok {
				return layout, errors.New("render must return k.telegram.review{...} or nil")
			}
			return layout, nil
		})
	}
	return invokeTelegram[pluginwire.TelegramClickInput](ctx, p, kind, id, raw, func(value any) (pluginwire.TelegramClickResult, error) {
		_, complete := value.(completeReview)
		if value != nil && !complete {
			return pluginwire.TelegramClickResult{}, errors.New("on_click must return k.telegram.complete_review() or nil")
		}
		return pluginwire.TelegramClickResult{Complete: complete}, nil
	})
}

func invokeTelegram[In, Out any](ctx context.Context, p *Plugin, kind, id string, raw json.RawMessage, decode func(any) (Out, error)) (json.RawMessage, error) {
	var input In
	if err := jsonv2.Unmarshal(raw, &input, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("invalid Telegram handler input: %w", err)
	}
	var result Out
	err := p.callIsolated(ctx, callbackKey{kind, p.localType(id)}, telegramTimeout, func(v *vm, handler callback) error {
		return v.invoke(handler.fn, []any{input}, glua.MultRet, func(value glua.LValue) error {
			var returned any
			switch value := value.(type) {
			case *glua.LNilType:
			case *glua.LUserData:
				returned = value.Value
			default:
				returned = value
			}
			var err error
			result, err = decode(returned)
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}
