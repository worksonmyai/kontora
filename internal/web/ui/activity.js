import { activityCommandParts, activityNoteParts, activityProgramName, shortActivityCommand, splitActivityChain } from './activity_command.js';
import { formatRunSeconds, runSeconds } from './format.js';
import { statsCompact } from './stats.js';
import { resourceOwner } from './board.js';
import { stableTapeCount, toolResultRecorded } from './tape.js';
import { workflowExecutable } from './workflow_graph.js';

const confirmedRead = event => event?.kind === 'tool' && event.tool?.toLowerCase() === 'read' && event.result_state === 'ok';

// In the ungrouped renderer benchmark, 5,000 events mounted 60,000 elements
// in 660 ms and tore down in 135 ms on the main thread. A 200-event window
// took 27 ms to mount and 9 ms to tear down. Readers start at the newest event.
export const TAPE_WINDOW_SIZE = 200;

// Group writes from the same burst. Poll even if the event stream misses a write.
const ACTIVITY_UPDATE_MS = 100;
const ACTIVITY_POLL_MS = 2000;

function activityPageData(data) {
  for (const index of data.deferred_results || []) {
    data.tape.events[index - (data.offset || 0)].resultDeferred = true;
  }
  return data;
}

// The activity tab: the transcript tape, its poller, and the stage ribbon.
export function kontoraActivity() {
  const runsByHistory = new WeakMap();
  let readingSeq = null;
  let suspendedOutput = null;
  let updatePending = false;
  return {
    _activityExplicit: false,
    activityEarlierLoading: false,
    activityEarlierError: false,

    // The newest run the transcript can show from history. Every history entry
    // describes a finished run, so the last one is the most recently completed
    // stage.
    latestCompletedRun() {
      var runs = this.historyArtifactRuns().filter(row => !row.imported);
      if (!runs.length) return null;
      var last = runs[runs.length - 1];
      return { stage: last.stage, run: last.run };
    },

    // The run in flight, or null when nothing is running. The run number counts
    // that stage's history rows, as the daemon does: a history row is written
    // when a run ends, so the running one is the next index.
    runningRun() {
      var t = this.outputSubject();
      if (!this.executionActive(t) || !t.stage || t._graphDetailPending) return null;
      if (t.graph_definition && !(t.graph_definition.nodes || []).some(n => n.id === t.stage && workflowExecutable(n.type))) return null;
      var run = 0;
      (t.history || []).forEach(function (h) { if (h.stage === t.stage) run++; });
      return { stage: t.stage, run: run };
    },

    // The run the activity tab shows: the one in flight, else the last finished.
    activityTarget() {
      return this.runningRun() || this.latestCompletedRun();
    },

    activityTicketKey() {
      const ticket = this.outputSubject();
      if (!ticket || ticket.kind === 'automation' || this._appDestroyed || this.needsAuth || this.serverOffline(ticket)) return null;
      return this.ticketKey(ticket);
    },

    _resetActivity({ keepRun = false } = {}) {
      this._invalidateStageLogs();
      this._invalidateRawLog();
      this._activityLoadSeq++;
      this._stopActivityPoll();
      this._activityETag = null;
      this.activity = null;
      if (!keepRun) {
        suspendedOutput = null;
        this._activityExplicit = false;
        this.activityStage = null;
        this.activityRun = 0;
      }
      this.activityLoading = false;
      this.activityError = null;
      this.expandedTools = {};
      this.tapeWindow = TAPE_WINDOW_SIZE;
    },

    _stopActivityPoll() {
      updatePending = false;
      if (this._activityPoll !== null) clearTimeout(this._activityPoll);
      this._activityPoll = null;
      this.activityEarlierLoading = false;
      this.activityEarlierError = false;
      this._activityFailures = 0;
    },

    // Load one run's transcript, replacing everything the pane holds.
    async fetchActivity(stage, run) {
      if (!this.activityTicketKey() || this.importedRun(stage, run)) return;
      this._invalidateStageLogs();
      this._invalidateRawLog();
      this._stopActivityPoll();
      this._activityETag = null;
      this.activityStage = stage || '';
      this.activityRun = run || 0;
      this.activityLoading = true;
      this.activityError = null;
      this.activity = null;
      this.expandedTools = {};
      this.tapeWindow = TAPE_WINDOW_SIZE;
      await this._loadActivity(stage, run, { merge: false });
    },

    _activityURL(key, stage, run) {
      return this.ticketURL(key, '/activity')
        + '?stage=' + encodeURIComponent(stage || '') + '&run=' + (run || 0) + '&log_tail_bytes=262144';
    },

    async _loadActivity(stage, run, { merge = false } = {}) {
      const key = this.activityTicketKey();
      if (!key || this.importedRun(stage, run)) return;
      var seq = ++this._activityLoadSeq;
      readingSeq = seq;
      updatePending = false;
      this.activityEarlierLoading = false;
      const current = () => this._activityCurrent(key, stage, run, seq);
      var url = this._activityURL(key, stage, run) + '&results=defer';
      var headers = {};
      const running = this._activityIsRunning(stage, run);
      const retryLive = running || !!this.activity?.live;
      const poll = merge && running;
      if (poll) {
        url += '&after=' + ((this.activity?.offset || 0) + stableTapeCount(this.tapeEvents()));
      } else {
        // Completed runs ignore after. Revalidate only the pages already loaded.
        url += '&limit=' + Math.max(this.tapeWindow, this.tapeEvents().length);
      }
      if (merge && this._activityETag) headers['If-None-Match'] = this._activityETag;
      var data = null;
      var res = null;
      try {
        res = await fetch(url, { headers: headers });
        // A ribbon click or a ticket switch while this was in flight makes the
        // answer describe a run nobody is looking at.
        if (!current()) return;
        if (res.status === 304) {
          this._activityFailures = 0;
          this.activityError = null;
          this._armActivityPoll(stage, run, retryLive);
          return;
        }
        if (!res.ok) {
          var err = await res.json().catch(function () { return {}; });
          if (!current()) return;
          this._activityFailed(merge, err.error || 'Failed to load activity');
          this._armActivityPoll(stage, run, retryLive);
          return;
        }
        data = activityPageData(await res.json());
      } catch (e) {
        if (!current()) return;
        this._activityFailed(merge, 'Failed to load activity');
        this._armActivityPoll(stage, run, retryLive);
        return;
      } finally {
        if (readingSeq === seq) readingSeq = null;
        if (current()) this.activityLoading = false;
      }
      if (!current()) return;

      this._activityFailures = 0;
      this.activityError = null;
      this._activityETag = res.headers.get('ETag');
      if (merge) {
        this._mergeActivity(data, !poll);
      } else {
        this.activity = data;
        this.activityError = null;
      }
      this._armActivityPoll(stage, run, !!data.live || this._activityIsRunning(stage, run));
    },

    // Whether a response still describes what the pane is showing. seq drops an
    // answer a later load has already superseded: the run ending starts a read
    // of the finished transcript while a poll is still in flight, and merging
    // that poll's partial tape afterwards would cut the transcript back down.
    _activityCurrent(key, stage, run, seq) {
      return seq === this._activityLoadSeq
        && this.activityTicketKey() === key
        && this.activityStage === (stage || '') && this.activityRun === (run || 0);
    },

    // A poll that fails keeps the transcript on screen: a single dropped request
    // must not replace a good tape with an error. Three in a row is a daemon the
    // reader needs to know about.
    _activityFailed(merge, message) {
      if (!merge) {
        this.activityError = message;
        return;
      }
      this._activityFailures++;
      if (this._activityFailures >= 3) this.activityError = message;
    },

    // Splice the new suffix onto the events already held. The server sends its
    // own cursor, which can walk back over tool rows whose results arrived late.
    _mergeActivity(data, replace = false) {
      // A run with no structured record tails the plaintext log, which carries
      // no cursor: the payload is whole every time.
      if (!data.tape) {
        if (!this.activity?.tape && this.activity?.content === data.content &&
            this.activity?.content_start === data.content_start && this.activity?.content_size === data.content_size &&
            this.activity?.content_truncated === data.content_truncated && this.activity?.live === data.live &&
            this.activity?.stale === data.stale) return;
        this.activity = data;
        return;
      }
      var existing = this.tapeEvents();
      var offset = data.offset || 0;
      const base = this.activity?.offset || 0;
      const keep = !replace && offset > 0 && offset >= base;
      const events = keep ? existing.slice(0, offset - base).concat(data.tape.events || []) : data.tape.events || [];
      const added = offset + (data.tape.events?.length || 0) - base - existing.length;
      if (keep) {
        data = { ...data, offset: base, step_start: this.activity.step_start, prior_reads: this.activity.prior_reads };
      }
      const position = this._activityPosition();
      // A new object rather than a field write: the autoscroll effect watches
      // the activity property itself.
      this.activity = Object.assign({}, data, { tape: Object.assign({}, data.tape, { events: events }) });
      // With follow off, grow the window so its first event stays the same.
      // With follow on, keep the window size and pin the view to the newest event.
      if (!this.logFollow && added > 0) this.tapeWindow += added;
      this._restoreActivityPosition(position, !this.logFollow);
    },

    _activityPaneOpen() {
      return !this._appDestroyed && !this.needsAuth && this.currentView === 'board' && this.outputTab() === 'activity';
    },

    activityUpdated(key) {
      if (updatePending || !key || !this._activityPaneOpen() || globalThis.document?.hidden) return;
      if (this.activityTicketKey() !== key) return;
      const stage = this.activityStage, run = this.activityRun;
      if (!this._activityIsRunning(stage, run)) return;
      // Even a 304 can predate the write. Let the current read finish before
      // asking for the suffix with its latest cursor and validator.
      updatePending = true;
      if (readingSeq !== this._activityLoadSeq && !this.activityEarlierLoading) this._armActivityPoll(stage, run, true);
    },

    _armActivityPoll(stage, run, live) {
      if (this._activityPoll !== null) {
        clearTimeout(this._activityPoll);
        this._activityPoll = null;
      }
      const key = this.activityTicketKey(), seq = this._activityLoadSeq;
      if (!live || !key || !this._activityPaneOpen()) return;
      const delay = updatePending ? ACTIVITY_UPDATE_MS : ACTIVITY_POLL_MS;
      const timer = setTimeout(() => {
        if (this._activityPoll !== timer) return;
        this._activityPoll = null;
        if (!this._activityCurrent(key, stage, run, seq) || !this._activityPaneOpen()) return;
        if (readingSeq === seq || this.activityEarlierLoading) return;
        if (globalThis.document?.hidden) {
          updatePending = false;
          this._armActivityPoll(stage, run, true);
          return;
        }
        this._loadActivity(stage, run, { merge: !!this.activity });
      }, delay);
      this._activityPoll = timer;
    },

    _activityIsRunning(stage, run) {
      var current = this.runningRun();
      return !!current && current.stage === stage && current.run === (run || 0);
    },

    // Artifact indexes count occurrences, not the stored attempt/graph visit.
    // Keep the original history index for cost lookup and never rewrite history.
    historyArtifactRuns(ticket = this.outputSubject()) {
      const history = ticket?.history;
      if (!history?.length) return [];
      // Ticket refreshes replace the history array. A different array can have
      // the same number of runs but different stage indexes or imported rows.
      const cached = runsByHistory.get(history);
      if (cached?.length === history.length) return cached;
      const counts = Object.create(null);
      const rows = history.map((h, historyIndex) => {
        var run = counts[h.stage] || 0;
        counts[h.stage] = run + 1;
        return { stage: h.stage, run, key: h.stage + '#' + run,
          historyIndex, history: h, imported: !!h.imported,
          label: (h.node_visit_id ? this.historyLabel(h) : h.stage + ' · attempt ' + (run + 1)) + (h.imported ? ' · imported' : '') };
      });
      runsByHistory.set(history, Object.freeze(rows));
      return rows;
    },

    historyArtifactRun(historyIndex, ticket = this.outputSubject()) {
      return this.historyArtifactRuns(ticket)[historyIndex]?.run ?? null;
    },

    activityHistoryRecord() {
      return this.historyArtifactRuns().find(r => r.stage === this.activityStage && r.run === this.activityRun)?.history || null;
    },

    outputRuns() {
      var t = this.outputSubject();
      if (!t) return [];
      var runs = this.historyArtifactRuns(t).slice();
      var live = this.runningRun();
      if (live) runs.push({ ...live, key: live.stage + '#' + live.run,
        label: t.graph_execution ? live.stage + ' · visit ' + t.graph_execution.visit + ' · attempt ' + ((t.graph_execution.attempt || 0) + 1) + ' · live' : live.stage + ' · attempt ' + (live.run + 1) + ' · live' });
      return runs.reverse();
    },

    activityRunLabel() {
      const t = this.outputSubject();
      if (!t?.graph_execution && !t?.graph_definition) return 'attempt ' + (this.activityRun + 1);
      const h = this.activityHistoryEntry();
      if (h?.node_visit_id) return this.historyLabel(h);
      const live = this.runningRun();
      if (t.graph_execution && live?.stage === this.activityStage && live.run === this.activityRun) return 'visit ' + t.graph_execution.visit_id + ' · attempt ' + ((t.graph_execution.attempt || 0) + 1);
      return 'artifact run ' + (this.activityRun + 1);
    },

    outputRunKey() {
      var run = this.outputTab() === 'session' ? this.runningRun() : null;
      if (run) return run.stage + '#' + run.run;
      return this.activityStage === null ? '' : this.activityStage + '#' + this.activityRun;
    },

    selectOutputRun(key) {
      var run = this.outputRuns().find(r => r.key === key);
      if (run) this.openActivity(run.stage, run.run);
    },

    importedRun(stage, run) {
      return this.historyArtifactRuns().some(r => r.imported && r.stage === stage && r.run === (run || 0));
    },

    // Show the transcript for one run and bring the activity tab forward.
    openActivity(stage, run) {
      if (!this.activityTicketKey()) return;
      this._resetActivity();
      this._activityExplicit = true;
      // Set the target before changing panes so tab handlers cannot load the
      // automatic target as well. Imported rows expose metadata, never files.
      this.activityStage = stage || '';
      this.activityRun = run || 0;
      if (this.selectedEpic) {
        this.epicSwitchTab('activity', false);
        if (!this.importedRun(stage, run)) this.fetchActivity(stage, run);
      } else if (this.isMobile) {
        // The shared mobile handler owns editor/input/terminal cleanup and
        // performs the one read of the explicit target set above.
        this.mobileSwitchTab('activity');
      } else {
        this.switchTab('activity');
      }
    },

    resumeSuspendedOutput() {
      if (suspendedOutput?.previous && this.activityTicketKey() === suspendedOutput.key) {
        this.reconcileOutput(suspendedOutput.previous);
      }
    },

    reconcileOutput(previous, { openTerminal = true } = {}) {
      // Automations can keep a board ticket selected while they own the terminal.
      if (this.currentView === 'automations') return;
      const t = this.outputSubject();
      if (this.serverOffline(t)) {
        if (!this.sameTicket(t, previous)) return;
        suspendedOutput = { key: this.ticketKey(t), previous: null };
        this.closeTerminal();
        this.terminalRW = false;
        this._resetActivity({ keepRun: true });
        this.logViewContent = null;
        this.resetChanges();
        return;
      }
      if (!t && previous) {
        this.closeTerminal();
        this._resetActivity();
        if (this.selectedEpic && ['session', 'activity'].includes(this.epicTab)) this.epicSwitchTab('children');
        return;
      }
      if (!this.sameTicket(t, previous)) return;
      if (suspendedOutput && suspendedOutput.key === this.ticketKey(t)) {
        // Keep the state before the first refresh. If the run finishes while hidden,
        // the Session tab still needs to switch to Activity when the board returns.
        suspendedOutput.previous ??= previous;
        if (this.currentView !== 'board' || globalThis.document?.hidden || this._appDestroyed || this.needsAuth) return;
        previous = suspendedOutput.previous;
        suspendedOutput = null;
        // The router may already have restarted the read on return to the board.
        if (this._activityPaneOpen()) {
          const target = this._activityExplicit ? { stage: this.activityStage, run: this.activityRun } : this.activityTarget();
          const empty = !this.activity && !this.activityLoading;
          if (target && (empty || target.stage !== this.activityStage || target.run !== this.activityRun)) {
            this.fetchActivity(target.stage, target.run);
          }
          return;
        }
        if (this.outputTab() === 'logs' && this.logViewContent === null && !this.logViewLoading) {
          this.fetchStageLogs(this.ticketKey(t), this.logViewStage);
        }
        if (this.terminalWanted()) openTerminal = true;
      }
      if (this.executionActive(t) && !this.hasLiveTerminal(previous)) void this.preloadTerminal?.(t);
      if (!this.executionActive(t)) {
        this.closeTerminal();
        this.terminalRW = false;
        this._stopActivityPoll();
        var completed = this.latestCompletedRun();
        if (this.outputTab() === 'session' && this.executionActive(previous) && completed) {
          this.activity = null;
          this._activityExplicit = false;
          this.activityStage = completed.stage;
          this.activityRun = completed.run;
          if (this.selectedEpic) this.epicSwitchTab('activity');
          else if (!this.isMobile) this.switchTab('activity');
          else this.mobileSwitchTab('activity');
        } else if (this.outputTab() === 'session' && this.executionActive(previous)) {
          if (this.selectedEpic) this.epicSwitchTab('children');
          else if (this.isMobile) this.mobileSwitchTab('ticket');
          else this.switchTab('ticket');
        } else if (this.outputTab() === 'activity') {
          if (!this._activityExplicit && completed &&
              (completed.stage !== this.activityStage || completed.run !== this.activityRun)) {
            this.fetchActivity(completed.stage, completed.run);
          } else if (this.activityStage !== null) {
            this._loadActivity(this.activityStage, this.activityRun, { merge: !!this.activity });
          }
        }
      } else if (!this.selectedEpic && this.outputTab() === 'session' && !this.hasLiveTerminal(t)) {
        if (this.isMobile) this.mobileSwitchTab('terminal');
        else this.switchTab('session');
      } else if (openTerminal && this.outputTab() === 'session' && !this.terminalOpen) {
        this.openTerminal();
      } else if (this.outputTab() === 'activity' && !this._activityExplicit && !t._graphDetailPending) {
        // History arrives before final status. Stay on the displayed execution
        // until a new start or stage, rather than inventing the next attempt.
        if (!previous._graphDetailPending && this.executionActive(previous) && previous.stage === t.stage &&
            previous.started_at === t.started_at && previous.history !== undefined && this.activityStage !== null) return;
        var run = this.activityTarget();
        if (run && (run.stage !== this.activityStage || run.run !== this.activityRun)) {
          this.fetchActivity(run.stage, run.run);
        }
      }
    },

    outputReady(key) {
      if (!key || this.activityTicketKey() !== key) return;
      if (this.terminalWanted()) this.reconnectTerminal();
      else if (this.outputTab() === 'activity') {
        var run = this.activityStage === null ? this.activityTarget() : { stage: this.activityStage, run: this.activityRun };
        if (run && this._activityIsRunning(run.stage, run.run)) this.fetchActivity(run.stage, run.run);
      }
    },

    // Whether this run's session file left the dimension unfilled. The view
    // hides the affordance rather than showing a zero or the wrong colour.
    tapePartial(dim) {
      var p = this.activity && this.activity.tape && this.activity.tape.partial;
      return !!p && p.indexOf(dim) >= 0;
    },

    tapeEvents() {
      // Polls replace the array. Tracking every field in the stable prefix
      // makes a one-event update depend on thousands of Alpine proxies.
      const events = this.activity?.tape?.events || [];
      return globalThis.Alpine?.raw ? Alpine.raw(events) : events;
    },

    activityRows() {
      const events = this.tapeEvents();
      const base = this.activity?.offset || 0;
      const start = this.hiddenTapeEventCount() - base;
      const live = !!this.activity?.live;
      const stable = live ? stableTapeCount(events) : events.length;
      const rows = [];
      const addEvent = (idx, groupKey) => rows.push({
        ev: events[idx], idx: base + idx, end: base + idx, key: this.toolKey(events[idx], base + idx), groupKey,
      });
      // Key each group by the streak's first read, even outside the window,
      // so loading earlier events preserves disclosure state.
      let i = start;
      if (confirmedRead(events[i])) {
        while (i > 0 && confirmedRead(events[i - 1])) i--;
      }
      while (i < events.length) {
        if (!confirmedRead(events[i])) {
          addEvent(i++);
          continue;
        }
        let end = i + 1;
        while (end < events.length && confirmedRead(events[end])) end++;
        const visibleStart = Math.max(i, start);
        // On a live tape, group only if the event immediately after the streak
        // is inside the stable prefix.
        const prior = i === 0 ? this.activity.prior_reads || 0 : 0;
        if (end - i + prior >= 3 && (!live || end < stable)) {
          const key = 'group:' + (base + i - prior);
          let expanded = this.expandedTools[key];
          if (expanded === undefined) {
            expanded = false;
            for (let j = i; j < end && !expanded; j++) expanded = this.toolExpanded(events[j], base + j);
          }
          rows.push({ key, idx: base + i - prior, end: base + end - 1, count: end - i + prior, earlier: visibleStart - i + prior, expanded });
          if (expanded) for (let j = visibleStart; j < end; j++) addEvent(j, key);
        } else {
          for (let j = visibleStart; j < end; j++) addEvent(j);
        }
        i = end;
      }
      return rows;
    },

    activitySteps() {
      const events = this.tapeEvents();
      const start = this.hiddenTapeEventCount();
      const base = this.activity?.offset || 0;
      const firstModel = base ? -1 : events.findIndex(ev => ev.kind === 'model');
      const hiddenModel = events[firstModel]?.model === this.activity?.tape?.model ? firstModel : -1;
      const lastTool = this.activity?.live ? base + events.findLastIndex(ev => ev.kind === 'tool') : -1;
      const entries = [];
      let step;
      let previous;
      for (const row of this.activityRows()) {
        const ev = row.ev;
        if (ev?.kind === 'model') {
          if (row.idx !== hiddenModel) {
            entries.push({ ...row, model: true });
            step = null;
          }
          continue;
        }
        if (ev?.kind === 'text' || !step) {
          const idx = Math.max(row.idx, start);
          const first = entries.length === 0 ? this._activityStepStart(events, idx - base, hiddenModel) : idx - base;
          const keyIndex = first === 0 && events[0].kind === 'tool' ? (this.activity.step_start ?? 0) : base + first;
          step = { key: 'step:' + keyIndex, keyIndex, idx, end: idx, ev: events[idx - base],
            note: ev?.kind === 'text', tools: [], count: 0, programs: [], failed: 0 };
          if (previous && !this.tapePartial('time') && step.ev.time && previous.ev.time) {
            const elapsed = (Date.parse(step.ev.time) - Date.parse(previous.ev.time)) / 1000;
            if (Number.isFinite(elapsed) && elapsed >= 0) previous.duration = this.formatSeconds(Math.floor(elapsed));
          }
          if (previous) previous.hasNext = true;
          previous = step;
          entries.push(step);
        }
        step.end = row.end;
        if (ev?.kind === 'text') continue;
        step.tools.push(row.count ? row : { ...row, running: row.idx === lastTool && !this.toolFailed(ev) && !toolResultRecorded(ev) });
        if (row.groupKey) continue;
        const tool = row.count ? events[Math.max(row.idx, start) - base] : ev;
        step.count += row.count ? row.count - row.earlier : 1;
        if (this.toolFailed(tool)) step.failed++;
        const program = activityProgramName(tool, this.activityToolInput(tool));
        if (program && !step.programs.includes(program)) step.programs.push(program);
      }
      if (previous) previous.live = !!this.activity?.live;
      return entries;
    },

    activityProgramList(programs) {
      return programs.slice(0, 4).join(', ') + (programs.length > 4 ? ' +' + (programs.length - 4) : '');
    },

    activityStepExpanded(step) {
      return this.expandedTools[step.key] ?? !!(step.live || step.failed);
    },

    toggleActivitySteps(steps) {
      const expand = !steps.every(step => this.activityStepExpanded(step));
      for (const step of steps) this.expandedTools[step.key] = expand;
    },

    _activityStepStart(events, start, hiddenModel) {
      // A clipped step keeps the same disclosure key when the reader loads its earlier events.
      let first = start;
      for (let i = start; i > 0 && events[i].kind !== 'text'; i--) {
        if (events[i - 1].kind === 'model') {
          if (i - 1 !== hiddenModel) break;
        } else {
          first = i - 1;
        }
      }
      return first;
    },

    hiddenTapeEventCount() {
      return (this.activity?.offset || 0) + Math.max(0, this.tapeEvents().length - this.tapeWindow);
    },

    async loadEarlierTapeEvents() {
      if (this.activityEarlierLoading) return;
      const before = this.activity?.offset || 0;
      const size = this.tapeWindow + TAPE_WINDOW_SIZE;
      const events = this.tapeEvents();
      if (!before || events.length >= size) {
        const position = this._activityPosition();
        this.tapeWindow = Math.min(events.length, size);
        this._restoreActivityPosition(position, true);
        return;
      }
      // A page and a poll must not splice different versions of the same run.
      const key = this.activityTicketKey();
      if (!key) return;
      const stage = this.activityStage, run = this.activityRun;
      const seq = ++this._activityLoadSeq;
      const current = () => this._activityCurrent(key, stage, run, seq);
      clearTimeout(this._activityPoll);
      this._activityPoll = null;
      this.activityEarlierLoading = true;
      this.activityEarlierError = false;
      const url = this._activityURL(key, stage, run) + '&results=defer';
      try {
        let res;
        if (this._activityETag) {
          res = await fetch(url + '&limit=' + TAPE_WINDOW_SIZE + '&before=' + before,
            { headers: { 'If-Match': this._activityETag }, cache: 'no-store' });
          if (!current()) return;
        }
        const refresh = !res || res.status === 412;
        if (refresh) res = await fetch(url + '&limit=' + size, { cache: 'no-store' });
        if (!current()) return;
        if (!res.ok) throw new Error();
        const page = activityPageData(await res.json());
        if (!current()) return;
        const offset = page.offset || 0;
        if (!page.tape || (!refresh && offset + page.tape.events.length !== before)) throw new Error();
        const position = this._activityPosition();
        if (!refresh) page.tape.events = page.tape.events.concat(events);
        this._activityETag = res.headers.get('ETag');
        // Updating the existing object avoids triggering follow-to-end on prepend.
        Object.assign(this.activity, page, { offset, step_start: page.step_start, prior_reads: page.prior_reads, live: !!page.live });
        this.tapeWindow = Math.min(page.tape.events.length, size);
        this._restoreActivityPosition(position, true);
      } catch {
        if (current()) this.activityEarlierError = true;
      } finally {
        if (current()) {
          this.activityEarlierLoading = false;
          this._armActivityPoll(stage, run, !!this.activity.live || this._activityIsRunning(stage, run));
        }
      }
    },

    _activityPosition() {
      const el = document.getElementById(this.outputContainerID('activity'));
      if (!el?.querySelectorAll) return null;
      const rows = el.querySelectorAll('[data-activity-row]');
      const { top, bottom } = el.getBoundingClientRect();
      let anchor;
      for (const row of rows) {
        if (anchor && !anchor.contains(row)) break;
        const rect = row.getBoundingClientRect();
        if (rect.bottom <= top || rect.top >= bottom) continue;
        anchor = row;
        if (rect.top >= top - 1) break;
      }
      const active = document.activeElement;
      const focused = el.contains(active) && active.matches('[data-activity-disclosure], [data-activity-earlier]');
      return { el, anchor, y: anchor?.getBoundingClientRect().top - top, focused,
        focusRow: focused ? active.closest('[data-activity-row]') : null,
        focusControl: focused ? active.dataset.activityDisclosure : null, seq: this._activityLoadSeq };
    },

    _restoreActivityPosition(position, scroll) {
      if (!position || (!scroll && !position.focused)) return;
      this.$nextTick(() => {
        const { el, anchor, y, focused, focusRow, focusControl, seq } = position;
        if (seq !== this._activityLoadSeq || this.outputTab() !== 'activity' ||
            el !== document.getElementById(this.outputContainerID('activity'))) return;
        const rows = Array.from(el.querySelectorAll('[data-activity-row]'));
        const replacement = row => {
          if (!row) return null;
          const index = Number(row.dataset.activityStart);
          return rows.find(current => current.dataset.activityRow === row.dataset.activityRow) ||
            rows.findLast(current => Number(current.dataset.activityStart) <= index && index <= Number(current.dataset.activityEnd));
        };
        if (scroll && anchor) {
          const next = replacement(anchor);
          if (next) {
            const offset = next.dataset.activityRow === anchor.dataset.activityRow ? y : Math.max(0, y);
            el.scrollTop += next.getBoundingClientRect().top - el.getBoundingClientRect().top - offset;
          }
        }
        if (focused && document.activeElement === document.body) {
          const target = replacement(focusRow) || replacement(anchor);
          const controls = Array.from(target?.querySelectorAll('[data-activity-disclosure]') || []);
          const control = controls.find(el => el.closest('[data-activity-row]') === target && el.dataset.activityDisclosure === focusControl);
          (control || controls[0] || target)?.focus({ preventScroll: true });
        }
      });
    },

    toolKey(ev, i) {
      return i + ':' + (ev.id || '');
    },

    toolExpanded(ev, i) {
      return this.expandedTools[this.toolKey(ev, i)] ?? this.toolFailed(ev);
    },

    toolFailed(ev) {
      return ev.result_state === 'error' || (!ev.result_state && !!ev.is_error && !this.tapePartial('is_error'));
    },

    toggleTool(ev, i, groupKey, stepKey) {
      if (stepKey) this.expandedTools[stepKey] = true;
      if (groupKey) this.expandedTools[groupKey] = true;
      this.expandedTools[this.toolKey(ev, i)] = !this.toolExpanded(ev, i);
    },

    activityNoteParts,

    activityToolIsBash(ev) {
      return ev.tool?.toLowerCase() === 'bash';
    },

    activityCommandPreview(ev) {
      return activityCommandParts(shortActivityCommand(this.activityToolInput(ev).trimStart()).split('\n', 1)[0]);
    },

    activityCommandLines(ev) {
      return splitActivityChain(this.activityToolInput(ev)).map(({ mark, text }) => ({
        mark, ...activityCommandParts(shortActivityCommand(text)),
      }));
    },

    activityCaptureExpanded(ev, idx) {
      return !!this.expandedTools['capture:' + this.toolKey(ev, idx)];
    },

    toggleActivityCapture(ev, idx, stepKey) {
      this.expandedTools[stepKey] = true;
      this.expandedTools['capture:' + this.toolKey(ev, idx)] = !this.activityCaptureExpanded(ev, idx);
    },

    activityToolTarget(ev) {
      const input = this.activityToolInput(ev);
      if (['read', 'write', 'edit'].includes(ev.tool?.toLowerCase())) return input.split(/[/\\]/).pop() || input;
      return input.trim().split('\n', 1)[0];
    },

    activityToolInput(ev) {
      return ev.input || (ev.arg || '').trimStart();
    },

    async loadActivityResult(ev, idx, retry = false) {
      if (!ev.resultDeferred || ev.resultLoading || (ev.resultError && !retry)) return;
      // A stage switch or cursor rewind replaces the event. A verified append keeps it.
      const key = this.activityTicketKey();
      const current = () => key && this.activityTicketKey() === key &&
        this.tapeEvents()[idx - (this.activity?.offset || 0)] === (globalThis.Alpine?.raw ? Alpine.raw(ev) : ev);
      if (!current()) return;
      ev.resultLoading = true;
      ev.resultError = '';
      const url = this._activityURL(key, this.activityStage, this.activityRun);
      try {
        const tag = this._activityETag;
        if (!tag) throw new Error();
        const res = await fetch(url + '&limit=1&before=' + (idx + 1), { headers: { 'If-Match': tag }, cache: 'no-store' });
        if (!res.ok) throw new Error();
        const page = await res.json();
        const full = page.tape?.events?.[0];
        if ((page.offset || 0) !== idx || full?.kind !== 'tool' || full.id !== ev.id || !full.result) throw new Error();
        if (!current()) return;
        ev.result = full.result;
        ev.resultDeferred = false;
      } catch {
        if (current()) ev.resultError = 'Could not load the recorded result.';
      } finally {
        ev.resultLoading = false;
      }
    },

    activityToolResult(ev) {
      if (ev.resultDeferred) return ev.resultError || 'Loading result…';
      if (ev.result || ev.summary) return ev.result || ev.summary;
      return toolResultRecorded(ev) || this.toolFailed(ev) ? 'No text in the recorded result.' : 'No result recorded.';
    },

    eventTime(ev) {
      if (this.tapePartial('time') || !ev || !ev.time) return '';
      var d = new Date(ev.time);
      if (isNaN(d.getTime())) return '';
      var pad = function (n) { return String(n).padStart(2, '0'); };
      return pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
    },

    // Total tokens over the four categories the session record reports, or ''
    // when usage is unverified for this agent. There is no monetary figure:
    // neither the session record nor the config carries a price.
    tapeTokens(tape) {
      if (!tape || (tape.partial || []).indexOf('usage') >= 0) return '';
      var t = tape.totals || {};
      var n = (t.input || 0) + (t.output || 0) + (t.cache_create || 0) + (t.cache_read || 0);
      if (!n) return '';
      // The same shortening Stats uses, so one run's tokens read the same in
      // both places.
      return statsCompact(n);
    },

    // ---- stage ribbon ------------------------------------------------------

    _stageTooltipEscapeHeld: false,

    dismissStageTooltip(repeat) {
      if (repeat && this._stageTooltipEscapeHeld) return true;
      const ribbon = !this.isMobile && document.querySelector('[data-ticket-detail] .stage-ribbon');
      this._stageTooltipEscapeHeld = !!ribbon && !ribbon.dispatchEvent(new CustomEvent('dismiss-stage-tooltip', { cancelable: true }));
      return this._stageTooltipEscapeHeld;
    },

    stageRibbonOwner() {
      var owner = resourceOwner(function (alive) {
        var self = this, root = this.$el;
        var viewport = root.querySelector('.stage-ribbon-viewport');
        const tooltip = root.querySelector('.stage-ribbon-tooltip');
        const stages = viewport.parentElement, pane = root.parentElement;
        const tabs = pane.querySelector('[data-ticket-tabs]');
        const releaseBand = pane.querySelector('[data-workflow-release-slot]');
        var frame = null, seen = null, pending = null, openKey = null, cancelledHydration = null;
        let focused = null, hover = null, dwell = null, shownCard = null;
        function openingKey() {
          return JSON.stringify([self.ticketKey(self.selectedTicket), self._ticketDetailSeq]);
        }
        function signature() {
          return JSON.stringify([
            self.ticketKey(self.selectedTicket),
            self._ticketDetailSeq,
            self.selectedTicket?.stage || '',
          ]);
        }
        function visible() {
          return alive() && root.isConnected && viewport.isConnected && !self.isMobile &&
            viewport.getClientRects().length > 0 && viewport.clientWidth > 0;
        }
        function measure() {
          if (!visible()) return;
          var max = viewport.scrollWidth - viewport.clientWidth;
          self.ribbonOverflow = max > 1;
          self.ribbonEarlier = viewport.scrollLeft > 1;
          self.ribbonLater = max - viewport.scrollLeft > 1;
        }
        function clearHover() {
          clearTimeout(dwell);
          hover = dwell = null;
        }
        function hideTooltip() {
          shownCard = null;
          tooltip.hidden = true;
          tooltip.textContent = '';
        }
        function clearTooltip() {
          clearHover();
          focused = null;
          hideTooltip();
        }
        function updateTooltip() {
          if (!hover?.ready && !focused) return hideTooltip();
          const clip = viewport.getBoundingClientRect();
          const paneBounds = pane.getBoundingClientRect();
          const minX = Math.max(0, paneBounds.left), maxX = Math.min(window.innerWidth, paneBounds.right);
          const minY = Math.max(0, paneBounds.top), maxY = Math.min(window.innerHeight, paneBounds.bottom);
          const clipLeft = Math.max(minX, clip.left + viewport.clientLeft);
          const clipRight = Math.min(maxX, clip.left + viewport.clientLeft + viewport.clientWidth);
          const clipTop = Math.max(minY, clip.top), clipBottom = Math.min(maxY, clip.bottom);
          if (hover?.ready) {
            const bounds = anchor(hover.card);
            if (bounds && placeTooltip(hover.card, bounds)) return;
            if (!bounds || hover.crossing) clearHover();
          }
          // WebKit can focus a card before scrolling it into view.
          if (focused && document.activeElement !== focused) focused = null;
          const bounds = anchor(focused);
          if (!bounds || !placeTooltip(focused, bounds)) hideTooltip();

          function anchor(card) {
            if (!card || !viewport.contains(card)) return null;
            const bounds = card.getBoundingClientRect();
            const left = Math.max(bounds.left, clipLeft), right = Math.min(bounds.right, clipRight);
            if (right <= left || Math.min(bounds.bottom, clipBottom) <= Math.max(bounds.top, clipTop)) return null;
            return { left, right };
          }
          function placeTooltip(card, { left, right }) {
            const label = card.querySelector('.stage-ribbon-name');
            if (!label) return false;
            const name = label.getBoundingClientRect();
            if (name.left >= clipLeft && name.right <= clipRight && label.scrollWidth <= label.clientWidth) return false;

            const origin = root.getBoundingClientRect();
            const text = label.textContent;
            if (tooltip.textContent !== text) tooltip.textContent = text;
            tooltip.style.maxWidth = Math.min(320, maxX - minX - 12) + 'px';
            tooltip.hidden = false;
            const { width, height } = tooltip.getBoundingClientRect();
            // The stages container includes the overflow arrows when they are visible.
            const below = stages.getBoundingClientRect().bottom + 4;
            const tabBounds = tabs.getBoundingClientRect(), bandBounds = releaseBand?.getBoundingClientRect();
            const controlsTop = bandBounds?.height ? bandBounds.top : tabBounds.top;
            const candidates = [clip.top - 4 - height, below, Math.max(below, tabBounds.bottom + 4)];
            const top = candidates.find(y => y >= minY + 4 && y + height <= maxY - 4 &&
              (y + height <= controlsTop || y >= tabBounds.bottom));
            if (top === undefined || width > maxX - minX - 12) return false;
            tooltip.style.left = Math.max(minX + 6, Math.min(maxX - 6 - width, (left + right - width) / 2)) - origin.left + 'px';
            tooltip.style.top = top - origin.top + 'px';
            shownCard = card;
            return true;
          }
        }
        function startHover(card, event) {
          clearHover();
          if (card) {
            const next = hover = { card, x: event.clientX, y: event.clientY, ready: false, crossing: false };
            dwell = setTimeout(() => {
              if (!alive() || openingKey() !== openKey || hover !== next) return;
              dwell = null;
              next.ready = true;
              schedule();
            }, 800);
          }
          schedule();
        }
        function crossingToTooltip(x, y) {
          const box = tooltip.getBoundingClientRect();
          const edge = box.top > hover.y ? box.top : box.bottom;
          const fraction = (y - hover.y) / (edge - hover.y);
          if (x >= box.left && x <= box.right && y >= box.top && y <= box.bottom) return true;
          if (!(fraction >= 0 && fraction <= 1)) return false;
          const left = hover.x + (box.left - hover.x) * fraction;
          const right = hover.x + (box.right - hover.x) * fraction;
          return x >= left - 4 && x <= right + 4;
        }
        function trackPointer(event) {
          if (!alive() || !hover || openingKey() !== openKey || event.pointerType === 'touch') return;
          if (hover.card.contains(event.target)) {
            hover.x = event.clientX;
            hover.y = event.clientY;
            hover.crossing = false;
          } else if (hover.crossing && !crossingToTooltip(event.clientX, event.clientY)) {
            const card = event.target.closest?.('.stage-ribbon-card');
            startHover(card && viewport.contains(card) ? card : null, event);
          }
        }
        function pointerOut(event) {
          if (alive() && hover && !event.relatedTarget && event.pointerType !== 'touch') startHover(null);
        }
        self.ribbonTrigger = function (event) {
          if (!alive() || openingKey() !== openKey) return;
          const card = event.currentTarget;
          if (event.type === 'click') return clearTooltip();
          if (event.type === 'focus') {
            if (!card.matches(':focus-visible')) return;
            clearHover();
            focused = card;
            schedule();
            return;
          }
          if (event.type === 'blur') {
            if (focused === card) {
              focused = null;
              schedule();
            }
            return;
          }
          if (event.pointerType === 'touch') return;
          if (event.type === 'pointerleave') {
            if (card === tooltip || hover?.card === card) {
              if (!hover) return;
              // Use the path to the tooltip, so a slow crossing has no deadline.
              if (card !== tooltip && hover.ready && shownCard === card) hover.crossing = true;
              else startHover(null);
            }
            return;
          }
          if (card === tooltip || hover?.card === card) {
            if (hover) hover.crossing = false;
          } else if (!hover?.crossing) startHover(card, event);
        };
        function dismissTooltip(event) {
          if (!visible() || openingKey() !== openKey || !shownCard || tooltip.hidden) return;
          updateTooltip();
          if (tooltip.hidden) return;
          clearTooltip();
          event.preventDefault();
        }
        function update() {
          frame = null;
          if (!alive()) return;
          if (!visible() || openingKey() !== openKey) return clearTooltip();
          // Detail can render before its cost read. Reveal immediately, then
          // account for the estimate narrowing the viewport once, unless input
          // cancels the reveal or a newer cost request supersedes this one.
          if (pending?.costSeq != null && pending.costSeq !== self._ticketCostSeq) pending = null;
          if (pending && pending.signature === signature() && !self.detailLoading &&
              (pending.costSeq == null || self.ticketCost)) {
            var target = [...viewport.querySelectorAll('[data-stage]')]
              .find(el => el.dataset.stage === pending.stage);
            if (self.ticketCost || self._ticketCostSeq == null) pending = null;
            else pending.costSeq = self._ticketCostSeq;
            if (target) {
              var bounds = viewport.getBoundingClientRect();
              var selected = target.getBoundingClientRect();
              var left = bounds.left + viewport.clientLeft + 3;
              var right = bounds.left + viewport.clientLeft + viewport.clientWidth - 3;
              var delta = selected.width > right - left || selected.left < left
                ? selected.left - left : Math.max(0, selected.right - right);
              // Revealing a stage must not move focus or vertical ancestors.
              if (delta) viewport.scrollBy({ left: delta, behavior: 'instant' });
            }
          }
          measure();
          updateTooltip();
        }
        function schedule() {
          if (!alive() || frame !== null) return;
          frame = requestAnimationFrame(update);
        }
        function sync() {
          if (!alive()) return;
          var next = signature();
          var key = openingKey();
          if (key !== openKey) {
            openKey = key;
            clearTooltip();
          }
          if (next !== seen) {
            seen = next;
            pending = key === cancelledHydration ? null : { signature: next, stage: self.selectedTicket?.stage || '' };
          }
          if (!self.detailLoading) cancelledHydration = null;
          self.$nextTick(() => { if (alive() && next === signature()) schedule(); });
        }
        function cancelReveal() {
          pending = null;
          // Hydration can correct a stale list stage without execution advancing.
          if (self.detailLoading) cancelledHydration = openingKey();
          // Input can arrive before Alpine delivers a changed-target watcher.
          seen = signature();
        }
        self.ribbonScroll = function (direction) {
          cancelReveal();
          if (!visible()) return;
          viewport.scrollBy({ left: direction * Math.max(136, viewport.clientWidth - 32), behavior: 'instant' });
          schedule();
        };
        var stop = Alpine.watch(() => JSON.stringify([signature(), self.detailLoading]), sync);
        var inputEvents = ['pointerdown', 'wheel', 'touchstart', 'keydown', 'focusin'];
        inputEvents.forEach(type => root.addEventListener(type, cancelReveal, { passive: true }));
        viewport.addEventListener('scroll', schedule, { passive: true });
        window.addEventListener('resize', schedule);
        window.addEventListener('pointermove', trackPointer, { passive: true });
        window.addEventListener('pointerout', pointerOut, { passive: true });
        root.addEventListener('dismiss-stage-tooltip', dismissTooltip);
        document.fonts?.ready.then(schedule);
        document.fonts?.addEventListener('loadingdone', schedule);
        var mo = new MutationObserver(schedule);
        mo.observe(viewport, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ['style', 'data-stage'] });
        var ro = new ResizeObserver(schedule);
        ro.observe(viewport);
        ro.observe(stages);
        ro.observe(root);
        ro.observe(pane);
        ro.observe(tabs);
        if (releaseBand) ro.observe(releaseBand);
        // The title can move the ribbon without resizing it.
        if (pane.firstElementChild) ro.observe(pane.firstElementChild);
        sync();
        return function () {
          stop();
          mo.disconnect();
          ro.disconnect();
          inputEvents.forEach(type => root.removeEventListener(type, cancelReveal));
          viewport.removeEventListener('scroll', schedule);
          window.removeEventListener('resize', schedule);
          window.removeEventListener('pointermove', trackPointer);
          window.removeEventListener('pointerout', pointerOut);
          root.removeEventListener('dismiss-stage-tooltip', dismissTooltip);
          document.fonts?.removeEventListener('loadingdone', schedule);
          if (frame !== null) cancelAnimationFrame(frame);
          frame = null;
          pending = null;
          clearTooltip();
          self.ribbonScroll = function () {};
          self.ribbonTrigger = function () {};
        };
      });
      return Object.assign(owner, {
        ribbonOverflow: false, ribbonEarlier: false, ribbonLater: false,
        ribbonTrigger() {}, ribbonScroll() {},
      });
    },

    // One segment per known stage, sized by the summed duration of its runs.
    // History and cost can name stages removed from the current pipeline.
    stageRibbon() {
      var t = this.selectedTicket;
      if (!t) return [];
      var self = this;
      var agg = Object.create(null);
      this.historyArtifactRuns(t).forEach(function (r) {
        var h = r.history;
        var e = agg[h.stage] || (agg[h.stage] = { seconds: 0, runs: 0, last: null });
        e.runs++;
        e.last = r;
        e.seconds += runSeconds(h);
      });

      var stages = [];
      var seen = Object.create(null);
      function add(name) {
        if (!name || seen[name]) return;
        seen[name] = true;
        stages.push(name);
      }
      const graph = !!(t.graph_definition || t.graph_execution);
      const active = this.executionActive(t);
      const cost = this.currentTicketCost();
      if (!graph) (t.stages || []).forEach(add);
      (t.history || []).forEach(function (h) { add(h.stage); });
      if (graph) {
        if ((t.graph_definition?.nodes || []).some(n => n.id === t.stage && workflowExecutable(n.type))) add(t.stage);
      } else (cost?.stages || []).forEach(function (stageCost) { add(stageCost.name); });

      const previewStart = !this.isMobile && !active && !t.graph_execution &&
        ['open', 'todo'].includes(t.status) && !t.history?.length && !(cost?.tracked_runs > 0) &&
        !(cost?.stages || []).some(s => s.tracked_runs > 0);
      const startStage = previewStart ? this.displayStage() : '';
      var pipelineStages = graph ? [] : t.stages || [];
      // Choosing a start stage on a fresh draft doesn't complete earlier stages.
      var currentIdx = previewStart ? -1 : pipelineStages.indexOf(t.stage);
      return stages.map(function (name) {
        var i = pipelineStages.indexOf(name);
        var a = agg[name] || { seconds: 0, runs: 0, last: null };
        var cost = self.ticketStageCost(name);
        var running = active && name === t.stage;
        const lastOutcome = a.last?.history.run_outcome;
        const stopped = !running && ['blocked', 'waiting'].includes(lastOutcome);
        var done = !running && !stopped && (a.runs > 0 || (!graph && (t.status === 'done' || (cost && cost.tracked_runs > 0) || (i >= 0 && currentIdx >= 0 && i < currentIdx))));
        const startsHere = !running && !done && !stopped && name === startStage;
        var seconds = a.seconds;
        if (running && t.started_at) {
          var live = Math.floor((self.now - new Date(t.started_at)) / 1000);
          if (live > 0) seconds += live;
        }
        return {
          name: name,
          runs: a.runs,
          run: a.last ? a.last.run : 0,
          seconds: seconds,
          state: running ? 'running' : stopped ? lastOutcome : done ? 'done' : 'queued',
          stopped,
          meta: running || done || stopped ? self.formatSeconds(seconds) : (startsHere ? 'starts here' : 'not started'),
          startsHere,
          cost: cost,
        };
      });
    },

    // "45s" / "2m 04s" / "1h 12m" — the ribbon's per-stage meta line.
    formatSeconds(secs) {
      return formatRunSeconds(secs);
    },

    // Clicking a segment: the running stage returns to the live session, a
    // finished one loads its transcript, a queued one does nothing.
    clickRibbon(seg) {
      if (seg.state === 'running') {
        this.switchTab('session');
        return;
      }
      if (!seg.runs) return;
      this.openActivity(seg.name, seg.run);
    },

    // Attempt denominator: the initial attempt plus the stage's max_retries.
    stageMaxAttempts() {
      var t = this.selectedTicket;
      if (!t || t.graph_definition || t.graph_execution || !t.pipeline || !t.stage) return 0;
      var infos = this.ownerConfig(t)?.pipeline_infos || [];
      for (var i = 0; i < infos.length; i++) {
        if (infos[i].name !== t.pipeline) continue;
        var idx = (infos[i].stages || []).indexOf(t.stage);
        if (idx < 0) return 0;
        return ((infos[i].max_retries || [])[idx] || 0) + 1;
      }
      return 0;
    },

    // Wall time across the whole ticket: the first stage's pickup to the last
    // recorded exit, queue gaps included. The frontmatter's started_at is
    // rewritten at every stage spawn, so it holds the current stage's pickup
    // and would report only the last stage's duration.
    ticketWall() {
      var t = this.selectedTicket;
      if (!t) return '';
      var h = t.history || [];
      var start = h.length ? (h[0].started_at || t.started_at) : t.started_at;
      var end = h.length ? h[h.length - 1].completed_at : t.updated_at;
      return this.formatElapsed(start, end);
    },

    // Meters beside the ribbon. A meter with no verified data is left out
    // rather than rendered as a zero.
    ribbonMeters() {
      var t = this.selectedTicket;
      if (!t) return [];
      var out = [];
      var cost = this.currentTicketCost();
      var estimate = this.costLabel(cost);
      if (estimate) out.push({ k: 'estimate', v: estimate, title: this.costTooltip(cost) });
      var tokens = this.tapeTokens(this.activity && this.activity.tape);
      if (this.executionActive(t)) {
        if (t.started_at) out.push({ k: 'elapsed', v: this.formatDuration(t) });
        if (tokens) out.push({ k: 'tokens', v: tokens });
        var max = this.stageMaxAttempts();
        var n = (t.attempt || 0) + 1;
        out.push({ k: 'attempt', v: max ? n + ' / ' + max : String(n) });
      } else if (t.status === 'human_review') {
        var wall = this.ticketWall();
        if (wall) out.push({ k: 'wall', v: wall });
        if (tokens) out.push({ k: 'tokens', v: tokens });
      }
      if (!out.length && !t.history?.length && this.stageRibbon().length) {
        out.push({ k: 'runs', v: 'none yet', muted: true });
      }
      return out;
    },

    // ---- changed files -----------------------------------------------------

    // The changes endpoint always answers with a payload, and its commit and
    // file lists stay empty until the branch exists and carries a commit. The
    // diff pane needs the distinction: an empty payload is a state to name, not
    // a pane to leave blank.
    diffEmpty() {
      var c = this.ticketChanges;
      return !c || (!(c.commits || []).length && !(c.files || []).length);
    },

    diffEmptyText() {
      var t = this.selectedTicket;
      if (!t || !t.branch) return 'This ticket has no branch yet.';
      if (this.ticketChangesLoading) return 'Reading the branch…';
      if (this.ticketChangesError) return this.ticketChangesError;
      if (!this.ticketChanges) return 'Changes have not been read yet.';
      if (this.executionActive(t)) {
        return 'Nothing committed on ' + t.branch + ' yet. The running stage can still hold uncommitted work in the worktree.';
      }
      return 'No commits on ' + t.branch + ' compared to ' + (this.ticketChanges.base || 'base') + '.';
    },

    // Bounded churn summary for the rail: the totals, the stacked bar's split,
    // and the three files with the most change. Equal churn breaks on path so
    // repeated renders agree on the same three.
    churn() {
      var files = (this.ticketChanges && this.ticketChanges.files) || [];
      var added = 0;
      var deleted = 0;
      files.forEach(function (f) { added += f.added || 0; deleted += f.deleted || 0; });
      var sorted = files.slice().sort(function (a, b) {
        var d = ((b.added || 0) + (b.deleted || 0)) - ((a.added || 0) + (a.deleted || 0));
        if (d !== 0) return d;
        return a.path < b.path ? -1 : (a.path > b.path ? 1 : 0);
      });
      var total = added + deleted;
      return {
        count: files.length,
        added: added,
        deleted: deleted,
        addedPct: total ? (added / total) * 100 : 0,
        top: sorted.slice(0, 3),
        more: Math.max(0, files.length - 3),
      };
    },
  };
}
