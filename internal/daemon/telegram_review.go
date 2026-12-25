package daemon

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

const (
	telegramOutcomeWait   = finalSummaryTimeout + 10*time.Second
	telegramOutcomePoll   = 2 * time.Second
	telegramButtonTTL     = 24 * time.Hour
	telegramSweep         = time.Minute
	telegramLongPoll      = 50 * time.Second
	telegramCallTimeout   = 10 * time.Second
	telegramTapTimeout    = 8 * time.Second
	telegramMaxRetryDelay = time.Minute

	maxTelegramPending   = 256
	maxTelegramButtons   = 1024
	maxTelegramRemovals  = 1024
	telegramCallbackData = "kontora:"
)

var (
	errTelegramWithdrawn = errors.New("ticket left review")
	errTelegramRoute     = errors.New("notification route changed")
	errTelegramStopped   = errors.New("daemon stopped")
)

// telegramHandlers is the part of the plugin registry that runs review handlers.
type telegramHandlers interface {
	LookupTelegramHandler(qualified string) (generation string, ok bool)
	RenderTelegramReview(ctx context.Context, qualified, generation string, input pluginwire.TelegramRenderInput) (pluginwire.TelegramRenderResult, error)
	ClickTelegramReview(ctx context.Context, qualified, generation string, input pluginwire.TelegramClickInput) (pluginwire.TelegramClickResult, error)
}

// telegramRoute is immutable. Its pointer is the route generation.
type telegramRoute struct {
	name   string
	bot    *notify.Telegram
	review config.TelegramReview
}

type telegramPendingKey struct {
	ticket string
	route  *telegramRoute
}

// telegramPending waits for one ticket's Final Outcome during one review visit.
type telegramPending struct {
	telegramPendingKey
	title    string
	admitted time.Time
	wake     chan struct{}
	ctx      context.Context
	cancel   context.CancelCauseFunc
}

// telegramButton binds a Done button to the outcome shown above it.
type telegramButton struct {
	id         string
	route      *telegramRoute
	ticket     pluginwire.TelegramTicket
	outcome    string
	revision   string
	generation string // of the Lua handler that requested the layout
	expires    time.Time
	message    notify.TelegramMessage // zero until Telegram accepts the send
	busy       bool
}

type telegramRemoval struct {
	bot     *notify.Telegram
	message notify.TelegramMessage
}

type telegramDrop struct {
	channel, ticket string
}

// telegramReviews sends review notifications with a Done button and handles
// taps on it. Its mutex is taken after d.mu and never held during I/O.
type telegramReviews struct {
	log      *slog.Logger
	clock    WorkflowWaitClock
	client   *http.Client
	outcome  func(ctx context.Context, id string) (web.BoardReviewOutcome, bool, error)
	complete func(ctx context.Context, id, revision string, authorize func() error) error
	handlers func() telegramHandlers
	result   func(channel, result string)

	routesChanged chan struct{}
	removalsReady chan struct{}

	mu        sync.Mutex
	wg        sync.WaitGroup
	started   bool
	stopped   bool
	routes    map[string]*telegramRoute
	attempts  int
	backoff   time.Duration
	timeout   time.Duration
	pending   map[telegramPendingKey]*telegramPending
	buttons   map[string]*telegramButton
	removals  []telegramRemoval
	dropped   []telegramDrop
	summaries map[string]int
}

func newTelegramReviews() *telegramReviews {
	return &telegramReviews{
		clock: realWorkflowWaitClock{},
		// A redirect would repeat the token-bearing path to another origin.
		client:        &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		routesChanged: make(chan struct{}, 1),
		removalsReady: make(chan struct{}, 1),
		routes:        make(map[string]*telegramRoute),
		pending:       make(map[telegramPendingKey]*telegramPending),
		buttons:       make(map[string]*telegramButton),
		summaries:     make(map[string]int),
	}
}

// WithTelegramReviewClock replaces the clock for outcome waits, retries and button expiry.
func WithTelegramReviewClock(clock WorkflowWaitClock) Option {
	return func(d *Daemon) { d.telegramReviews.clock = clock }
}

// WithTelegramAPI replaces the Bot API root for every Telegram channel.
func WithTelegramAPI(url string) Option {
	return func(d *Daemon) { d.telegramAPI = url }
}

func (m *telegramReviews) attach(d *Daemon) {
	m.log = d.log
	m.outcome = d.boardReviewOutcome
	m.complete = func(ctx context.Context, id, revision string, authorize func() error) error {
		_, err := d.completeReview(ctx, id, web.ReviewCompleteRequest{ReviewRevision: revision}, authorize)
		return err
	}
	m.handlers = func() telegramHandlers {
		if d.pluginOverride != nil {
			handlers, _ := d.pluginOverride.(telegramHandlers)
			return handlers
		}
		if r := d.pluginRuntime.Load(); r != nil {
			return r
		}
		return nil
	}
	m.result = func(channel, result string) {
		d.metrics.Notification(context.Background(), channel, result)
	}
}

func wakeTelegram(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// setRoutes runs under publication locks. A route whose channel was rebuilt is
// a new generation, so nothing pending or displayed moves to it.
func (m *telegramReviews) setRoutes(next map[string]*telegramRoute, opts notify.Options) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts = cmp.Or(opts.Attempts, 3)
	m.backoff = cmp.Or(opts.Backoff, time.Second)
	m.timeout = cmp.Or(opts.Timeout, telegramCallTimeout)
	for name, route := range next {
		if current := m.routes[name]; current != nil && current.bot == route.bot {
			next[name] = current
		}
	}
	m.routes = next
	for _, p := range m.pending {
		if next[p.route.name] != p.route {
			m.cancelLocked(p, errTelegramRoute)
		}
	}
	for _, b := range m.buttons {
		if next[b.route.name] != b.route {
			m.closeLocked(b)
		}
	}
	wakeTelegram(m.routesChanged)
}

// divert takes the review destinations of a human_review event.
func (m *telegramReviews) divert(e notify.Event, channels []string) []string {
	if e.To != string(ticket.StatusHumanReview) {
		return channels
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var rest []string
	for _, name := range channels {
		route := m.routes[name]
		if route == nil {
			rest = append(rest, name)
			continue
		}
		key := telegramPendingKey{e.TicketID, route}
		if m.pending[key] != nil {
			continue
		}
		if m.stopped || len(m.pending) >= maxTelegramPending {
			// The caller can hold the daemon lock, so run logs this later.
			if len(m.dropped) < maxTelegramPending {
				m.dropped = append(m.dropped, telegramDrop{name, e.TicketID})
			}
			wakeTelegram(m.routesChanged)
			continue
		}
		p := &telegramPending{telegramPendingKey: key, title: e.Fields.Title, admitted: m.clock.Now(), wake: make(chan struct{}, 1)}
		p.ctx, p.cancel = context.WithCancelCause(context.Background())
		m.pending[key] = p
		if m.started {
			m.wg.Go(func() { m.await(p) })
		}
	}
	return rest
}

func (m *telegramReviews) cancelLocked(p *telegramPending, cause error) {
	delete(m.pending, p.telegramPendingKey)
	p.cancel(cause)
}

func (m *telegramReviews) closeLocked(b *telegramButton) {
	delete(m.buttons, b.id)
	if b.message.ID != 0 {
		m.removeKeyboardLocked(b.route.bot, b.message)
	}
}

func (m *telegramReviews) removeKeyboardLocked(bot *notify.Telegram, message notify.TelegramMessage) {
	if len(m.removals) < maxTelegramRemovals {
		m.removals = append(m.removals, telegramRemoval{bot, message})
		wakeTelegram(m.removalsReady)
	}
}

// observe ends the review visit when the ticket leaves human_review. A later
// return is a new visit, even with identical contents.
func (m *telegramReviews) observe(id string, status ticket.Status) {
	if status == ticket.StatusHumanReview {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.pending {
		if p.ticket == id {
			m.cancelLocked(p, errTelegramWithdrawn)
		}
	}
	for _, b := range m.buttons {
		if b.ticket.ID == id {
			m.closeLocked(b)
		}
	}
}

// wake rechecks a ticket after its execution or summary pass ends.
func (m *telegramReviews) wake(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.pending {
		if p.ticket == id {
			wakeTelegram(p.wake)
		}
	}
}

func (m *telegramReviews) summaryStarted(id string) (done func()) {
	m.mu.Lock()
	m.summaries[id]++
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		if m.summaries[id]--; m.summaries[id] == 0 {
			delete(m.summaries, id)
		}
		m.mu.Unlock()
		m.wake(id)
	}
}

func (m *telegramReviews) summaryActive(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.summaries[id] > 0
}

func (m *telegramReviews) run(ctx context.Context) {
	m.mu.Lock()
	m.started = true
	for _, p := range m.pending {
		m.wg.Go(func() { m.await(p) })
	}
	m.mu.Unlock()
	m.wg.Go(func() { m.sweep(ctx) })

	m.reconcile(ctx)

	m.mu.Lock()
	m.stopped = true
	for _, p := range m.pending {
		m.cancelLocked(p, errTelegramStopped)
	}
	m.mu.Unlock()
	// stopped prevents divert from adding workers while Wait is active.
	m.wg.Wait()
	m.reportDropped()
}

func (m *telegramReviews) reportDropped() {
	m.mu.Lock()
	dropped := m.dropped
	m.dropped = nil
	m.mu.Unlock()
	for _, drop := range dropped {
		m.log.Warn("review notification dropped", "channel", drop.channel, "ticket", drop.ticket)
		m.result(drop.channel, notify.ResultDropped)
	}
}

func (m *telegramReviews) sleep(ctx context.Context, delay time.Duration, wake <-chan struct{}) {
	timer := m.clock.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C():
	case <-wake:
	case <-ctx.Done():
	}
}

func (m *telegramReviews) await(p *telegramPending) {
	defer func() {
		cause := context.Cause(p.ctx)
		m.mu.Lock()
		if m.pending[p.telegramPendingKey] == p {
			delete(m.pending, p.telegramPendingKey)
		}
		m.mu.Unlock()
		p.cancel(nil)
		switch {
		case errors.Is(cause, errTelegramRoute):
			m.log.Warn("review notification stopped on reload", "channel", p.route.name, "ticket", p.ticket)
			m.result(p.route.name, notify.ResultStoppedOnReload)
		case errors.Is(cause, errTelegramStopped):
			m.log.Warn("review notification dropped, daemon stopped", "channel", p.route.name, "ticket", p.ticket)
			m.result(p.route.name, notify.ResultDropped)
		}
	}()
	deadline := p.admitted.Add(telegramOutcomeWait)
	for p.ctx.Err() == nil {
		outcome, settled, err := m.outcome(p.ctx, p.ticket)
		if p.ctx.Err() != nil || err == nil && outcome.Status != string(ticket.StatusHumanReview) {
			return
		}
		left := deadline.Sub(m.clock.Now())
		if err == nil && (outcome.ReviewRevision != "" || settled) || left <= 0 {
			if err != nil {
				m.log.Warn("reading the Final Outcome failed", "ticket", p.ticket, "err", err)
				outcome = web.BoardReviewOutcome{Title: p.title}
			}
			m.send(p, outcome)
			return
		}
		m.sleep(p.ctx, min(left, telegramOutcomePoll), p.wake)
	}
}

func (m *telegramReviews) send(p *telegramPending, outcome web.BoardReviewOutcome) {
	message := notify.TelegramReview{TicketID: p.ticket, Title: outcome.Title, Outcome: outcome.FinalSummary}
	text, truncated := message.Text()
	button := &telegramButton{
		id: rand.Text(), route: p.route, outcome: outcome.FinalSummary, revision: outcome.ReviewRevision,
		ticket: pluginwire.TelegramTicket{ID: p.ticket, Title: outcome.Title},
	}
	done := outcome.ReviewRevision != "" && !truncated
	if handler := p.route.review.Handler; handler != "" && strings.TrimSpace(outcome.FinalSummary) != "" {
		layout, generation, err := m.render(p.ctx, handler, pluginwire.TelegramRenderInput{
			Ticket: button.ticket, Outcome: outcome.FinalSummary, CanComplete: done,
		})
		if err != nil && p.ctx.Err() == nil {
			m.log.Warn("Telegram handler failed, sending the outcome without Done", "handler", handler, "ticket", p.ticket, "err", err)
		}
		message.Heading, button.generation = layout.Heading, generation
		text, truncated = message.Text()
		done = done && layout.Done && !truncated
	}
	data := ""
	if done {
		m.mu.Lock()
		if m.pending[p.telegramPendingKey] != p {
			m.mu.Unlock()
			return
		}
		m.addButtonLocked(button)
		m.mu.Unlock()
		data = telegramCallbackData + button.id
	}
	sent, err := m.deliver(p, text, data)
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err != nil:
		delete(m.buttons, button.id)
	case !done:
	case m.buttons[button.id] != button:
		// The review ended while Telegram accepted the message.
		m.removeKeyboardLocked(p.route.bot, sent)
	default:
		button.message = sent
	}
}

func (m *telegramReviews) addButtonLocked(b *telegramButton) {
	if len(m.buttons) >= maxTelegramButtons {
		var oldest *telegramButton
		for _, other := range m.buttons {
			if oldest == nil || other.expires.Before(oldest.expires) {
				oldest = other
			}
		}
		m.closeLocked(oldest)
	}
	b.expires = m.clock.Now().Add(telegramButtonTTL)
	m.buttons[b.id] = b
}

func (m *telegramReviews) render(ctx context.Context, handler string, input pluginwire.TelegramRenderInput) (pluginwire.TelegramRenderResult, string, error) {
	var none pluginwire.TelegramRenderResult
	handlers := m.handlers()
	if handlers == nil {
		return none, "", errTelegramHandlerMissing
	}
	generation, ok := handlers.LookupTelegramHandler(handler)
	if !ok {
		return none, "", errTelegramHandlerMissing
	}
	layout, err := handlers.RenderTelegramReview(ctx, handler, generation, input)
	if err != nil {
		return none, generation, err
	}
	return layout, generation, nil
}

var errTelegramHandlerMissing = errors.New("plugin unavailable")

func (m *telegramReviews) deliver(p *telegramPending, text, data string) (notify.TelegramMessage, error) {
	m.mu.Lock()
	attempts, backoff, timeout := m.attempts, m.backoff, m.timeout
	m.mu.Unlock()
	channel := p.route.name
	for attempt := 1; ; attempt++ {
		if err := context.Cause(p.ctx); err != nil {
			return notify.TelegramMessage{}, err
		}
		ctx, cancel := context.WithTimeout(p.ctx, timeout)
		sent, err := p.route.bot.SendReview(ctx, m.client, text, data)
		cancel()
		if err == nil {
			m.log.Info("review notification sent", "channel", channel, "ticket", p.ticket, "attempts", attempt, "done_button", data != "")
			m.result(channel, notify.ResultOK)
			return sent, nil
		}
		if p.ctx.Err() != nil {
			return sent, err
		}
		failure, _ := errors.AsType[*notify.TelegramError](err)
		if failure == nil || !failure.Retry || attempt >= attempts {
			m.log.Warn("review notification failed, dropping", "channel", channel, "ticket", p.ticket, "attempts", attempt, "err", err)
			m.result(channel, notify.ResultFailed)
			return sent, err
		}
		m.sleep(p.ctx, max(backoff, failure.RetryAfter), nil)
		backoff *= 2
	}
}

// sweep expires buttons and removes keyboards that no longer do anything.
func (m *telegramReviews) sweep(ctx context.Context) {
	for ctx.Err() == nil {
		m.mu.Lock()
		now := m.clock.Now()
		for _, b := range m.buttons {
			if !now.Before(b.expires) {
				m.closeLocked(b)
			}
		}
		removals := m.removals
		m.removals = nil
		m.mu.Unlock()
		for _, r := range removals {
			m.removeKeyboard(ctx, r)
		}
		if len(removals) == 0 {
			m.sleep(ctx, telegramSweep, m.removalsReady)
		}
	}
}

func (m *telegramReviews) removeKeyboard(ctx context.Context, r telegramRemoval) {
	for attempt := 1; ctx.Err() == nil; attempt++ {
		callCtx, cancel := context.WithTimeout(ctx, telegramCallTimeout)
		err := r.bot.RemoveKeyboard(callCtx, m.client, r.message)
		cancel()
		failure, _ := errors.AsType[*notify.TelegramError](err)
		if failure == nil {
			return
		}
		if !failure.Retry || attempt >= 3 {
			// Telegram also answers 400 when the keyboard is already gone.
			m.log.Debug("removing a review button failed", "channel", r.bot.ChannelName, "err", err)
			return
		}
		m.sleep(ctx, max(time.Second, min(failure.RetryAfter, telegramMaxRetryDelay)), nil)
	}
}

type telegramPoller struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// reconcile keeps one poller per bot. Telegram refuses a second getUpdates
// request, so it joins a stopped poller before starting its replacement.
func (m *telegramReviews) reconcile(ctx context.Context) {
	pollers := make(map[string]telegramPoller)
	stop := func(token string) {
		pollers[token].cancel()
		<-pollers[token].done
		delete(pollers, token)
	}
	defer func() {
		for token := range pollers {
			stop(token)
		}
	}()
	for ctx.Err() == nil {
		bots := make(map[string]*notify.Telegram)
		m.mu.Lock()
		for _, route := range m.routes {
			bots[route.bot.Token] = route.bot
		}
		m.mu.Unlock()
		for token := range pollers {
			if bots[token] == nil {
				stop(token)
			}
		}
		for token, bot := range bots {
			if _, ok := pollers[token]; ok {
				continue
			}
			pollCtx, cancel := context.WithCancel(ctx)
			p := telegramPoller{cancel: cancel, done: make(chan struct{})}
			pollers[token] = p
			go func() {
				defer close(p.done)
				m.poll(pollCtx, bot)
			}()
		}
		m.reportDropped()
		select {
		case <-ctx.Done():
		case <-m.routesChanged:
		}
	}
}

func (m *telegramReviews) channelsOf(token string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for name, route := range m.routes {
		if route.bot.Token == token {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (m *telegramReviews) poll(ctx context.Context, bot *notify.Telegram) {
	var offset int64
	var reported string
	delay := time.Second
	for ctx.Err() == nil {
		started := m.clock.Now()
		callCtx, cancel := context.WithTimeout(ctx, telegramLongPoll+telegramCallTimeout)
		updates, err := bot.Updates(callCtx, m.client, offset, telegramLongPoll)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failure, _ := errors.AsType[*notify.TelegramError](err)
			problem := telegramPollProblem(failure)
			if problem != reported {
				reported = problem
				m.log.Warn(problem, "channels", m.channelsOf(bot.Token), "err", err)
			}
			wait := delay
			if failure != nil {
				wait = max(delay, failure.RetryAfter)
			}
			m.sleep(ctx, wait, nil)
			delay = min(2*delay, telegramMaxRetryDelay)
			continue
		}
		if reported != "" {
			reported = ""
			m.log.Info("receiving Telegram button taps again", "channels", m.channelsOf(bot.Token))
		}
		delay = time.Second
		for _, update := range updates {
			if update.Callback != nil {
				m.tapped(ctx, bot, update.Callback)
			}
			if ctx.Err() != nil {
				return
			}
			offset = max(offset, update.ID+1)
		}
		// A Bot API server that ignores the long-poll timeout must not cause a busy loop.
		if len(updates) == 0 && m.clock.Now().Sub(started) < time.Second {
			m.sleep(ctx, time.Second, nil)
		}
	}
}

func telegramPollProblem(failure *notify.TelegramError) string {
	switch {
	case failure == nil || failure.Status != http.StatusConflict:
		return "Telegram button taps are unavailable, retrying"
	case strings.Contains(strings.ToLower(failure.Error()), "webhook"):
		return "Telegram button taps are unavailable: the bot has a webhook. Use a dedicated bot for this daemon or remove its webhook"
	default:
		return "Telegram button taps are unavailable: another program reads this bot's updates. Use a dedicated bot for this daemon"
	}
}

func (m *telegramReviews) tapped(ctx context.Context, bot *notify.Telegram, tap *notify.TelegramCallback) {
	tapCtx, cancelTap := context.WithTimeout(ctx, telegramTapTimeout)
	text := m.handleTap(tapCtx, bot, tap)
	cancelTap()
	answerCtx, cancel := context.WithTimeout(ctx, telegramCallTimeout)
	defer cancel()
	if err := bot.AnswerCallback(answerCtx, m.client, tap.ID, text); err != nil && ctx.Err() == nil {
		m.log.Debug("answering a Telegram tap failed", "channels", m.channelsOf(bot.Token), "err", err)
	}
}

const (
	telegramTapDenied   = "You cannot complete this review."
	telegramTapInactive = "This button is no longer active. Open Kontora to review the ticket."
	telegramTapBusy     = "Kontora is not ready for this tap. Try again."
	telegramTapChanged  = "This review changed. Open Kontora to read the current Final Outcome."
	telegramTapDeclined = "The review handler declined. The ticket did not change."
	telegramTapFailed   = "Kontora could not complete the review. Try again or open Kontora."
)

func (m *telegramReviews) handleTap(ctx context.Context, bot *notify.Telegram, tap *notify.TelegramCallback) string {
	user := strconv.FormatInt(tap.From.ID, 10)
	b, refusal := m.claimTap(bot, tap, user)
	if b == nil {
		return refusal
	}
	defer func() {
		m.mu.Lock()
		b.busy = false
		m.mu.Unlock()
	}()
	log := m.log.With("channel", b.route.name, "ticket", b.ticket.ID, "telegram_user", user)
	if handler := b.route.review.Handler; handler != "" {
		complete, err := m.click(ctx, handler, b, user)
		if err != nil && !m.handlerCurrent(handler, b.generation) {
			log.Info("Telegram handler reloaded after the message, review not completed", "handler", handler)
			m.closeButton(b)
			return telegramTapInactive
		}
		if err != nil {
			log.Warn("Telegram handler failed, review not completed", "handler", handler, "err", err)
			return telegramTapFailed
		}
		if !complete {
			log.Info("Telegram handler declined to complete the review", "handler", handler)
			return telegramTapDeclined
		}
	}
	err := m.complete(ctx, b.ticket.ID, b.revision, func() error { return m.authorize(b, user) })
	if errors.Is(err, errReviewHeld) {
		log.Info("review is held, not completed from Telegram", "err", err)
		return telegramTapBusy
	}
	stale := errors.Is(err, web.ErrInvalidState) || errors.Is(err, web.ErrTicketNotFound)
	if err != nil && !stale {
		log.Warn("completing the review from Telegram failed", "err", err)
		return telegramTapFailed
	}
	m.closeButton(b)
	if stale {
		log.Info("review not completed from Telegram", "err", err)
		return telegramTapChanged
	}
	log.Info("review completed from Telegram")
	return b.ticket.ID + " is done."
}

func (m *telegramReviews) closeButton(b *telegramButton) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.buttons[b.id] == b {
		m.closeLocked(b)
	}
}

// claimTap checks who tapped which message before any handler runs.
func (m *telegramReviews) claimTap(bot *notify.Telegram, tap *notify.TelegramCallback, user string) (*telegramButton, string) {
	id, ours := strings.CutPrefix(tap.Data, telegramCallbackData)
	if tap.From.IsBot || tap.Message == nil || !ours {
		return nil, telegramTapDenied
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.buttons[id]
	if b == nil {
		// A button from before a restart has no binding. Only a reviewer can remove it.
		for _, route := range m.routes {
			if route.bot.Token == bot.Token && route.bot.ChatID == strconv.FormatInt(tap.Message.Chat.ID, 10) &&
				slices.Contains(route.review.AllowedUserIDs, user) {
				m.removeKeyboardLocked(bot, *tap.Message)
				return nil, telegramTapInactive
			}
		}
		return nil, telegramTapDenied
	}
	switch {
	case b.route.bot.Token != bot.Token || !slices.Contains(b.route.review.AllowedUserIDs, user):
		return nil, telegramTapDenied
	case b.message.ID == 0 || b.busy:
		return nil, telegramTapBusy
	case b.message.Chat != tap.Message.Chat:
		return nil, telegramTapDenied
	case b.message != *tap.Message:
		// A send that Telegram accepted but Kontora retried leaves an unbound copy.
		m.removeKeyboardLocked(bot, *tap.Message)
		return nil, telegramTapInactive
	case !m.clock.Now().Before(b.expires):
		m.closeLocked(b)
		return nil, telegramTapInactive
	}
	b.busy = true
	return b, ""
}

func (m *telegramReviews) click(ctx context.Context, handler string, b *telegramButton, user string) (bool, error) {
	handlers := m.handlers()
	if handlers == nil {
		return false, errTelegramHandlerMissing
	}
	result, err := handlers.ClickTelegramReview(ctx, handler, b.generation, pluginwire.TelegramClickInput{
		Ticket: b.ticket, Outcome: b.outcome, UserID: user,
	})
	return err == nil && result.Complete, err
}

// handlerCurrent reports whether the generation that rendered a message is still
// loaded. A generation that was replaced or removed never returns.
func (m *telegramReviews) handlerCurrent(handler, generation string) bool {
	handlers := m.handlers()
	if handlers == nil {
		return false
	}
	current, ok := handlers.LookupTelegramHandler(handler)
	return ok && current == generation
}

// authorize runs inside the ticket mutation, after any handler. A departure or
// reload since the tap has already removed the button.
func (m *telegramReviews) authorize(b *telegramButton, user string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.buttons[b.id] != b || m.routes[b.route.name] != b.route || !m.clock.Now().Before(b.expires) ||
		!slices.Contains(b.route.review.AllowedUserIDs, user) {
		return web.ErrInvalidState
	}
	return nil
}
