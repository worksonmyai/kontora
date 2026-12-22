package daemon

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/notify"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

// Notifier is the seam the daemon sends ticket observations through. The real
// one is a *notify.Dispatcher; tests inject a recorder.
//
// Live reports whether any channel is active. An inactive notifier still
// receives observations to seed ticket statuses.
type Notifier interface {
	Live() bool
	Observe(obs notify.Observation)
	Waiting(id string, want, channels []string, f notify.Fields)
	Forget(id string)
}

// noopNotifier discards observations when a caller explicitly needs no notifier.
type noopNotifier struct{}

func (noopNotifier) Live() bool                                        { return false }
func (noopNotifier) Observe(notify.Observation)                        {}
func (noopNotifier) Waiting(string, []string, []string, notify.Fields) {}
func (noopNotifier) Forget(string)                                     {}

type liveNotifier struct {
	*notify.Dispatcher
	state *notificationState
}

type notificationState struct {
	mu       sync.Mutex
	channels map[string]builtNotifyChannel
}

type builtNotifyChannel struct {
	definition config.NotifyChannel
	channel    notify.Channel
}

// notifyTarget is where one ticket's notifications go and what they render
// from. Both the status path and the waiting path need all three.
type notifyTarget struct {
	want     []string
	channels []string
	fields   notify.Fields
}

func (d *Daemon) notifyTarget(t *ticket.Ticket) notifyTarget {
	cfg := d.config()
	repoPath := config.ExpandTilde(t.Path)
	project, _, _ := cfg.ProjectFor(repoPath)
	question := ""
	if t.Status == ticket.StatusPaused && t.GraphState != nil && t.GraphState.Wait != nil {
		w := t.GraphState.Wait
		question = fmt.Sprintf("Waiting: %s (%s), wait %s", w.Kind, w.Phase, w.ID)
		if w.Next != "" {
			question += " — " + w.Next
		}
		if ticket.IsPluginWaitKind(w.Kind) {
			if w.ProbeSummary != "" {
				question += "; summary: " + w.ProbeSummary
			}
			if nextPoll := w.PluginNextPoll(); !nextPoll.IsZero() {
				question += "; next poll: " + nextPoll.Format(time.RFC3339)
			}
			if !w.Deadline.IsZero() {
				question += "; deadline: " + w.Deadline.Format(time.RFC3339)
			}
			if w.ProbeError != "" {
				question += "; probe error: " + w.ProbeError
			}
		}
		if w.Disarmed {
			question += "; wait is disarmed: inspect diagnostics, then explicitly retry to rearm"
		} else if w.Kind == "human" {
			question += fmt.Sprintf("; release with kontora release %s --execution-id %s --wait-id %s --revision %d --request-id <unique-id> --reason <reason>", t.ID, t.GraphState.ExecutionID, w.ID, t.GraphState.Revision)
		} else if w.Kind == "deployment" {
			question += fmt.Sprintf("; report the actual deployed commit with kontora release --repo %s --environment %s --rev <full-commit> --event-id <unique-id>; required commit %s", shellQuote(w.Worktree), shellQuote(w.Environment), w.RequiredCommit)
		}
	}
	return notifyTarget{
		want:     t.Notify.Statuses,
		channels: cfg.NotifyChannelsFor(repoPath, t.NotifyChannels),
		fields: notify.Fields{
			Title:    t.Title(),
			Stage:    t.Stage,
			Branch:   t.Branch,
			RepoPath: repoPath,
			Project:  project,
			Question: question,
			// The exit write queues the notification with the run's summary,
			// even if it also saves final_summary. Waiting for the background
			// pass would lose notifications if too few runs qualify or a
			// stage_end hook pauses the ticket.
			Summary:   t.Summary,
			LastError: t.LastError,
		},
	}
}

func (d *Daemon) observe(t *ticket.Ticket, origin notify.Origin) {
	d.observeTicket(t, origin, ticketWrite{}, nil)
}

// observeTicket reports a ticket's state to lifecycle consumers. Track changes to
// in-flight reviews synchronously, before sending notifications or events.
// A ticket that names no notification status is still reported so the notifier
// remembers the status for the next transition.
func (d *Daemon) observeTicket(t *ticket.Ticket, origin notify.Origin, write ticketWrite, deltas []event.Event) {
	d.observePlannotatorTarget(t.ID, t)
	d.telegramReviews.observe(t.ID, t.Status)
	status := string(t.Status)
	e := ticketLifecycleEvent(d.config(), t, config.ExpandTilde(t.Path))
	// Keep legacy status diffing, but share the durable event ID and revision.
	if len(deltas) > 0 && (deltas[0].Kind == event.TicketCreated || deltas[0].Kind == event.StatusChanged) {
		e, deltas = deltas[0], deltas[1:]
	}
	e.To = status
	e.TriggerChain = write.triggerChain
	d.events.Observe(e, write.plugin)
	for _, delta := range deltas {
		d.events.Publish(delta)
	}
	if !d.notifier.Live() {
		d.notifier.Observe(notify.Observation{Origin: notify.OriginObserved, ID: t.ID, Status: status})
		return
	}
	target := d.notifyTarget(t)
	d.notifier.Observe(notify.Observation{
		AllChanges: d.config().Notifications.AllChanges,
		Origin:     origin,
		ID:         t.ID,
		Status:     status,
		Want:       target.want,
		Channels:   target.channels,
		Fields:     target.fields,
	})
}

// notifyWarning is one thing wrong with a ticket's notify fields.
type notifyWarning struct {
	msg  string
	args []any
}

// warnUnmatchedNotifyLocked reports a notify: entry no status can ever equal, a
// notify_channels: entry no channel answers to, and a ticket that asks for a
// notification but resolves to nowhere to send it. All three are silent at
// delivery time, which is the worst way to learn that a ticket has been quiet.
//
// It runs on every observation, not only at startup: a ticket written after the
// daemon started would otherwise run to completion, send nothing and log
// nothing until the next restart. What each ticket was last warned about is
// remembered, so re-reading an unchanged ticket says nothing twice. Caller
// holds d.mu.
func (d *Daemon) warnUnmatchedNotifyLocked(cfg *config.Config, t *ticket.Ticket) {
	if !d.notifier.Live() {
		return
	}
	warnings := unmatchedNotify(cfg, t)
	if len(warnings) == 0 {
		delete(d.notifyWarned, t.ID)
		return
	}
	key := fmt.Sprint(warnings)
	if d.notifyWarned[t.ID] == key {
		return
	}
	d.notifyWarned[t.ID] = key
	log := d.ticketLog(t.ID)
	for _, w := range warnings {
		log.Warn(w.msg, w.args...)
	}
}

func unmatchedNotify(cfg *config.Config, t *ticket.Ticket) []notifyWarning {
	if len(t.Notify.Statuses) == 0 && len(t.NotifyChannels) == 0 {
		return nil
	}
	var out []notifyWarning
	for _, s := range t.Notify.Statuses {
		if s != notify.StatusWaiting && !cfg.IsKnownStatus(s) {
			out = append(out, notifyWarning{"notify names a status nothing reaches", []any{"status", s}})
		}
	}
	silenced := slices.Contains(t.NotifyChannels, config.NoneSentinel)
	for _, name := range t.NotifyChannels {
		if name == config.NoneSentinel {
			continue
		}
		if _, ok := cfg.Notifications.Channels[name]; !ok {
			out = append(out, notifyWarning{"notify_channels names a channel that is not configured", []any{"channel", name}})
		}
	}
	// The likeliest way to configure this feature and hear nothing: a channel
	// exists, the ticket asks for a status, and neither notifications.default
	// nor the ticket's project routes it anywhere.
	if !silenced && len(t.Notify.Statuses) > 0 &&
		len(cfg.NotifyChannelsFor(config.ExpandTilde(t.Path), t.NotifyChannels)) == 0 {
		out = append(out, notifyWarning{
			"notify names statuses but the ticket resolves to no channel",
			[]any{"hint", "set notifications.default, the project's notify_channels, or the ticket's"},
		})
	}
	return out
}

// validateNotifyFields refuses the two notify mistakes a request can make that
// nothing downstream would ever report: a status no ticket reaches, and a
// channel name nothing answers to. unmatchedNotify warns about the same two on
// a ticket already on disk, because a file the daemon merely read is not its to
// reject; a request is, and answering 400 is the only chance the caller gets to
// hear about a typo before the ticket runs silently to the end.
//
// A nil list is a request that said nothing about the field. The third case
// unmatchedNotify warns about — statuses that resolve to no channel — stays a
// warning: it depends on config the caller may be about to write.
func validateNotifyFields(cfg *config.Config, statuses, channels []string) error {
	if err := cfg.ValidateNotifyFields(statuses, channels); err != nil {
		return fmt.Errorf("%w: %w", web.ErrInvalidNotify, err)
	}
	return nil
}

// forgetNotifyLocked drops everything remembered about a ticket that is gone.
// Both delete paths call it: the API removes the entry itself, so the watcher
// event that follows finds nothing left to match. Caller holds d.mu.
func (d *Daemon) forgetNotifyLocked(id string) {
	d.observePlannotatorTarget(id, nil)
	d.telegramReviews.observe(id, "")
	d.events.Forget(id)
	d.notifier.Forget(id)
	delete(d.notifyWarned, id)
	delete(d.waitAnnounced, id)
}

// initNotifications runs only during construction, before lock-free readers
// can access d.notifier.
func (d *Daemon) initNotifications() {
	if d.notifierPinned {
		return
	}
	d.notifier = liveNotifier{
		Dispatcher: notify.New(notify.Options{
			Log: d.log,
			OnResult: func(channel, result string) {
				d.metrics.Notification(context.Background(), channel, result)
			},
			Divert: d.telegramReviews.divert,
		}),
		state: &notificationState{channels: make(map[string]builtNotifyChannel)},
	}
}

func (d *Daemon) startNotifications(cfg *config.Config) func(context.Context) {
	if d.notifierPinned {
		return nil
	}
	d.applyNotifications(cfg, nil)
	return d.notifier.(liveNotifier).Run
}

// applyNotifications runs before publishing cfg. Failed secrets remove only
// their channel; unchanged definitions keep their resolved credentials.
func (d *Daemon) applyNotifications(cfg *config.Config, plugins map[string]registry.Spec) bool {
	r := d.pluginRuntime.Load()
	if d.notifierPinned {
		return r != nil && plugins != nil && r.Replace(plugins)
	}
	n := d.notifier.(liveNotifier)
	n.state.mu.Lock()
	defer n.state.mu.Unlock()

	var channels []notify.Channel
	pluginChannels := make(map[string]*pluginwire.Channel)
	next := make(map[string]builtNotifyChannel)
	reviews := make(map[string]*telegramRoute)
	enabled := cfg.Notifications.Enabled == nil || *cfg.Notifications.Enabled
	for _, name := range slices.Sorted(maps.Keys(cfg.Notifications.Channels)) {
		definition := cfg.Notifications.Channels[name]
		if definition.Type == config.NotifyWebhook {
			definition.Headers = normalizeWebhookHeaders(definition.Headers)
		}
		built, ok := n.state.channels[name]
		if !ok || !reflect.DeepEqual(built.definition, definition) {
			if !enabled {
				continue
			}
			definition.With = slices.Clone(definition.With)
			if definition.Type != config.NotifyWebhook {
				definition.Headers = maps.Clone(definition.Headers)
			}
			ch, err := buildNotifyChannel(name, definition, d.plugins())
			if telegram, ok := ch.(*notify.Telegram); ok {
				telegram.BaseURL = d.telegramAPI
			}
			built = builtNotifyChannel{definition: definition, channel: ch}
			if err != nil {
				d.log.Warn("notification channel dropped", "channel", name, "err", err)
			} else {
				d.log.Info("notification channel ready", "channel", name, "type", definition.Type,
					"secret_source", definition.SecretSource())
			}
		}
		next[name] = built
		if !enabled || built.channel == nil {
			continue
		}
		channels = append(channels, built.channel)
		if ch, ok := built.channel.(pluginChannel); ok {
			pluginChannels[name] = ch.channel
		}
		if telegram, ok := built.channel.(*notify.Telegram); ok && definition.Review != nil {
			reviews[name] = &telegramRoute{name: name, bot: telegram, review: *definition.Review}
		}
	}
	var attempts int
	if a := cfg.Notifications.Attempts; a != nil {
		attempts = *a
	}
	publish := func(routes map[string]*registry.NotificationRoute) {
		for i, ch := range channels {
			if plugin, ok := ch.(pluginChannel); ok {
				plugin.route = routes[plugin.Name()]
				plugin.history = d.pluginHistory
				channels[i] = plugin
			}
		}
		opts := notify.Options{
			Channels: channels,
			Attempts: attempts,
			Backoff:  cfg.Notifications.Backoff.Duration,
			Timeout:  cfg.Notifications.Timeout.Duration,
		}
		n.Apply(opts)
		d.telegramReviews.setRoutes(reviews, opts)
		n.state.channels = next
	}
	if r != nil {
		return r.ReplaceWithNotifications(plugins, pluginChannels, publish)
	}
	publish(nil)
	return false
}

func normalizeWebhookHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string, len(headers))
	// Keep the same overwrite order as the HTTP request builder.
	for _, key := range slices.Sorted(maps.Keys(headers)) {
		out[http.CanonicalHeaderKey(key)] = headers[key]
	}
	return out
}

func buildNotifyChannel(name string, c config.NotifyChannel, plugins registry.Caller) (notify.Channel, error) {
	secret, err := c.ResolveSecret()
	if err != nil {
		return nil, err
	}
	if config.IsPluginType(c.Type) {
		return pluginChannel{
			channel: &pluginwire.Channel{Name: name, Type: c.Type, Settings: c.With, Secret: secret},
			plugins: plugins,
		}, nil
	}
	switch c.Type {
	case config.NotifyTelegram:
		return &notify.Telegram{ChannelName: name, Token: secret, ChatID: c.ChatID}, nil
	case config.NotifyMattermost:
		return &notify.Mattermost{ChannelName: name, URL: secret, Channel: c.Channel}, nil
	case config.NotifyWebhook:
		return &notify.Webhook{
			ChannelName: name,
			URL:         c.URL,
			Method:      strings.ToUpper(cmp.Or(c.Method, http.MethodPost)),
			Headers:     maps.Clone(c.Headers),
			Token:       secret,
		}, nil
	default:
		return nil, fmt.Errorf("unknown type %q", c.Type)
	}
}
