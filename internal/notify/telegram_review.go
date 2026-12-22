package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// Telegram counts the text after parsing entities, in UTF-16 code units.
	maxTelegramText  = 4096
	maxTelegramTitle = 300
	maxTelegramReply = 4 << 20

	telegramTruncated = "\n(truncated: open Kontora to read the whole Final Outcome)"
)

// TelegramReview is the message a reviewer decides on.
type TelegramReview struct {
	Heading, TicketID, Title string
	Outcome                  string // empty when the ticket has none
}

// Text reports whether the outcome was cut, so a caller can withhold approval
// of text the reviewer could not read.
func (r TelegramReview) Text() (text string, truncated bool) {
	title, cut := cutUTF16(r.Title, maxTelegramTitle)
	if cut {
		title += "…"
	}
	head := r.TicketID
	if title != "" {
		head += ": " + title
	}
	if r.Heading != "" {
		head = r.Heading + "\n\n" + head
	}
	if strings.TrimSpace(r.Outcome) == "" {
		return head + "\nFinal Outcome unavailable", false
	}
	head += "\n\nFinal Outcome\n"
	if _, over := cutUTF16(head+r.Outcome, maxTelegramText); !over {
		return head + r.Outcome, false
	}
	text, _ = cutUTF16(head+r.Outcome, maxTelegramText-len(telegramTruncated))
	return text + telegramTruncated, true
}

func cutUTF16(s string, limit int) (string, bool) {
	units := 0
	for i, r := range s {
		n := 1
		if r > 0xFFFF {
			n = 2
		}
		if units+n > limit {
			return s[:i], true
		}
		units += n
	}
	return s, false
}

type TelegramMessage struct {
	ID   int64 `json:"message_id"`
	Chat struct {
		ID int64 `json:"id"`
	} `json:"chat"`
}

type TelegramCallback struct {
	ID   string `json:"id"`
	From struct {
		ID    int64 `json:"id"`
		IsBot bool  `json:"is_bot"`
	} `json:"from"`
	Message *TelegramMessage `json:"message"`
	Data    string           `json:"data"`
}

type TelegramUpdate struct {
	ID       int64             `json:"update_id"`
	Callback *TelegramCallback `json:"callback_query"`
}

// TelegramError never contains the token or a request URL.
type TelegramError struct {
	Status     int // zero for a transport failure
	Retry      bool
	RetryAfter time.Duration
	Err        error
}

func (e *TelegramError) Error() string { return e.Err.Error() }
func (e *TelegramError) Unwrap() error { return e.Err }

// SendReview sends text with a Done button if callbackData is set.
func (t *Telegram) SendReview(ctx context.Context, client *http.Client, text, callbackData string) (TelegramMessage, error) {
	payload := map[string]any{"chat_id": t.ChatID, "text": html.EscapeString(text), "parse_mode": "HTML"}
	if callbackData != "" {
		payload["reply_markup"] = telegramKeyboard([]map[string]string{{"text": "Done", "callback_data": callbackData}})
	}
	var message TelegramMessage
	err := t.call(ctx, client, "sendMessage", payload, &message)
	if err == nil && (message.ID == 0 || message.Chat.ID == 0) {
		err = &TelegramError{Err: errors.New("sendMessage returned no message identity")}
	}
	return message, err
}

func telegramKeyboard(rows ...[]map[string]string) map[string]any {
	if rows == nil {
		rows = [][]map[string]string{}
	}
	return map[string]any{"inline_keyboard": rows}
}

func (t *Telegram) RemoveKeyboard(ctx context.Context, client *http.Client, message TelegramMessage) error {
	return t.call(ctx, client, "editMessageReplyMarkup", map[string]any{
		"chat_id": message.Chat.ID, "message_id": message.ID, "reply_markup": telegramKeyboard(),
	}, nil)
}

func (t *Telegram) AnswerCallback(ctx context.Context, client *http.Client, id, text string) error {
	return t.call(ctx, client, "answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text}, nil)
}

// Updates waits up to wait for button taps. An offset confirms every earlier update.
func (t *Telegram) Updates(ctx context.Context, client *http.Client, offset int64, wait time.Duration) ([]TelegramUpdate, error) {
	var updates []TelegramUpdate
	err := t.call(ctx, client, "getUpdates", map[string]any{
		"offset": offset, "timeout": int(wait.Seconds()), "allowed_updates": []string{"callback_query"},
	}, &updates)
	return updates, err
}

func (t *Telegram) call(ctx context.Context, client *http.Client, method string, payload, result any) error {
	if t.Token == "" {
		return &TelegramError{Err: errNoCredential}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return &TelegramError{Err: err}
	}
	req, err := t.post(ctx, method, body)
	if err != nil {
		return &TelegramError{Err: t.redact(err)}
	}
	resp, err := client.Do(req)
	if err != nil {
		return &TelegramError{Retry: !errors.Is(ctx.Err(), context.Canceled), Err: t.redact(err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTelegramReply))
	if err != nil {
		return &TelegramError{Retry: !errors.Is(ctx.Err(), context.Canceled), Err: t.redact(err)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		limited := resp.StatusCode == http.StatusTooManyRequests
		failure := &TelegramError{
			Status: resp.StatusCode, Retry: limited || resp.StatusCode >= 500,
			Err: fmt.Errorf("http %d: %s", resp.StatusCode, t.errorText(data)),
		}
		if limited {
			failure.RetryAfter = max(retryAfterHeader(resp.Header.Get("Retry-After"), time.Now()), telegramRetryAfter(data))
		}
		return failure
	}
	reply := struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}{}
	if json.Unmarshal(data, &reply) != nil || !reply.OK {
		return &TelegramError{Status: resp.StatusCode, Err: fmt.Errorf("%s returned an invalid reply", method)}
	}
	if result != nil && json.Unmarshal(reply.Result, result) != nil {
		return &TelegramError{Status: resp.StatusCode, Err: fmt.Errorf("%s returned an invalid result", method)}
	}
	return nil
}

func (t *Telegram) redact(err error) error {
	err = redactURL(err)
	if text := t.redactText(err.Error()); text != err.Error() {
		return errors.New(text)
	}
	return err
}

// errorText redacts before cutting: a cut through the token would hide it from the search.
func (t *Telegram) errorText(body []byte) string {
	text := t.redactText(string(bytes.TrimSpace(body)))
	return strings.ToValidUTF8(text[:min(len(text), bodyPrefix)], "")
}

// A proxy can echo the request path, and the token in it, in its error page.
func (t *Telegram) redactText(text string) string {
	return strings.NewReplacer(t.Token, "[redacted]", url.PathEscape(t.Token), "[redacted]").Replace(text)
}
