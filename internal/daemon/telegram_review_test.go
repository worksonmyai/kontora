package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

const (
	telegramTestToken = "111:first-secret"
	telegramTestID    = "tst-tg"
	telegramOutcome   = "Search works <everywhere> & is fast."
)

type telegramSent struct {
	message notify.TelegramMessage
	token   string
	text    string
	data    string
}

type telegramPoll struct {
	token  string
	offset int64
}

// fakeTelegram is a Bot API server. A handler hook runs before the default reply.
type fakeTelegram struct {
	*httptest.Server
	mu        sync.Mutex
	changed   chan struct{}
	nextID    int64
	sent      []telegramSent
	answers   []string
	removed   []int64
	updates   map[string][]map[string]any
	polls     []telegramPoll
	active    map[string]int
	maxActive int
	methods   map[string]int
	hook      func(w http.ResponseWriter, r *http.Request, method string) bool
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	f := &fakeTelegram{changed: make(chan struct{}), updates: map[string][]map[string]any{}, active: map[string]int{}, methods: map[string]int{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, method, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		hook := f.hook
		f.methods[method]++
		f.mu.Unlock()
		if hook != nil && hook(w, r, method) {
			return
		}
		f.serve(w, r, token, method)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeTelegram) serve(w http.ResponseWriter, r *http.Request, token, method string) {
	var in struct {
		Chat      json.RawMessage `json:"chat_id"`
		Text      string          `json:"text"`
		MessageID int64           `json:"message_id"`
		Offset    int64           `json:"offset"`
		Allowed   []string        `json:"allowed_updates"`
		Markup    struct {
			Rows [][]struct {
				Text string `json:"text"`
				Data string `json:"callback_data"`
			} `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	reply := func(result any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "sendMessage":
		f.nextID++
		s := telegramSent{token: token, text: in.Text}
		s.message.ID = f.nextID
		_, _ = fmt.Sscan(strings.Trim(string(in.Chat), `"`), &s.message.Chat.ID)
		if len(in.Markup.Rows) == 1 && in.Markup.Rows[0][0].Text == "Done" {
			s.data = in.Markup.Rows[0][0].Data
		}
		f.sent = append(f.sent, s)
		reply(s.message)
	case "answerCallbackQuery":
		f.answers = append(f.answers, in.Text)
		reply(true)
	case "editMessageReplyMarkup":
		f.removed = append(f.removed, in.MessageID)
		reply(true)
	case "getUpdates":
		if !slices.Equal(in.Allowed, []string{"callback_query"}) {
			http.Error(w, "allowed_updates", http.StatusBadRequest)
			return
		}
		f.polls = append(f.polls, telegramPoll{token, in.Offset})
		f.active[token]++
		f.maxActive = max(f.maxActive, f.active[token])
		defer func() { f.active[token]-- }()
		for {
			var ready []map[string]any
			for _, u := range f.updates[token] {
				if u["update_id"].(int64) >= in.Offset {
					ready = append(ready, u)
				}
			}
			if len(ready) > 0 {
				reply(ready)
				return
			}
			changed := f.changed
			f.mu.Unlock()
			select {
			case <-changed:
			case <-r.Context().Done():
			}
			f.mu.Lock()
			if r.Context().Err() != nil {
				return
			}
		}
	default:
		http.NotFound(w, r)
	}
}

type telegramTap struct {
	token   string
	user    int64
	bot     bool
	message notify.TelegramMessage
	data    string
}

func (f *fakeTelegram) tap(tap telegramTap) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := int64(100)
	for _, updates := range f.updates {
		id += int64(len(updates))
	}
	f.updates[tap.token] = append(f.updates[tap.token], map[string]any{"update_id": id, "callback_query": map[string]any{
		"id": fmt.Sprint(id), "from": map[string]any{"id": tap.user, "is_bot": tap.bot}, "message": tap.message, "data": tap.data,
	}})
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *fakeTelegram) setHook(hook func(w http.ResponseWriter, r *http.Request, method string) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hook = hook
}

func (f *fakeTelegram) read(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeTelegram) messages() (sent []telegramSent) {
	f.read(func() { sent = slices.Clone(f.sent) })
	return sent
}

func (f *fakeTelegram) waitMessage(t *testing.T, n int) telegramSent {
	t.Helper()
	require.Eventually(t, func() bool { return len(f.messages()) >= n }, 5*time.Second, 2*time.Millisecond, "message %d", n)
	require.Len(t, f.messages(), n)
	return f.messages()[n-1]
}

func (f *fakeTelegram) waitAnswer(t *testing.T, n int) (answer string) {
	t.Helper()
	require.Eventually(t, func() bool {
		var count int
		f.read(func() {
			if count = len(f.answers); count >= n {
				answer = f.answers[n-1]
			}
		})
		return count >= n
	}, 5*time.Second, 2*time.Millisecond, "answer %d", n)
	return answer
}

func (f *fakeTelegram) waitRemoved(t *testing.T, id int64) {
	t.Helper()
	require.Eventually(t, func() (ok bool) {
		f.read(func() { ok = slices.Contains(f.removed, id) })
		return ok
	}, 5*time.Second, 2*time.Millisecond, "keyboard of message %d", id)
}

func telegramChannel(users ...string) config.NotifyChannel {
	return config.NotifyChannel{Type: config.NotifyTelegram, SecretEnv: "TEST_TELEGRAM_TOKEN", ChatID: "-500", Review: &config.TelegramReview{AllowedUserIDs: users}}
}

type telegramFixture struct {
	*testHarness
	t      *testing.T
	api    *fakeTelegram
	clock  *workflowWaitTestClock
	cfg    *config.Config
	d      *Daemon
	logs   *syncBuffer
	stop   func()
	opts   []Option
	ticket *ticket.Ticket
}

func newTelegramFixture(t *testing.T, channels map[string]config.NotifyChannel, opts ...Option) *telegramFixture {
	t.Helper()
	t.Setenv("TEST_TELEGRAM_TOKEN", telegramTestToken)
	t.Setenv("TEST_TELEGRAM_OTHER", "222:second-secret")
	f := &telegramFixture{testHarness: newHarness(t), t: t, api: newFakeTelegram(t), clock: newWorkflowWaitTestClock(), logs: &syncBuffer{}, opts: opts}
	f.cfg = f.defaultConfig("true", "true")
	f.cfg.Notifications = config.Notifications{Channels: channels, Default: []string{"tg"}}
	f.start()
	return f
}

// start runs the review worker without a full daemon, so a test controls every observation.
func (f *telegramFixture) start() {
	log := slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.d = f.newDaemon(f.cfg, append([]Option{WithLogger(log), WithTelegramAPI(f.api.URL), WithTelegramReviewClock(f.clock)}, f.opts...)...)
	run := f.d.startNotifications(f.cfg)
	ctx, cancel := context.WithCancel(f.t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { run(ctx) })
	wg.Go(func() { f.d.telegramReviews.run(ctx) })
	f.stop = sync.OnceFunc(func() { cancel(); wg.Wait() })
	f.t.Cleanup(f.stop)
}

func (f *telegramFixture) setStatus(status ticket.Status) {
	require.NoError(f.t, f.ticket.SetField("status", string(status)))
	f.save()
	f.d.observe(f.ticket, notify.OriginDaemon)
}

func (f *telegramFixture) save() {
	data, err := f.ticket.Marshal()
	require.NoError(f.t, err)
	f.seed(string(data))
}

func (f *telegramFixture) seed(content string) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	seedPluginEventTicket(f.testHarness, f.d, telegramTestID, content)
	f.ticket = f.readTask(telegramTestID + ".md")
}

// review moves a ticket with the given outcome into review.
func (f *telegramFixture) review(outcome string) {
	fields := "notify: [human_review, done]\n"
	if outcome != "" {
		fields += fmt.Sprintf("final_summary: %q\n", outcome)
	}
	content := strings.Replace(f.taskMD(telegramTestID, "todo", "one-stage"), "\n---\n", "\nsummary: Run summary only\n"+fields+"---\n", 1)
	f.seed(content)
	f.d.observe(f.ticket, notify.OriginObserved)
	f.setStatus(ticket.StatusHumanReview)
}

func (f *telegramFixture) status() ticket.Status { return f.readTask(telegramTestID + ".md").Status }

func (f *telegramFixture) reload(change func(channels map[string]config.NotifyChannel)) {
	next := *f.cfg
	next.Notifications.Channels = make(map[string]config.NotifyChannel)
	maps.Copy(next.Notifications.Channels, f.cfg.Notifications.Channels)
	change(next.Notifications.Channels)
	f.d.applyNotifications(&next, nil)
	f.d.cfg.Store(&next)
	f.cfg = &next
}

func tapOn(sent telegramSent) telegramTap {
	return telegramTap{token: sent.token, user: 7, message: sent.message, data: sent.data}
}

// The outcome is written after the status in a legacy pipeline without final_outcome.
func TestTelegramReviewWaitsForPipelineOutcome(t *testing.T) {
	for _, tc := range []struct {
		name    string
		flagged bool
		reply   string
		err     error
		want    string
		button  bool
	}{
		{name: "inline", flagged: true, want: "Final Outcome\nstep2 summary", button: true},
		{name: "delayed", reply: "The whole ticket", want: "Final Outcome\nThe whole ticket", button: true},
		{name: "summary fails", err: errors.New("agent failed"), want: "Final Outcome unavailable"},
		{name: "summary is empty", want: "Final Outcome unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEST_TELEGRAM_TOKEN", telegramTestToken)
			h := newHarness(t)
			api := newFakeTelegram(t)
			hook, requests := notifyWireServer(t, http.StatusOK, "ok")
			h.cfg.Agents["agent1"] = config.Agent{Binary: "claude"}
			h.cfg.Pipelines["ship"] = config.PipelineDefinition{Legacy: config.Pipeline{
				{Stage: "step1", Agent: "agent1", OnSuccess: "next", OnFailure: "pause"},
				{Stage: "step2", Agent: "agent1", OnSuccess: "human_review", OnFailure: "pause", FinalOutcome: tc.flagged},
			}}
			h.cfg.Notifications = config.Notifications{
				Channels: map[string]config.NotifyChannel{"tg": telegramChannel("7"), "hook": {Type: config.NotifyWebhook, URL: hook.URL}},
				Default:  []string{"tg", "hook"},
			}
			spawned, release := make(chan struct{}), make(chan struct{})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			d := h.newDaemon(h.cfg, WithTelegramAPI(api.URL),
				WithRunner(stageSummaryRunner(t, filepath.Join(h.tasksDir, telegramTestID+".md"))),
				WithFinalSummarySpawner(func(context.Context, FinalSummaryParams) (string, error) {
					close(spawned)
					<-release
					return tc.reply, tc.err
				}))
			stop := runDaemon(t, d)
			defer releaseOnce()
			h.writeTicket(telegramTestID+".md", notifyTaskMD(h, telegramTestID, "todo", "ship", []string{"human_review"}, nil))
			h.waitForStatus(telegramTestID+".md", ticket.StatusHumanReview, 10*time.Second)
			if !tc.flagged {
				<-spawned
				require.Eventually(t, func() bool { return len(requests()) == 1 }, 5*time.Second, 2*time.Millisecond, "the webhook must not wait")
				time.Sleep(50 * time.Millisecond)
				require.Empty(t, api.messages())
				releaseOnce()
			}
			sent := api.waitMessage(t, 1)
			require.Contains(t, sent.text, tc.want)
			require.Equal(t, tc.button, sent.data != "")
			if tc.want == "Final Outcome unavailable" {
				require.NotContains(t, sent.text, "step2 summary", "a run summary is not the outcome")
			}
			if tc.button {
				api.tap(tapOn(sent))
				require.Equal(t, telegramTestID+" is done.", api.waitAnswer(t, 1))
				h.waitForStatus(telegramTestID+".md", ticket.StatusDone, 5*time.Second)
			}
			stop()
			require.Len(t, api.messages(), 1)
			require.Len(t, requests(), 1)
		})
	}
}

func TestTelegramReviewMessage(t *testing.T) {
	long := strings.Repeat("🙂", 3000)
	for _, tc := range []struct {
		name    string
		outcome string
		prepare func(f *telegramFixture)
		waits   bool
		want    string
		button  bool
	}{
		{name: "outcome", outcome: telegramOutcome, want: "Final Outcome\nSearch works &lt;everywhere&gt; &amp; is fast.", button: true},
		{name: "no outcome", want: "Final Outcome unavailable"},
		{name: "too long", outcome: long, want: "(truncated: open Kontora"},
		{name: "execution never ends", outcome: telegramOutcome, waits: true, want: "Search works", prepare: func(f *telegramFixture) {
			f.d.running[telegramTestID] = func() {}
		}},
		{name: "summary never ends", waits: true, want: "Final Outcome unavailable", prepare: func(f *telegramFixture) {
			f.d.telegramReviews.summaryStarted(telegramTestID)
		}},
		{name: "outcome cannot be read", waits: true, want: "Final Outcome unavailable", prepare: func(f *telegramFixture) {
			f.d.telegramReviews.outcome = func(context.Context, string) (out web.BoardReviewOutcome, settled bool, err error) {
				return out, false, errors.New("disk failed")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": telegramChannel("7")})
			if tc.prepare != nil {
				tc.prepare(f)
			}
			f.review(tc.outcome)
			if tc.waits {
				require.Never(t, func() bool { return len(f.api.messages()) > 0 }, 50*time.Millisecond, 5*time.Millisecond)
				f.clock.Advance(telegramOutcomeWait)
			}
			sent := f.api.waitMessage(t, 1)
			require.Contains(t, sent.text, telegramTestID+": Test ticket")
			require.Contains(t, sent.text, tc.want)
			require.NotContains(t, sent.text, "Run summary only")
			require.Equal(t, tc.button, sent.data != "")
			require.LessOrEqual(t, len(sent.data), 64)
			f.d.observe(f.ticket, notify.OriginDaemon)
			f.stop()
			require.Len(t, f.api.messages(), 1)
		})
	}
}

func TestTelegramReviewTap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(f *telegramFixture, tap *telegramTap)
		want    string
		removed bool
		retry   func(f *telegramFixture) // then a tap on the original message completes the review
	}{
		{name: "approved", want: telegramTestID + " is done.", removed: true},
		{name: "unrelated reload", change: func(f *telegramFixture, _ *telegramTap) {
			f.reload(func(channels map[string]config.NotifyChannel) {
				ch := telegramChannel("7")
				ch.Review.Handler = "reviews/outcome"
				channels["tg"] = ch
				delete(channels, "other")
			})
		}, want: telegramTestID + " is done.", removed: true},
		{name: "wrong user", change: func(_ *telegramFixture, tap *telegramTap) { tap.user = 8 }, want: telegramTapDenied},
		{name: "bot account", change: func(_ *telegramFixture, tap *telegramTap) { tap.bot = true }, want: telegramTapDenied},
		{name: "wrong chat", change: func(_ *telegramFixture, tap *telegramTap) { tap.message.Chat.ID = -501 }, want: telegramTapDenied},
		{name: "wrong message", change: func(_ *telegramFixture, tap *telegramTap) { tap.message.ID++ }, want: telegramTapInactive, removed: true, retry: func(*telegramFixture) {}},
		{name: "wrong user on another copy", change: func(_ *telegramFixture, tap *telegramTap) { tap.user = 8; tap.message.ID++ }, want: telegramTapDenied},
		{name: "wrong bot", change: func(_ *telegramFixture, tap *telegramTap) { tap.token = "222:second-secret" }, want: telegramTapDenied},
		{name: "foreign data", change: func(_ *telegramFixture, tap *telegramTap) { tap.data = "approve:all" }, want: telegramTapDenied},
		{name: "forged handle", change: func(_ *telegramFixture, tap *telegramTap) { tap.data += "x" }, want: telegramTapInactive, removed: true},
		{name: "outcome edited on disk", change: func(f *telegramFixture, _ *telegramTap) {
			require.NoError(f.t, f.ticket.SetField("final_summary", "Another outcome"))
			f.save()
		}, want: telegramTapChanged, removed: true},
		{name: "review session open", change: func(f *telegramFixture, _ *telegramTap) {
			f.d.mu.Lock()
			defer f.d.mu.Unlock()
			f.d.plannotator[telegramTestID] = func() {}
		}, want: telegramTapBusy, retry: func(f *telegramFixture) {
			f.d.mu.Lock()
			defer f.d.mu.Unlock()
			delete(f.d.plannotator, telegramTestID)
		}},
		{name: "status round trip", change: func(f *telegramFixture, _ *telegramTap) {
			before, err := f.ticket.Marshal()
			require.NoError(f.t, err)
			f.setStatus(ticket.StatusTodo)
			f.setStatus(ticket.StatusHumanReview)
			after, err := f.ticket.Marshal()
			require.NoError(f.t, err)
			require.Equal(f.t, string(before), string(after))
			f.api.waitMessage(f.t, 2)
		}, want: telegramTapInactive, removed: true},
		{name: "ticket removed", change: func(f *telegramFixture, _ *telegramTap) {
			f.d.mu.Lock()
			f.d.forgetNotifyLocked(telegramTestID)
			f.d.mu.Unlock()
		}, want: telegramTapInactive, removed: true},
		{name: "expired", change: func(f *telegramFixture, _ *telegramTap) { f.clock.Advance(telegramButtonTTL) }, want: telegramTapInactive, removed: true},
		{name: "reviewer removed", change: func(f *telegramFixture, _ *telegramTap) {
			f.reload(func(channels map[string]config.NotifyChannel) { channels["tg"] = telegramChannel("9") })
		}, want: telegramTapDenied, removed: true},
		{name: "daemon restarted", change: func(f *telegramFixture, _ *telegramTap) {
			f.stop()
			f.start()
			f.save()
		}, want: telegramTapInactive, removed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handlers := &fakeTelegramHandlers{}
			tg, other := telegramChannel("7"), telegramChannel("7")
			tg.Review.Handler = "reviews/outcome"
			other.SecretEnv = "TEST_TELEGRAM_OTHER"
			f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": tg, "other": other}, WithPluginRegistry(handlers))
			f.review(telegramOutcome)
			sent := f.api.waitMessage(t, 1)
			tap := tapOn(sent)
			waitTelegramBound(t, f.d)
			if tc.change != nil {
				tc.change(f, &tap)
			}
			f.api.tap(tap)
			require.Equal(t, tc.want, f.api.waitAnswer(t, 1))
			done := tc.want == telegramTestID+" is done."
			require.Equal(t, done, f.status() == ticket.StatusDone)
			// The disk edit and the open session are unknown before the handler runs.
			require.Equal(t, done || tc.want == telegramTapChanged || tc.want == telegramTapBusy, handlers.clicks() == 1)
			if tc.removed {
				f.api.waitRemoved(t, tap.message.ID)
			}
			if tc.retry != nil {
				tc.retry(f)
				f.api.tap(tapOn(sent))
				require.Equal(t, telegramTestID+" is done.", f.api.waitAnswer(t, 2))
				require.Equal(t, ticket.StatusDone, f.status())
			}
		})
	}
}

func waitTelegramBound(t *testing.T, d *Daemon) {
	t.Helper()
	m := d.telegramReviews
	require.Eventually(t, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, b := range m.buttons {
			if b.message.ID == 0 {
				return false
			}
		}
		return len(m.buttons) > 0
	}, 5*time.Second, time.Millisecond)
}

// A failed keyboard edit leaves the button on screen, so the reviewer can tap it again.
func TestTelegramReviewDuplicateTaps(t *testing.T) {
	f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": telegramChannel("7")})
	f.api.setHook(func(w http.ResponseWriter, _ *http.Request, method string) bool {
		if method == "editMessageReplyMarkup" {
			http.Error(w, `{"ok":false,"description":"message can't be edited"}`, http.StatusBadRequest)
			return true
		}
		return false
	})
	f.review(telegramOutcome)
	sent := f.api.waitMessage(t, 1)
	waitTelegramBound(t, f.d)
	f.api.tap(tapOn(sent))
	require.Equal(t, telegramTestID+" is done.", f.api.waitAnswer(t, 1))
	done, err := f.readTask(telegramTestID + ".md").Marshal()
	require.NoError(t, err)
	for n := 2; n <= 3; n++ {
		f.api.tap(tapOn(sent))
		require.Equal(t, telegramTapInactive, f.api.waitAnswer(t, n))
	}
	after, err := f.readTask(telegramTestID + ".md").Marshal()
	require.NoError(t, err)
	require.Equal(t, string(done), string(after))
	require.Eventually(t, func() (ok bool) {
		f.api.read(func() { ok = f.api.polls[len(f.api.polls)-1].offset == 103 })
		return ok
	}, 5*time.Second, 2*time.Millisecond, "the offset confirms each handled update")
}

func TestTelegramReviewWithdrawn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *telegramFixture)
		log    string
	}{
		{name: "ticket left review", change: func(f *telegramFixture) { f.setStatus(ticket.StatusTodo) }},
		{name: "channel replaced", log: "review notification stopped on reload", change: func(f *telegramFixture) {
			f.reload(func(channels map[string]config.NotifyChannel) {
				ch := telegramChannel("7")
				ch.ChatID = "-900"
				channels["tg"] = ch
			})
		}},
		{name: "channel removed", log: "review notification stopped on reload", change: func(f *telegramFixture) {
			f.reload(func(channels map[string]config.NotifyChannel) { delete(channels, "tg") })
		}},
	} {
		t.Run(tc.name+" while waiting", func(t *testing.T) {
			f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": telegramChannel("7")})
			done := f.d.telegramReviews.summaryStarted(telegramTestID)
			f.review("")
			tc.change(f)
			done()
			f.clock.Advance(telegramOutcomeWait)
			require.Never(t, func() bool { return len(f.api.messages()) > 0 }, 50*time.Millisecond, 5*time.Millisecond)
			f.stop()
			require.Contains(t, f.logs.String(), tc.log)
		})
		t.Run(tc.name+" while sending", func(t *testing.T) {
			f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": telegramChannel("7")})
			arrived, release := make(chan struct{}), make(chan struct{})
			f.api.setHook(func(w http.ResponseWriter, r *http.Request, method string) bool {
				if method != "sendMessage" {
					return false
				}
				close(arrived)
				<-release
				f.api.serve(w, r, telegramTestToken, method)
				return true
			})
			f.review(telegramOutcome)
			<-arrived
			tc.change(f)
			close(release)
			sent := f.api.waitMessage(t, 1)
			f.api.tap(tapOn(sent))
			if len(f.cfg.Notifications.Channels) > 0 {
				require.NotContains(t, f.api.waitAnswer(t, 1), "is done")
			}
			require.NotEqual(t, ticket.StatusDone, f.status())
		})
	}
}

type fakeTelegramHandlers struct {
	fakePluginRegistry
	mu         sync.Mutex
	generation string
	render     func(pluginwire.TelegramRenderInput) (pluginwire.TelegramRenderResult, error)
	click      func(pluginwire.TelegramClickInput) (pluginwire.TelegramClickResult, error)
	clicked    []pluginwire.TelegramClickInput
}

func (f *fakeTelegramHandlers) clicks() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.clicked)
}

func (f *fakeTelegramHandlers) LookupTelegramHandler(name string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cmp.Or(f.generation, "one"), name == "reviews/outcome"
}

func (f *fakeTelegramHandlers) RenderTelegramReview(_ context.Context, _, _ string, in pluginwire.TelegramRenderInput) (pluginwire.TelegramRenderResult, error) {
	if f.render != nil {
		return f.render(in)
	}
	return pluginwire.TelegramRenderResult{Heading: "Please review", Done: in.CanComplete}, nil
}

func (f *fakeTelegramHandlers) ClickTelegramReview(_ context.Context, name, generation string, in pluginwire.TelegramClickInput) (pluginwire.TelegramClickResult, error) {
	if current, _ := f.LookupTelegramHandler(name); current != generation {
		return pluginwire.TelegramClickResult{}, errors.New("plugin unavailable")
	}
	f.mu.Lock()
	f.clicked = append(f.clicked, in)
	f.mu.Unlock()
	if f.click != nil {
		return f.click(in)
	}
	return pluginwire.TelegramClickResult{Complete: true}, nil
}

func TestTelegramReviewHandler(t *testing.T) {
	broken := errors.New("handler failed")
	for _, tc := range []struct {
		name     string
		handlers *fakeTelegramHandlers
		handler  string
		during   func(f *telegramFixture)
		noButton bool
		answer   string
	}{
		{name: "completes", handlers: &fakeTelegramHandlers{}, answer: telegramTestID + " is done."},
		{name: "render fails", noButton: true, handlers: &fakeTelegramHandlers{render: func(pluginwire.TelegramRenderInput) (pluginwire.TelegramRenderResult, error) {
			return pluginwire.TelegramRenderResult{Done: true}, broken
		}}},
		{name: "render declines", noButton: true, handlers: &fakeTelegramHandlers{render: func(pluginwire.TelegramRenderInput) (pluginwire.TelegramRenderResult, error) {
			return pluginwire.TelegramRenderResult{Declined: true}, nil
		}}},
		{name: "handler not loaded", noButton: true, handler: "reviews/other", handlers: &fakeTelegramHandlers{}},
		{name: "click fails", answer: telegramTapFailed, handlers: &fakeTelegramHandlers{click: func(pluginwire.TelegramClickInput) (pluginwire.TelegramClickResult, error) {
			return pluginwire.TelegramClickResult{Complete: true}, broken
		}}},
		{name: "click declines", answer: telegramTapDeclined, handlers: &fakeTelegramHandlers{click: func(pluginwire.TelegramClickInput) (pluginwire.TelegramClickResult, error) {
			return pluginwire.TelegramClickResult{}, nil
		}}},
		{name: "review ends during the click", handlers: &fakeTelegramHandlers{}, answer: telegramTapChanged, during: func(f *telegramFixture) {
			f.setStatus(ticket.StatusTodo)
			f.setStatus(ticket.StatusHumanReview)
		}},
		{name: "reviewer removed during the click", handlers: &fakeTelegramHandlers{}, answer: telegramTapChanged, during: func(f *telegramFixture) {
			f.reload(func(channels map[string]config.NotifyChannel) { channels["tg"] = telegramChannel("9") })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := telegramChannel("7")
			ch.Review.Handler = cmp.Or(tc.handler, "reviews/outcome")
			f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": ch}, WithPluginRegistry(tc.handlers))
			if tc.during != nil {
				tc.handlers.click = func(pluginwire.TelegramClickInput) (pluginwire.TelegramClickResult, error) {
					tc.during(f)
					return pluginwire.TelegramClickResult{Complete: true}, nil
				}
			}
			f.review(telegramOutcome)
			sent := f.api.waitMessage(t, 1)
			require.Contains(t, sent.text, "Final Outcome\nSearch works")
			require.Equal(t, tc.noButton, sent.data == "")
			require.Equal(t, !tc.noButton, strings.HasPrefix(sent.text, "Please review\n"))
			if tc.noButton {
				return
			}
			waitTelegramBound(t, f.d)
			f.api.tap(tapOn(sent))
			require.Equal(t, tc.answer, f.api.waitAnswer(t, 1))
			require.Equal(t, strings.HasSuffix(tc.answer, "is done."), f.status() == ticket.StatusDone)
			require.Equal(t, []pluginwire.TelegramClickInput{{
				Ticket: pluginwire.TelegramTicket{ID: telegramTestID, Title: "Test ticket " + telegramTestID}, Outcome: telegramOutcome, UserID: "7",
			}}, tc.handlers.clicked)
		})
	}
	t.Run("handler replaced after the message", func(t *testing.T) {
		handlers := &fakeTelegramHandlers{}
		ch := telegramChannel("7")
		ch.Review.Handler = "reviews/outcome"
		f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": ch}, WithPluginRegistry(handlers))
		f.review(telegramOutcome)
		sent := f.api.waitMessage(t, 1)
		waitTelegramBound(t, f.d)
		handlers.mu.Lock()
		handlers.generation = "two"
		handlers.mu.Unlock()
		f.api.tap(tapOn(sent))
		require.Equal(t, telegramTapInactive, f.api.waitAnswer(t, 1))
		f.api.waitRemoved(t, sent.message.ID)
		require.Zero(t, handlers.clicks())
		require.Equal(t, ticket.StatusHumanReview, f.status())
	})
}

func TestTelegramReviewPackage(t *testing.T) {
	t.Setenv("TEST_TELEGRAM_TOKEN", telegramTestToken)
	for _, tc := range []struct {
		outcome, heading string
		button           bool
	}{
		{"Search works.", "Ready for review", true},
		{"Blocked: choose a retention period.", "Blocked: open Kontora to reply", false},
	} {
		h := newReloadHarness(t)
		dir, err := filepath.Abs("../../plugins/telegram-review")
		require.NoError(t, err)
		h.cfg.PluginsDir = t.TempDir()
		h.cfg.Plugins = map[string]config.Plugin{"reviews": {Package: dir}}
		ch := telegramChannel("7")
		ch.Review.Handler = "reviews/outcome"
		h.cfg.Notifications = config.Notifications{Channels: map[string]config.NotifyChannel{"tg": ch}, Default: []string{"tg"}, AllChanges: true}
		h.cfg.Web.Enabled = new(false)
		text, err := yaml.Marshal(h.cfg)
		require.NoError(t, err)
		h.writeTicket(telegramTestID+".md", notifyTaskMD(h.testHarness, telegramTestID, "open", "one-stage", []string{"human_review"}, nil))
		api := newFakeTelegram(t)
		d := h.newDaemonWithConfig(t, string(text), WithTelegramAPI(api.URL))
		stop := runDaemon(t, d)
		tk := h.readTask(telegramTestID + ".md")
		require.NoError(t, tk.SetField("status", "human_review"))
		require.NoError(t, tk.SetField("final_summary", tc.outcome))
		saveWorkflowWaitTestTicket(t, h.taskPath(telegramTestID+".md"), tk)
		sent := api.waitMessage(t, 1)
		require.True(t, strings.HasPrefix(sent.text, tc.heading+"\n"), sent.text)
		require.Contains(t, sent.text, tc.outcome)
		require.Equal(t, tc.button, sent.data != "")
		if tc.button {
			waitTelegramBound(t, d)
			api.tap(tapOn(sent))
			require.Equal(t, telegramTestID+" is done.", api.waitAnswer(t, 1))
			h.waitForStatus(telegramTestID+".md", ticket.StatusDone, 5*time.Second)
		}
		stop()
	}
}

func TestTelegramReviewSharedBot(t *testing.T) {
	second := telegramChannel("7")
	second.ChatID = "-600"
	f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": telegramChannel("7"), "two": second})
	active := func() (n int) {
		f.api.read(func() { n = f.api.active[telegramTestToken] })
		return n
	}
	require.Eventually(t, func() bool { return active() == 1 }, 5*time.Second, 2*time.Millisecond)
	f.reload(func(channels map[string]config.NotifyChannel) { delete(channels, "two") })
	require.Never(t, func() bool { return active() != 1 }, 50*time.Millisecond, 2*time.Millisecond)
	f.review(telegramOutcome)
	waitTelegramBound(t, f.d)
	f.api.tap(tapOn(f.api.waitMessage(t, 1)))
	require.Contains(t, f.api.waitAnswer(t, 1), "is done")
	f.reload(func(channels map[string]config.NotifyChannel) {
		ch := telegramChannel("7")
		ch.Review = nil
		channels["tg"] = ch
	})
	require.Eventually(t, func() bool { return active() == 0 }, 5*time.Second, 2*time.Millisecond)
	f.api.read(func() { require.Equal(t, 1, f.api.maxActive) })
}

func TestTelegramReviewPollFailures(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"webhook", `{"ok":false,"description":"Conflict: can't use getUpdates method while webhook is active"}`, "the bot has a webhook", http.StatusConflict},
		{"competing poller", `{"ok":false,"description":"Conflict: terminated by other getUpdates request"}`, "another program reads this bot's updates", http.StatusConflict},
		{"echoed URL", strings.Repeat("x", 190) + " /bot" + telegramTestToken + "/getUpdates", "retrying", http.StatusBadGateway},
		{"redirect", "", "retrying", http.StatusFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTelegramFixture(t, nil)
			f.api.setHook(func(w http.ResponseWriter, r *http.Request, method string) bool {
				if method != "getUpdates" {
					return false
				}
				w.Header().Set("Location", r.URL.Path+"/redirected")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
				return true
			})
			f.reload(func(channels map[string]config.NotifyChannel) { channels["tg"] = telegramChannel("7") })
			require.Eventually(t, func() bool { return strings.Contains(f.logs.String(), tc.want) }, 5*time.Second, 2*time.Millisecond)
			polls := func() (n int) {
				f.api.read(func() { n = f.api.methods["getUpdates"] })
				return n
			}
			polling := func() (ok bool) {
				f.api.read(func() { ok = f.api.active[telegramTestToken] > 0 })
				return ok
			}
			require.Eventually(t, func() bool { f.clock.Advance(time.Minute); return polls() > 2 }, 5*time.Second, 5*time.Millisecond)
			f.api.setHook(nil)
			require.Eventually(t, func() bool {
				f.clock.Advance(time.Minute)
				return polling()
			}, 5*time.Second, 5*time.Millisecond)
			f.stop()
			require.Equal(t, 1, strings.Count(f.logs.String(), tc.want), "one report per failure")
			require.NotContains(t, f.logs.String(), "first-secret")
			f.api.read(func() {
				for method := range f.api.methods {
					require.Contains(t, []string{"getUpdates", "getUpdates/redirected"}, method)
				}
				require.Zero(t, f.api.methods["getUpdates/redirected"], "the token must not follow a redirect")
			})
		})
	}
}

func TestTelegramReviewSendFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses []int
		want     int
		sent     bool
	}{
		{"rate limited then accepted", []int{http.StatusTooManyRequests, http.StatusBadGateway}, 3, true},
		{"unauthorized", []int{http.StatusUnauthorized}, 1, false},
		{"unavailable", []int{503, 503, 503}, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": telegramChannel("7")})
			var mu sync.Mutex
			var attempts int
			f.api.setHook(func(w http.ResponseWriter, _ *http.Request, method string) bool {
				if method != "sendMessage" {
					return false
				}
				mu.Lock()
				defer mu.Unlock()
				attempts++
				if attempts > len(tc.statuses) {
					return false
				}
				w.WriteHeader(tc.statuses[attempts-1])
				_, _ = fmt.Fprintf(w, `{"ok":false,"description":"bot%s","parameters":{"retry_after":30}}`, telegramTestToken)
				return true
			})
			f.review(telegramOutcome)
			finished := func() bool {
				return strings.Contains(f.logs.String(), "review notification sent") || strings.Contains(f.logs.String(), "review notification failed, dropping")
			}
			require.Eventually(t, func() bool { f.clock.Advance(10 * time.Second); return finished() }, 5*time.Second, 5*time.Millisecond)
			f.stop()
			require.Equal(t, tc.want, attempts)
			require.Equal(t, tc.sent, len(f.api.messages()) == 1)
			require.NotContains(t, f.logs.String(), "first-secret")
		})
	}
}

func TestTelegramReviewPendingLimit(t *testing.T) {
	f := newTelegramFixture(t, map[string]config.NotifyChannel{"tg": telegramChannel("7")})
	m := f.d.telegramReviews
	m.outcome = func(context.Context, string) (web.BoardReviewOutcome, bool, error) {
		return web.BoardReviewOutcome{Status: string(ticket.StatusHumanReview)}, false, nil
	}
	for i := range maxTelegramPending + 1 {
		rest := m.divert(notify.Event{TicketID: fmt.Sprintf("t-%d", i), To: "human_review"}, []string{"tg", "tg", "mm"})
		require.Equal(t, []string{"mm"}, rest)
	}
	require.Equal(t, []string{"tg"}, m.divert(notify.Event{TicketID: "t-1", To: "done"}, []string{"tg"}))
	require.Eventually(t, func() bool {
		return strings.Contains(f.logs.String(), `"review notification dropped" channel=tg ticket=t-256`)
	}, 5*time.Second, 2*time.Millisecond)
	f.stop()
	require.Empty(t, m.pending)
}
