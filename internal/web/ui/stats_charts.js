export function createStatsCharts({ statsCompact, statsDuration }) {
  const STATS_THROUGHPUT_H = 86;
  const STATS_TOKEN_H = 44;

  const STATS_MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

  // Heat levels 1-4 as accent alpha; level 0 is the empty-cell surface. Both come
  // from theme tokens, so the light theme needs no rules of its own.
  const STATS_HEAT_ALPHA = [0, 0.28, 0.5, 0.72, 1];
  const STATS_MOBILE_HEAT_ALPHA = [0, 0.25, 0.45, 0.7, 1];

  // Stage rows cycle this palette by position. Stage names are user-defined, so
  // there is no fixed name-to-colour map to honour.
  const STATS_STAGE_COLORS = [
    'hsl(var(--st-open))',
    'hsl(var(--st-progress))',
    'hsl(var(--st-done))',
    'hsl(var(--st-review))',
    'rgba(var(--surface-600),1)',
  ];

  // statsTokenTotal is the one figure behind a token count. tokens_in already
  // contains both cache figures, so the total is in + out: summing all four
  // would count the cached tokens twice.
  function statsTokenTotal(rec) {
    return (Number(rec && rec.tokens_in) || 0) + (Number(rec && rec.tokens_out) || 0);
  }

  // statsTokenBreakdown names the four categories behind one token figure. Fresh
  // input is what is left of tokens_in after subtracting both cache figures. The
  // clamp guards the one case that subtraction cannot survive: a payload whose
  // cache figures exceed the total they are supposed to be subsets of, which the
  // page can detect no other way.
  function statsTokenBreakdown(rec) {
    const tin = Number(rec && rec.tokens_in) || 0;
    const tout = Number(rec && rec.tokens_out) || 0;
    const create = Number(rec && rec.tokens_cache_create) || 0;
    const read = Number(rec && rec.tokens_cache_read) || 0;
    return statsCompact(Math.max(tin - create - read, 0)) + ' fresh in · ' +
      statsCompact(create) + ' cache write · ' + statsCompact(read) + ' cache read · ' +
      statsCompact(tout) + ' out';
  }

  // statsWeekday is the day of week of a "YYYY-MM-DD" string. It goes through
  // Date.UTC rather than parsing the string, because `new Date('2026-08-12')`
  // reads UTC midnight and would shift the day for anyone west of Greenwich —
  // exactly the users the server-side local-zone bucketing exists for.
  function statsWeekday(iso) {
    const p = String(iso).split('-');
    return new Date(Date.UTC(Number(p[0]), Number(p[1]) - 1, Number(p[2]))).getUTCDay();
  }

  function statsDayLabel(iso) {
    const p = String(iso).split('-');
    return STATS_MONTHS[Number(p[1]) - 1] + ' ' + Number(p[2]);
  }

  // statsBucketLabel writes a throughput bucket's start the way its unit reads:
  // an hour as a clock time, a day as a date, a week as the date it opens on.
  // The server sends the unit with the payload, so the page never re-derives it
  // from the window length.
  function statsBucketLabel(start, unit) {
    const s = String(start);
    if (unit === 'hour') return s.slice(11);
    if (unit === 'day') return statsDayLabel(s);
    return 'week of ' + statsDayLabel(s);
  }

  function statsHeatColor(level, mobile = false) {
    if (!level) return 'rgba(var(--surface-800),1)';
    const alpha = mobile ? STATS_MOBILE_HEAT_ALPHA : STATS_HEAT_ALPHA;
    return 'rgba(var(--accent),' + alpha[level] + ')';
  }

  // Weeks start on Sunday; pad the first column with blanks to align weekdays.
  // A month tick marks the first column whose first nonblank day is in that month.
  // CSS sets column width and spacing.
  function statsHeatWeeks(days) {
    const list = Array.isArray(days) ? days : [];
    let max = 0;
    list.forEach(function(d) { max = Math.max(max, Number(d.runs) || 0); });

    const cells = list.map(function(d) {
      const n = Number(d.runs) || 0;
      // max + 0.001 keeps the busiest day inside level 4 without a divide by
      // zero on an empty window.
      const level = n === 0 ? 0 : Math.min(4, 1 + Math.floor((n / (max + 0.001)) * 3.999));
      return { date: d.date, runs: n, level: level, tip: n + (n === 1 ? ' run · ' : ' runs · ') + statsDayLabel(d.date) };
    });
    if (!cells.length) return { weeks: [], months: [], max: 0 };

    const padded = new Array(statsWeekday(cells[0].date)).fill(null).concat(cells);
    while (padded.length % 7 !== 0) padded.push(null);

    const weeks = [];
    for (let i = 0; i < padded.length; i += 7) {
      weeks.push({ index: weeks.length, days: padded.slice(i, i + 7) });
    }

    const months = [];
    let lastMonth = -1;
    weeks.forEach(function(w) {
      const first = w.days.find(function(c) { return c; });
      if (!first) return;
      const m = Number(String(first.date).split('-')[1]) - 1;
      if (m === lastMonth) return;
      lastMonth = m;
      months.push({ label: STATS_MONTHS[m], weekIndex: w.index });
    });

    return { weeks: weeks, months: months, max: max };
  }

  // statsFirstPassColor names the token class a first-pass rate is drawn in. The
  // boundaries are the design's: 78 and 70.
  function statsFirstPassColor(pct) {
    const n = Number(pct) || 0;
    if (n >= 78) return 'ok';
    if (n >= 70) return 'warn';
    return 'err';
  }

  function statsPctLabel(pct) {
    const n = Number(pct) || 0;
    return Math.round(n) + '%';
  }

  function statsSigned(n) {
    return (n >= 0 ? '+' : '−') + Math.abs(n);
  }

  // statsKpis builds the six headline cards. Tone is 'ok', 'warn' or 'neutral',
  // and a comparison the payload cannot make reads "no earlier window" rather
  // than a zero.
  function statsKpis(payload) {
    const t = payload.totals || {};
    const win = payload.window || {};
    const days = win.days || 1;

    const cycleDelta = t.median_cycle_delta_ms == null
      ? { text: 'no earlier window', tone: 'neutral' }
      : t.median_cycle_delta_ms === 0
        // statsDuration writes an em dash for a zero span, which here would read
        // as "not measured" rather than as the two windows agreeing.
        ? { text: 'no change vs prev', tone: 'neutral' }
        : {
            text: (t.median_cycle_delta_ms < 0 ? '−' : '+') + statsDuration(Math.abs(t.median_cycle_delta_ms)) + ' vs prev',
            tone: t.median_cycle_delta_ms < 0 ? 'ok' : 'warn',
          };
    const tokenDelta = t.tokens_delta_pct == null
      ? { text: 'no earlier window', tone: 'neutral' }
      : {
          text: statsSigned(Math.round(t.tokens_delta_pct)) + '% vs prev',
          tone: t.tokens_delta_pct <= 0 ? 'ok' : 'warn',
        };

    return [
      {
        label: 'shipped', value: String(t.shipped || 0), unit: 'tickets',
        // The server clamps this count to the window, so on the one-day window it
        // covers today rather than the week it is named after.
        delta: statsSigned(t.shipped_this_week || 0) + (days === 1 ? ' today' : ' this week'),
        tone: (t.shipped_this_week || 0) > 0 ? 'ok' : 'neutral',
      },
      {
        label: 'stage runs', value: statsCompact(t.runs || 0), unit: 'runs',
        delta: Math.round((t.runs || 0) / days) + '/day avg', tone: 'neutral',
      },
      {
        label: 'median cycle', value: statsDuration(t.median_cycle_ms), unit: 'open → done',
        delta: cycleDelta.text, tone: cycleDelta.tone,
      },
      // Waiting invocations spend resources but do not judge first-pass quality.
      (t.first_pass_visits ?? t.runs ?? 0) === 0
        ? { label: 'first-pass', value: '—', unit: '', delta: t.runs ? 'no judged visits' : 'no stage runs', tone: 'neutral' }
        : {
            label: 'first-pass', value: String(Math.round(t.first_pass_pct || 0)), unit: '%',
            delta: Math.round(100 - (t.first_pass_pct || 0)) + '% not verified first-pass',
            tone: statsFirstPassColor(t.first_pass_pct) === 'ok' ? 'ok' : 'warn',
          },
      {
        label: 'tokens', value: statsCompact(statsTokenTotal(t)), unit: 'in / out',
        delta: tokenDelta.text, tone: tokenDelta.tone,
        tip: statsCompact(statsTokenTotal(t)) + ' tokens · ' + statsTokenBreakdown(t),
      },
      {
        label: 'busiest day',
        value: t.busiest_day ? String(Number(String(t.busiest_day).split('-')[2])) : '—',
        unit: t.busiest_day ? STATS_MONTHS[Number(String(t.busiest_day).split('-')[1]) - 1] : '',
        delta: (t.busiest_day_runs || 0) + ' runs in a day', tone: 'neutral',
      },
    ];
  }

  // statsDerive turns one payload into everything the markup draws. It runs once
  // per fetch rather than inside the template, so a re-render never re-buckets
  // 182 days. Every division guards its denominator: an empty window must render,
  // not produce NaN.
  function statsDerive(payload) {
    if (!payload) return null;
    const bucketsRaw = payload.buckets || [];
    const unit = (payload.window && payload.window.unit) || 'week';
    const stagesRaw = payload.stages || [];
    const agentsRaw = payload.agents || [];
    const projectsRaw = payload.projects || [];
    const live = payload.live || {};
    const totals = payload.totals || {};

    let throughputMax = 0;
    bucketsRaw.forEach(function(b) { throughputMax = Math.max(throughputMax, (b.done || 0) + (b.cancelled || 0)); });
    const throughput = bucketsRaw.map(function(b, i) {
      const done = b.done || 0, cancelled = b.cancelled || 0;
      return {
        start: b.start,
        latest: i === bucketsRaw.length - 1,
        doneH: throughputMax ? (done / throughputMax) * STATS_THROUGHPUT_H : 0,
        cancelH: throughputMax ? (cancelled / throughputMax) * STATS_THROUGHPUT_H : 0,
        tip: done + ' shipped · ' + statsBucketLabel(b.start, unit) + (cancelled ? ' · ' + cancelled + ' cancelled' : ''),
      };
    });

    let tokenMax = 0;
    bucketsRaw.forEach(function(b) { tokenMax = Math.max(tokenMax, statsTokenTotal(b)); });
    const tokens = bucketsRaw.map(function(b, i) {
      const tin = b.tokens_in || 0, tout = b.tokens_out || 0;
      return {
        start: b.start,
        latest: i === bucketsRaw.length - 1,
        inH: tokenMax ? (tin / tokenMax) * STATS_TOKEN_H : 0,
        outH: tokenMax ? (tout / tokenMax) * STATS_TOKEN_H : 0,
        tip: statsCompact(statsTokenTotal(b)) + ' tokens · ' + statsBucketLabel(b.start, unit) +
          ' · ' + statsTokenBreakdown(b),
      };
    });

    // Both modes of the stage panel are built here, so its header toggle is a
    // template switch over one payload rather than a second derivation. The
    // colour is taken from the server's time-share order before anything sorts
    // by tokens, so a stage keeps it in either mode.
    const stages = stagesRaw.map(function(s, i) {
      const runs = s.runs || 0;
      const tokenRuns = s.token_runs || 0;
      const measured = tokenRuns > 0;
      // Semantic outcomes partition the runs; runner failures are independent.
      // Unknown includes legacy zero exits, not verified completions.
      const outcomes = [
        ['waiting', 'waiting'],
        ['complete', 'complete'],
        ['blocked', 'blocked'],
        ['protocol_error', 'protocol error', 'protocol errors'],
        ['failed', 'failed'],
        ['unknown', 'unverified'],
        ['runner_failed', 'runner failure', 'runner failures'],
      ].filter(function(pair) { return pair[0] === 'failed' || (s[pair[0]] || 0) > 0; })
        .map(function(pair) {
          const count = s[pair[0]] || 0;
          return count + ' ' + (count !== 1 && pair[2] ? pair[2] : pair[1]);
        }).join(' · ');
      return {
        name: s.name,
        color: STATS_STAGE_COLORS[i % STATS_STAGE_COLORS.length],
        retry: statsPctLabel(s.retry_pct) + ' retried',
        // A stage where a fifth of the runs are retries is the one to look at.
        hot: (s.retry_pct || 0) >= 15,
        time: {
          share: s.share || 0,
          value: statsDuration(s.p50_ms),
          sub: 'p90 ' + statsDuration(s.p90_ms),
          meta: runs + ' runs · ' + outcomes,
          tip: s.name + ' · ' + Math.round(s.share || 0) + '% of measured time · p50 ' +
            statsDuration(s.p50_ms) + ' · p90 ' + statsDuration(s.p90_ms),
        },
        // A stage none of whose runs recorded counts reads as unmeasured, not as
        // free: it takes no share of the bar and neither figure is a number.
        tokens: {
          share: measured ? (s.token_share || 0) : 0,
          value: measured ? statsCompact(s.tokens) : '—',
          // The bold figure is the stage total and this one is per run, so it
          // says which it is rather than letting the two read as one unit.
          sub: measured ? 'p90/run ' + statsCompact(s.tokens_p90) : 'no counts',
          // The total covers the runs that recorded counts. When that is fewer
          // than the stage ran, the row counts those instead of implying the
          // total spans them all.
          meta: (measured && tokenRuns < runs ? tokenRuns + ' of ' + runs + ' runs measured' : runs + ' runs') + ' · ' + outcomes,
          tip: measured
            ? s.name + ' · ' + Math.round(s.token_share || 0) + '% of stage tokens · ' +
              statsCompact(s.tokens) + ' over ' + tokenRuns + ' measured runs'
            : s.name + ' · no token counts recorded',
        },
      };
    });
    const stageTokens = stagesRaw.reduce(function(n, s) { return n + (Number(s.tokens) || 0); }, 0);
    // With no counts anywhere in the window there is no order to rank by and no
    // bar to fill, so tokens mode drops to the card's empty state rather than
    // drawing zero-width segments over rows sorted by name.
    const stagesByTokens = stageTokens > 0 ? stages.slice().sort(function(a, b) {
      if (b.tokens.share !== a.tokens.share) return b.tokens.share - a.tokens.share;
      return a.name < b.name ? -1 : a.name > b.name ? 1 : 0;
    }) : [];

    const busy = live.busy || [];
    const agents = agentsRaw.map(function(a) {
      const perRun = a.tokens_per_run == null ? '—' : statsCompact(a.tokens_per_run);
      const judged = (a.first_pass_visits ?? a.runs ?? 0) > 0;
      const firstPass = judged ? statsPctLabel(a.first_pass_pct) : '—';
      const sub = [a.model, (a.retries_per_ticket || 0).toFixed(1) + ' retries/ticket'].filter(Boolean).join(' · ');
      return {
        name: a.name,
        sub: sub,
        running: busy.indexOf(a.name) >= 0,
        runs: statsCompact(a.runs || 0),
        pct: firstPass,
        pctWidth: Math.max(0, Math.min(100, a.first_pass_pct || 0)),
        tone: judged ? statsFirstPassColor(a.first_pass_pct) : 'neutral',
        median: statsDuration(a.median_ms),
        perRun: perRun,
        tip: a.name + ' · ' + (a.runs || 0) + ' runs · ' + (judged ? firstPass + ' first-pass' : 'no judged visits') + ' · ' +
          (a.tokens_per_run == null ? 'no token counts recorded' : perRun + ' tokens per run'),
      };
    });

    const projectMax = projectsRaw.reduce(function(m, p) { return Math.max(m, p.done || 0); }, 0);
    const projects = projectsRaw.map(function(p) {
      return {
        name: p.name,
        done: p.done || 0,
        width: projectMax ? ((p.done || 0) / projectMax) * 100 : 0,
        cycle: statsDuration(p.median_cycle_ms),
        tip: p.name + ' · ' + (p.done || 0) + ' shipped · median cycle ' + statsDuration(p.median_cycle_ms),
      };
    });

    const slots = [];
    for (let i = 0; i < (live.slots || 0); i++) {
      const isBusy = i < (live.running || 0);
      slots.push({
        busy: isBusy,
        tip: 'slot ' + (i + 1) + ' · ' + (isBusy ? (busy[i] || 'busy') : 'free'),
      });
    }

    return {
      heat: statsHeatWeeks(payload.days),
      heatCaption: statsCompact(totals.runs || 0) + ' runs · ' + (payload.days || []).length + ' days',
      mobileHeatCaption: statsCompact(totals.runs || 0) + ' total',
      unit: unit,
      throughput: throughput,
      tokens: tokens,
      tokenCaption: statsCompact(statsTokenTotal(totals)) + ' tokens',
      stages: stages,
      stagesByTokens: stagesByTokens,
      // "in stages" is what keeps this honest beside the KPI token card, which
      // also counts the annotation runs the stage figures leave out.
      stageTokens: statsCompact(stageTokens) + ' tokens in stages',
      agents: agents,
      projects: projects,
      slots: slots,
      live: {
        running: live.running || 0,
        slots: live.slots || 0,
        queued: live.queued || 0,
        oldest: live.queued ? statsDuration(live.oldest_wait_ms) : '—',
        inReview: live.in_review || 0,
      },
      kpis: statsKpis(payload),
      medianCycle: statsDuration(totals.median_cycle_ms),
      legend: [0, 1, 2, 3, 4],
    };
  }

  return { statsDerive, statsKpis, statsHeatWeeks, statsFirstPassColor, statsHeatColor };
}
