package pluginwire

import (
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"
)

const (
	telegramHandlers = "telegram_handlers"

	TelegramRender = "telegram_render"
	TelegramClick  = "telegram_click"

	MaxTelegramHeadingRunes = 200
)

// IsTelegramKind reports whether kind runs one of a Telegram handler's callbacks.
func IsTelegramKind(kind string) bool { return kind == TelegramRender || kind == TelegramClick }

type TelegramHandlerDescriptor struct {
	ID string `json:"id"`
}

type TelegramTicket struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type TelegramRenderInput struct {
	Ticket      TelegramTicket `json:"ticket"`
	Outcome     string         `json:"outcome"`
	CanComplete bool           `json:"can_complete"`
}

type TelegramRenderResult struct {
	Heading  string `json:"heading,omitempty"`
	Done     bool   `json:"done"`
	Declined bool   `json:"declined,omitempty"`
}

type TelegramClickInput struct {
	Ticket  TelegramTicket `json:"ticket"`
	Outcome string         `json:"outcome"`
	UserID  string         `json:"user_id"`
}

type TelegramClickResult struct {
	Complete bool `json:"complete"`
}

func (r TelegramRenderResult) Validate() error {
	if r.Declined && (r.Heading != "" || r.Done) {
		return errors.New("a declined Telegram review cannot request a layout")
	}
	if utf8.RuneCountInString(r.Heading) > MaxTelegramHeadingRunes || r.Heading != "" && !plainDisplayText(r.Heading) {
		return fmt.Errorf("heading must contain at most %d characters of plain text on one line", MaxTelegramHeadingRunes)
	}
	return nil
}

func (d Descriptor) validateTelegramHandlers() error {
	if len(d.TelegramHandlers) == 0 {
		return nil
	}
	if d.APIVersion != 2 || !slices.Contains(d.RequiredFeatures, telegramHandlers) {
		return errors.New("telegram_handlers require API 2 and telegram_handlers in required_features")
	}
	seen := make(map[string]bool, len(d.TelegramHandlers))
	for _, h := range d.TelegramHandlers {
		if !ValidLocalID(h.ID) || seen[h.ID] {
			return fmt.Errorf("telegram_handlers: invalid or duplicate id %q", h.ID)
		}
		seen[h.ID] = true
	}
	return nil
}
