package daemon

import (
	"cmp"
	"math/big"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/logfmt"
	"github.com/worksonmyai/kontora/internal/pricing"
	"github.com/worksonmyai/kontora/internal/stats"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

var _ web.TodayService = (*Daemon)(nil)

// Today shares Stats' tape cache, but has a distinct snapshot: it includes
// reservations, wait markers, schedules and the automation store. All project
// filters share the same short-lived snapshot, including the project catalog.
// This lock is never taken by the scheduler or by the assistant.
type todayCache struct {
	mu       sync.Mutex
	snapshot todaySnapshot
	results  map[string]web.TodayInfo
}

type todaySnapshot struct {
	cfg            *config.Config
	base           web.TodayInfo
	tickets        []todayTicket
	projects       map[string]struct{}
	definitions    []automation.Definition
	automationRuns []automation.Run
	projectByPath  map[string]string
}

type todayTicket struct {
	path, project                      string
	shipped                            bool
	unmerged                           bool
	running, queued                    bool
	question, review, blocked          bool
	liveStart, waitingSince, scheduled time.Time
	runs                               []stats.Run
	paths                              []string
}

func (d *Daemon) GetToday(project string) (web.TodayInfo, error) {
	result, err := d.todayData(project, time.Now())
	if err != nil {
		return web.TodayInfo{}, err
	}
	// Never cache the assistant portion with the data snapshot: a rewrite
	// must be visible even when the underlying figures haven't changed.
	result.BriefingEnabled, result.Briefing = d.todayBriefing(project, result.Start)
	return result, nil
}

func (d *Daemon) todayData(project string, now time.Time) (web.TodayInfo, error) {
	cache := &d.stats.today
	cache.mu.Lock()
	defer cache.mu.Unlock()

	cfg := d.config()
	// Use the configured names, as the picker and briefing rewrite do.
	if _, ok := cfg.Projects[project]; project != "" && !ok {
		return web.TodayInfo{}, web.ErrTodayProject
	}
	start, end := todayDayBounds(now)
	base := cache.snapshot.base
	if cache.snapshot.cfg != cfg || !base.Start.Equal(start) || !base.End.Equal(end) ||
		now.Before(base.UpdatedAt) || now.Sub(base.UpdatedAt) >= statsTTL {
		cache.snapshot = d.takeTodaySnapshot(cfg, start, end, now)
		cache.results = make(map[string]web.TodayInfo)
	}
	result, ok := cache.results[project]
	if !ok {
		result = cache.snapshot.aggregate(d.stats, project)
		if len(cache.results) < statsCacheMax {
			cache.results[project] = result
		}
	}
	// Don't give the caller a mutable reference into the cache.
	result.Hours = slices.Clone(result.Hours)
	result.Projects = slices.Clone(result.Projects)
	result.OldestWaiting = cloneTime(result.OldestWaiting)
	return result, nil
}

// todayDayBounds returns the first real instants of the local dates, not a
// rolling 24-hour range. Use civil dates in UTC for arithmetic, then find the
// first instant whose local clock has reached each date. time.Date in a local
// zone alone doesn't resolve repeated or missing midnights consistently.
func todayDayBounds(now time.Time) (start, end time.Time) {
	y, m, d := now.Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	loc := now.Location()
	return todayDayStart(midnight, loc), todayDayStart(midnight.AddDate(0, 0, 1), loc)
}

func todayDayStart(midnight time.Time, loc *time.Location) time.Time {
	// All IANA UTC offsets are smaller than one day. Within each zone
	// interval, local time is just the instant plus its offset.
	for at := midnight.Add(-24 * time.Hour).In(loc); ; {
		_, offset := at.Zone()
		candidate := midnight.Add(-time.Duration(offset) * time.Second).In(loc)
		if candidate.Before(at) {
			candidate = at
		}
		next := todayZoneEnd(at)
		if next.IsZero() || candidate.Before(next) {
			return candidate
		}
		at = next
	}
}

// Go's POSIX timezone rules may return a synthetic year end from ZoneBounds.
// On the last day of a leap year it can be at or before at, so advance to the
// actual UTC year boundary rather than getting stuck on that synthetic bound.
func todayZoneEnd(at time.Time) time.Time {
	_, end := at.ZoneBounds()
	if !end.IsZero() && !end.After(at) {
		return time.Date(at.UTC().Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC).In(at.Location())
	}
	return end
}

func todayHours(start, end time.Time) []web.TodayHour {
	hours := make([]web.TodayHour, 0, 24)
	for at := start; at.Before(end); {
		hours = append(hours, web.TodayHour{Start: at, Label: at.Format("15:04")})
		// Step to the next local hour boundary, or the zone transition for
		// partial hours (e.g. Lord Howe's 30-minute daylight saving switch).
		offset := time.Duration(at.Minute())*time.Minute + time.Duration(at.Second())*time.Second + time.Duration(at.Nanosecond())
		next := at.Add(time.Hour - offset)
		if change := todayZoneEnd(at); !change.IsZero() && change.Before(next) {
			_, before := at.Zone()
			if _, after := change.Zone(); before != after {
				next = change
			}
		}
		at = next
	}
	return hours
}

func (d *Daemon) takeTodaySnapshot(cfg *config.Config, start, end, now time.Time) todaySnapshot {
	s := todaySnapshot{
		cfg: cfg,
		base: web.TodayInfo{Start: start, End: end, UpdatedAt: now,
			Slots: cfg.MaxConcurrentAgents + cfg.MaxConcurrentEpicSupervisors, Hours: todayHours(start, end)},
		projects:      make(map[string]struct{}, len(cfg.Projects)),
		projectByPath: make(map[string]string),
	}
	s.tickets, s.base.Running, s.base.Queued = d.todayTickets(cfg, s.base)
	s.definitions, s.automationRuns, s.base.AutomationsAvailable = d.todayAutomations(start)

	// Resolve once per repo, outside the scheduler lock. Like Stats, use the
	// repo basename if it has no configured project name.
	for name := range cfg.Projects {
		s.projects[name] = struct{}{}
	}
	resolve := func(path string) string {
		if name, ok := s.projectByPath[path]; ok {
			return name
		}
		name, _, _ := cfg.ProjectFor(path)
		if name == "" && path != "" {
			name = filepath.Base(path)
		}
		if name != "" {
			s.projects[name] = struct{}{}
		}
		s.projectByPath[path] = name
		return name
	}
	for i := range s.tickets {
		s.tickets[i].project = resolve(s.tickets[i].path)
	}
	for _, row := range s.definitions {
		resolve(row.Path)
	}
	for _, run := range s.automationRuns {
		resolve(run.Spec.Path)
	}
	return s
}

func (d *Daemon) todayTickets(cfg *config.Config, day web.TodayInfo) ([]todayTicket, int, int) {
	logsDir := expandTilde(cfg.LogsDir)
	d.mu.Lock()
	defer d.mu.Unlock()

	queued := make(map[string]bool, len(d.queue))
	for _, item := range d.queue {
		queued[item.ticketID] = true
	}
	rows := make([]todayTicket, 0, len(d.tickets))
	// Archived primary tickets are still in d.tickets. Secondary catalogs do
	// not feed daemon statistics or expose authoritative local usage.
	for _, state := range d.tickets {
		t := state.ticket
		if t.IsPassiveEpic() {
			continue
		}
		_, running := d.running[t.ID]
		row := todayTicket{path: t.Path, running: running, queued: queued[t.ID], liveStart: d.liveRuns[t.ID].startedAt}
		if todayShipped(t) && todayObserved(day, todayTime(t.CompletedAt)) {
			row.shipped = true
			row.unmerged = d.ticketMergeState(t).state == "unmerged"
		}
		if wait, ok := d.waiting[t.ID]; ok && running && t.Kontora {
			row.question, row.waitingSince = true, wait.Since
		} else if t.Status == ticket.StatusHumanReview {
			// There is no durable time-of-entry field for human review.
			row.review = true
		} else if blocked := todayBlockedRun(t); !running && blocked != nil {
			row.blocked, row.waitingSince = true, todayTime(blocked.CompletedAt)
		}
		if t.Status == ticket.StatusOpen && t.Kontora && t.Kind != ticket.KindEpic &&
			!t.HasOwnershipMetadata() && !t.HasWorkflowWaitAuthority() && !running {
			row.scheduled, _ = t.Schedule()
		}
		row.runs, row.paths = statsHistory(cfg, logsDir, t, day.Start)
		rows = append(rows, row)
	}
	return rows, len(d.running), len(d.queue)
}

func todayShipped(t *ticket.Ticket) bool {
	return t.Status == ticket.StatusDone || t.Status == ticket.StatusArchived &&
		(t.ArchivedFrom == ticket.StatusDone || t.ArchivedFrom == "")
}

// Blocked is a current pause with an explicit blocked outcome, not any ticket
// with a dependency or any ticket that happened to be blocked earlier.
func todayBlockedRun(t *ticket.Ticket) *ticket.HistoryEntry {
	if h := currentPausedRun(t); h != nil && h.RunOutcome == ticket.RunOutcomeBlocked {
		return h
	}
	return nil
}

func currentPausedRun(t *ticket.Ticket) *ticket.HistoryEntry {
	if t.Status != ticket.StatusPaused {
		return nil
	}
	for i := len(t.History) - 1; i >= 0 && !t.IsImportedHistory(i); i-- {
		h := &t.History[i]
		if h.Kind != "" {
			continue
		}
		if t.Stage != "" && t.Stage != h.Stage ||
			t.StartedAt != nil && todayTime(h.StartedAt).Before(*t.StartedAt) && todayTime(h.CompletedAt).Before(*t.StartedAt) {
			return nil
		}
		if g := t.GraphState; g != nil && (h.WorkflowExecutionID != g.ExecutionID || h.NodeVisitID != g.VisitID) {
			return nil
		}
		return h
	}
	return nil
}

func (d *Daemon) todayAutomations(since time.Time) ([]automation.Definition, []automation.Run, bool) {
	d.automationMu.Lock()
	defer d.automationMu.Unlock()
	if d.automationAvailableLocked() != nil {
		return nil, nil, false
	}
	definitions, err := d.automationStore.List()
	if err != nil {
		return nil, nil, false
	}
	var runs []automation.Run
	for _, row := range definitions {
		history, err := d.automationStore.Runs(row.ID)
		if err != nil {
			return nil, nil, false
		}
		for _, run := range history {
			if run.Outcome != "skipped" && (!run.StartedAt.Before(since) || !run.CompletedAt.Before(since) ||
				!run.StartedAt.IsZero() && run.CompletedAt.IsZero()) {
				runs = append(runs, run)
			}
		}
	}
	return definitions, runs, true
}

func (s todaySnapshot) aggregate(cache *statsCache, project string) web.TodayInfo {
	result := s.base
	result.Hours = slices.Clone(result.Hours)
	result.Projects = make([]web.TodayProject, 0)
	projects := make(map[string]*web.TodayProject)
	selected := func(name string) bool { return project == "" || name == project }
	for name := range s.projects {
		if selected(name) {
			projects[name] = &web.TodayProject{Name: name}
		}
	}
	if project != "" {
		result.Running, result.Queued = 0, 0
	}
	var shipped, other, automations todaySpend
	for _, row := range s.tickets {
		if !selected(row.project) {
			continue
		}
		p := projects[row.project]
		if p == nil { // An unlabeled repo still contributes to the headline counts.
			p = &web.TodayProject{}
		}
		if row.running {
			p.Running++
			if project != "" {
				result.Running++
			}
		}
		if row.queued && project != "" {
			result.Queued++
		}
		spend := &other
		if row.shipped {
			result.Shipped++
			p.Shipped++
			spend = &shipped
			if row.unmerged {
				result.Unmerged++
			}
		}
		switch {
		case row.question:
			result.Questions++
		case row.review:
			result.Review++
		case row.blocked:
			result.Blocked++
		}
		if row.question || row.review || row.blocked {
			p.Waiting++
			if at := row.waitingSince; !at.IsZero() && !at.After(result.UpdatedAt) &&
				(result.OldestWaiting == nil || at.Before(*result.OldestWaiting)) {
				result.OldestWaiting = new(at)
			}
		}
		if result.UpdatedAt.Before(row.scheduled) && row.scheduled.Before(result.End) {
			result.ScheduledTickets++
			todayMarkScheduled(&result, row.scheduled)
		}
		todayTicketRuns(cache, &result, row, spend)
	}
	for _, p := range projects {
		result.Projects = append(result.Projects, *p)
	}
	slices.SortFunc(result.Projects, func(a, b web.TodayProject) int { return cmp.Compare(a.Name, b.Name) })

	s.aggregateAutomations(cache, &result, selected, &automations)
	result.Spend = web.TodaySpend{Shipped: shipped.result(), Other: other.result(), Automations: automations.result()}
	return result
}

func todayTicketRuns(cache *statsCache, result *web.TodayInfo, row todayTicket, spend *todaySpend) {
	for i, run := range row.runs {
		start, end := todayTime(run.StartedAt), todayTime(run.CompletedAt)
		todayAddTime(result, start, end, false)
		if run.Kind == "" && todayObserved(*result, end) && todayRunFailed(run.ExitCode, ticket.RunOutcome(run.RunOutcome)) {
			result.FailedRuns++
		}
		// Match Stats' spend and run attribution by start time. A run crossing
		// midnight still contributes its measured occupancy on both days.
		if !todayObserved(*result, start) {
			continue
		}
		if run.Kind == "" {
			result.StageRuns++
		}
		var metadata logfmt.TapeMetadata
		if path := row.paths[i]; path != "" {
			metadata, _ = cache.sidecarMetadata(path, !end.IsZero())
		}
		spend.add(metadata, run.Model, nil)
	}
	if !row.running || row.liveStart.IsZero() {
		return
	}
	if todayObserved(*result, row.liveStart) {
		// Live billable usage isn't exposed until the tape is materialized.
		spend.part.Unpriced++
	}
	// Only the unanswered question has a measured wait interval. A completed
	// run has wall time but no history of time spent on live questions.
	if at := row.waitingSince; row.question && !at.IsZero() && !at.After(result.UpdatedAt) {
		todayAddTime(result, row.liveStart, at, false)
		if at.Before(row.liveStart) {
			at = row.liveStart
		}
		todayAddTime(result, at, result.UpdatedAt, true)
	} else {
		todayAddTime(result, row.liveStart, result.UpdatedAt, false)
	}
}

func todayRunFailed(exit int, outcome ticket.RunOutcome) bool {
	return exit > 0 || outcome == ticket.RunOutcomeFailed || outcome == ticket.RunOutcomeProtocolError
}

func (s todaySnapshot) aggregateAutomations(cache *statsCache, result *web.TodayInfo, selected func(string) bool, spend *todaySpend) {
	var lastFailure time.Time
	for _, run := range s.automationRuns {
		if !selected(s.projectByPath[run.Spec.Path]) {
			continue
		}
		if run.Phase == "terminal" && run.Outcome == "failed" && todayObserved(*result, run.CompletedAt) {
			result.FailedAutomations++
			if run.CompletedAt.After(lastFailure) || run.CompletedAt.Equal(lastFailure) && run.AutomationID < result.FailedAutomationID {
				lastFailure, result.FailedAutomationID = run.CompletedAt, run.AutomationID
			}
		}
		end := run.CompletedAt
		if end.IsZero() && (run.Phase == "preparing" || run.Phase == "running" || run.Phase == "stopping" && run.WindowID != "") {
			end = result.UpdatedAt
		}
		todayAddTime(result, run.StartedAt, end, false)
		if !todayObserved(*result, run.StartedAt) {
			continue
		}
		result.AutomationRuns++
		path := filepath.Join(automationRunDir(s.cfg, run), "events.json")
		metadata, _ := cache.sidecarMetadata(path, run.Phase == "terminal")
		spend.add(metadata, run.Spec.Model, run.Cost)
	}
	for _, def := range s.definitions {
		if !def.Enabled || def.Next.IsZero() || !def.Next.Before(result.End) || !selected(s.projectByPath[def.Path]) {
			continue
		}
		schedule, err := automation.Compile(def.Schedule, def.Timezone)
		if err != nil || schedule == nil {
			continue
		}
		// The UI preview has only four entries. Walk the actual schedule
		// through local midnight, retaining the daemon's interval anchor.
		at := def.Next
		if !at.After(result.UpdatedAt) {
			if interval, err := time.ParseDuration(def.Schedule); err == nil && interval > 0 {
				at = result.UpdatedAt.Add(interval - result.UpdatedAt.Sub(at)%interval)
			} else {
				at = schedule.Next(result.UpdatedAt)
			}
		}
		for !at.IsZero() && at.Before(result.End) {
			result.ScheduledAutomations++
			todayMarkScheduled(result, at)
			at = schedule.Next(at)
		}
	}
}

func todayTime(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return *at
}

func todayObserved(day web.TodayInfo, at time.Time) bool {
	return !at.IsZero() && !at.Before(day.Start) && at.Before(day.End) && !at.After(day.UpdatedAt)
}

func todayMarkScheduled(day *web.TodayInfo, at time.Time) {
	for i := len(day.Hours) - 1; i >= 0; i-- {
		if !at.Before(day.Hours[i].Start) {
			day.Hours[i].Scheduled = true
			return
		}
	}
}

func todayAddTime(day *web.TodayInfo, start, end time.Time, waiting bool) {
	if start.IsZero() || end.IsZero() || !start.Before(day.UpdatedAt) || !day.Start.Before(end) {
		return
	}
	if end.After(day.UpdatedAt) {
		end = day.UpdatedAt
	}
	for i := range day.Hours {
		hour := &day.Hours[i]
		if !hour.Start.Before(end) {
			break
		}
		lo, hi := hour.Start, day.End
		if i+1 < len(day.Hours) {
			hi = day.Hours[i+1].Start
		}
		if lo.Before(start) {
			lo = start
		}
		if end.Before(hi) {
			hi = end
		}
		if hi.After(lo) {
			if waiting {
				hour.Waiting += hi.Sub(lo).Hours()
			} else {
				hour.Working += hi.Sub(lo).Hours()
			}
		}
	}
}

type todaySpend struct {
	part web.TodaySpendPart
	cost big.Rat
}

func (s *todaySpend) add(metadata logfmt.TapeMetadata, model string, recordedCost *string) {
	if u := metadata.Usage; u != nil {
		s.part.Tokens += int64(u.Input) + int64(u.Output) + int64(u.CacheCreate) + int64(u.CacheRead)
	}
	if recordedCost != nil && s.addCost(*recordedCost) {
		return
	}
	if metadata.Model != "" {
		model = metadata.Model
	}
	if _, amount, ok := calculateMetadataCost(model, metadata, pricing.Resolve); ok && s.addCost(amount.String()) {
		return
	}
	s.part.Unpriced++
}

func (s *todaySpend) addCost(decimal string) bool {
	amount, ok := new(big.Rat).SetString(decimal)
	if !ok || amount.Sign() < 0 {
		return false
	}
	s.cost.Add(&s.cost, amount)
	s.part.Priced++
	return true
}

func (s *todaySpend) result() web.TodaySpendPart {
	part := s.part
	// Round once per spend category rather than per run, so small but real
	// costs don't disappear before being summed.
	micros := new(big.Rat).Mul(&s.cost, big.NewRat(1_000_000, 1))
	part.MicroUSD, _ = strconv.ParseInt(micros.FloatString(0), 10, 64)
	return part
}
