package ticket

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSchedule(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		wantErr bool
		want    string // FormatSchedule of the parsed instant
	}{
		{name: "utc", in: "2026-09-01T09:00:00Z", want: "2026-09-01T09:00:00Z"},
		{name: "positive offset", in: "2026-09-01T09:00:00+02:00", want: "2026-09-01T07:00:00Z"},
		{name: "negative offset", in: "2026-09-01T09:00:00-05:00", want: "2026-09-01T14:00:00Z"},
		{name: "fractional seconds truncate", in: "2026-09-01T09:00:00.750Z", want: "2026-09-01T09:00:00Z"},
		{name: "space instead of T", in: "2026-09-01 09:00:00Z", wantErr: true},
		{name: "no zone", in: "2026-09-01T09:00:00", wantErr: true},
		{name: "date only", in: "2026-09-01", wantErr: true},
		{name: "empty", in: "", wantErr: true},
		{name: "prose", in: "tomorrow at nine", wantErr: true},
		{name: "impossible month", in: "2026-13-01T09:00:00Z", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			at, err := ParseSchedule(tt.in)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "scheduled_at")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, FormatSchedule(at))
		})
	}
}

func TestTicketSchedule(t *testing.T) {
	const src = "---\nid: kon-1\nkontora: true\nstatus: open\nmine: keep\n---\n# Title\n"

	t.Run("absent", func(t *testing.T) {
		tk, err := ParseBytes([]byte(src))
		require.NoError(t, err)
		_, ok := tk.Schedule()
		assert.False(t, ok)
	})

	t.Run("set normalizes and preserves custom fields", func(t *testing.T) {
		tk, err := ParseBytes([]byte(src))
		require.NoError(t, err)
		require.NoError(t, tk.SetSchedule(time.Date(2026, 9, 1, 9, 0, 0, 0, time.FixedZone("CEST", 2*3600))))

		assert.Equal(t, "2026-09-01T07:00:00Z", tk.ScheduledAt)
		at, ok := tk.Schedule()
		require.True(t, ok)
		assert.True(t, at.Equal(time.Date(2026, 9, 1, 7, 0, 0, 0, time.UTC)))

		out, err := tk.Marshal()
		require.NoError(t, err)
		assert.Contains(t, string(out), `scheduled_at: "2026-09-01T07:00:00Z"`)
		assert.Contains(t, string(out), "mine: keep")
	})

	t.Run("reject a deadline that cannot be read back in UTC", func(t *testing.T) {
		tk, err := ParseBytes([]byte(src))
		require.NoError(t, err)
		at, err := ParseSchedule("9999-12-31T23:59:59-01:00")
		require.NoError(t, err)
		require.Error(t, tk.SetSchedule(at))
		assert.Empty(t, tk.ScheduledAt)
	})

	t.Run("unquoted yaml timestamp reads as the stored string", func(t *testing.T) {
		tk, err := ParseBytes([]byte("---\nid: kon-1\nstatus: open\nscheduled_at: 2026-09-01T09:00:00Z\n---\n"))
		require.NoError(t, err)
		assert.Equal(t, "2026-09-01T09:00:00Z", tk.ScheduledAt)
		_, ok := tk.Schedule()
		assert.True(t, ok)
	})

	t.Run("malformed value is kept but reads as no schedule", func(t *testing.T) {
		tk, err := ParseBytes([]byte("---\nid: kon-1\nstatus: open\nscheduled_at: \"next tuesday\"\n---\n"))
		require.NoError(t, err)
		assert.Equal(t, "next tuesday", tk.ScheduledAt)
		_, ok := tk.Schedule()
		assert.False(t, ok)
	})

	t.Run("clear removes the key", func(t *testing.T) {
		tk, err := ParseBytes([]byte(src))
		require.NoError(t, err)
		require.NoError(t, tk.SetSchedule(time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)))
		require.NoError(t, tk.ClearSchedule())

		assert.Empty(t, tk.ScheduledAt)
		out, err := tk.Marshal()
		require.NoError(t, err)
		assert.NotContains(t, string(out), "scheduled_at")
		assert.Contains(t, string(out), "mine: keep")
	})

	t.Run("clear on a ticket with no schedule is a no-op", func(t *testing.T) {
		tk, err := ParseBytes([]byte(src))
		require.NoError(t, err)
		require.NoError(t, tk.ClearSchedule())
		assert.Empty(t, tk.ScheduledAt)
	})
}

func TestScheduleCleanup(t *testing.T) {
	const direct = `scheduled_at: &deadline "2099-09-01T09:00:00Z"
scheduled_trigger: {at: *deadline, chain: [&bot automation-a]}
metadata: {deadline: *deadline, source: *bot}
`
	const timestamp = `previous: &deadline previous
scheduled_at: &deadline 2099-09-01T09:00:00Z
metadata: [*deadline, {original: *deadline}]
later: &deadline later
copy: *deadline
`
	const flow = `defaults: &defaults {scheduled_at: &deadline 2099-09-01T09:00:00Z}
<<: *defaults
metadata: [*deadline]
`
	const merged = `defaults: &defaults
  scheduled_at: &default_time "2099-09-02T09:00:00Z"
  scheduled_trigger: {at: *default_time, chain: [automation-b]}
  custom: keep
<<: *defaults
original: *default_time
`
	for _, tc := range []struct {
		name, fields string
		reschedule   bool
	}{
		{"clear anchored values", direct, false},
		{"clear timestamp with a reused anchor", timestamp, false},
		{"reschedule timestamp with a reused anchor", timestamp, true},
		{"clear inherited timestamp in a flow mapping", flow, false},
		{"clear inherited values", merged, false},
		{"clear direct values overriding a merge", merged + direct, false},
		{"reschedule inherited deadline", merged, true},
		{"reschedule direct deadline overriding a merge", merged + direct, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := "---\nid: kon-1\nstatus: open\n" + tc.fields + "---\n# Title\n"
			tk, err := parseFileBytes("kon-1.md", []byte(src))
			require.NoError(t, err)
			at, ok := tk.Schedule()
			require.True(t, ok)
			var before map[string]any
			require.NoError(t, tk.rawNode.Decode(&before))

			var want string
			if tc.reschedule {
				at = at.Add(time.Hour)
				want = FormatSchedule(at)
				require.NoError(t, tk.SetSchedule(at))
			} else {
				require.NoError(t, tk.ClearSchedule())
			}
			assert.Equal(t, "kon-1.md", tk.FilePath)
			assert.Equal(t, want, tk.ScheduledAt)
			data, err := tk.Marshal()
			require.NoError(t, err)
			reloaded, err := ParseBytes(data)
			require.NoError(t, err)
			_, active := reloaded.Schedule()
			assert.Equal(t, tc.reschedule, active)
			assert.Equal(t, want, reloaded.ScheduledAt)
			assert.Empty(t, reloaded.ScheduleTriggerChain())
			var after map[string]any
			require.NoError(t, reloaded.rawNode.Decode(&after))
			assert.Empty(t, after[FieldScheduledTrigger])
			for _, key := range []string{FieldScheduledAt, FieldScheduledTrigger} {
				delete(before, key)
				delete(after, key)
			}
			assert.Equal(t, before, after)
		})
	}
}

func TestScheduleRejectsAliasNamedLikeDeadline(t *testing.T) {
	// The anchor is named scheduled_at, but the alias is a custom key.
	tk, err := ParseBytes([]byte("---\nid: kon-1\nkey: &scheduled_at custom\n*scheduled_at: keep\n---\n"))
	require.NoError(t, err)
	before, err := tk.Marshal()
	require.NoError(t, err)
	require.Error(t, tk.SetSchedule(time.Date(2099, 9, 1, 9, 0, 0, 0, time.UTC)))
	after, err := tk.Marshal()
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestScheduleRejectsDanglingCollectionAlias(t *testing.T) {
	const header = "---\nid: kon-1\nscheduled_at: \"2099-09-01T09:00:00Z\"\n"
	for _, tc := range []struct {
		name, fields string
	}{
		{"removed sequence", `scheduled_trigger: {at: "2099-09-01T09:00:00Z", chain: &bots [automation-a]}
custom: *bots
`},
		// Clearing would expose the overdue deadline. Rescheduling would hide
		// that deadline but still change the merge target.
		{"reused merge anchor", `defaults: &settings {scheduled_at: "2000-01-01T00:00:00Z"}
scheduled_trigger: &settings {at: "2099-09-01T09:00:00Z", chain: [automation-a]}
<<: *settings
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tk, err := ParseBytes([]byte(header + tc.fields + "---\n"))
			require.NoError(t, err)
			before, err := tk.Marshal()
			require.NoError(t, err)
			at, ok := tk.Schedule()
			require.True(t, ok)
			require.Error(t, tk.ClearSchedule())
			require.Error(t, tk.SetSchedule(at.Add(time.Hour)))
			require.Error(t, tk.SetScheduleWithTriggerChain(at, []string{"automation-b"}))
			after, err := tk.Marshal()
			require.NoError(t, err)
			assert.Equal(t, before, after)
			assert.Equal(t, []string{"automation-a"}, tk.ScheduleTriggerChain())
		})
	}
}

func TestScheduleTriggerChain(t *testing.T) {
	at := time.Date(2099, 9, 1, 9, 0, 0, 0, time.UTC)
	chain := []string{"automation-a", "automation-b"}
	for _, tc := range []struct {
		name   string
		change func(*Ticket) error
		want   []string
	}{
		{name: "round trip", want: chain},
		{name: "clear", change: (*Ticket).ClearSchedule},
		{name: "ordinary reschedule to same time", change: func(tk *Ticket) error { return tk.SetSchedule(at) }},
		{name: "hand-edited time", change: func(tk *Ticket) error {
			return tk.SetField(FieldScheduledAt, FormatSchedule(at.Add(time.Hour)))
		}},
		{name: "malformed metadata", change: func(tk *Ticket) error {
			return tk.SetField(FieldScheduledTrigger, "not automation metadata")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tk, err := ParseBytes([]byte("---\nid: kon-1\nstatus: open\n---\n"))
			require.NoError(t, err)
			require.NoError(t, tk.SetScheduleWithTriggerChain(at, chain))
			if tc.change != nil {
				require.NoError(t, tc.change(tk))
			}
			data, err := tk.Marshal()
			require.NoError(t, err)
			tk, err = ParseBytes(data)
			require.NoError(t, err)
			assert.Equal(t, tc.want, tk.ScheduleTriggerChain())
		})
	}
}

func TestParseScheduleFlex(t *testing.T) {
	// The local spellings are read in the runner's own zone, so the
	// expectations are built there too.
	local := func(y int, mo time.Month, d, h, mi int) string {
		return FormatSchedule(time.Date(y, mo, d, h, mi, 0, 0, time.Local))
	}

	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "rfc 3339 utc", in: "2026-09-01T09:00:00Z", want: "2026-09-01T09:00:00Z"},
		{name: "rfc 3339 offset", in: "2026-09-01T09:00:00+02:00", want: "2026-09-01T07:00:00Z"},
		{name: "local space", in: "2026-09-01 09:00", want: local(2026, 9, 1, 9, 0)},
		{name: "local T", in: "2026-09-01T09:00", want: local(2026, 9, 1, 9, 0)},
		{name: "local with seconds", in: "2026-09-01 09:00:00", want: local(2026, 9, 1, 9, 0)},
		{name: "date only is refused", in: "2026-09-01", wantErr: true},
		{name: "time only", in: "09:00", wantErr: true},
		{name: "prose", in: "tomorrow at nine", wantErr: true},
		{name: "empty", in: "", wantErr: true},
		{name: "impossible day", in: "2026-02-30 09:00", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseScheduleFlex(tt.in)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, FormatSchedule(got))
		})
	}
}

func TestParseScheduleDelay(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    time.Duration
		wantErr string
	}{
		{name: "hours", in: "24h", want: 24 * time.Hour},
		{name: "minutes", in: "90m", want: 90 * time.Minute},
		{name: "seconds", in: "45s", want: 45 * time.Second},
		{name: "days", in: "3d", want: 72 * time.Hour},
		{name: "weeks", in: "2w", want: 336 * time.Hour},
		{name: "composite go units", in: "1h30m", want: 90 * time.Minute},
		{name: "composite with days", in: "1w2d3h", want: 219 * time.Hour},
		{name: "fractional days", in: "1.5d", want: 36 * time.Hour},
		{name: "half a day", in: ".5d", want: 12 * time.Hour},
		{name: "half a week", in: ".5w", want: 84 * time.Hour},
		{name: "exact decimal days", in: ".3d", want: 7*time.Hour + 12*time.Minute},
		{name: "exact decimal weeks", in: "0.57w", want: 95*time.Hour + 45*time.Minute + 36*time.Second},
		{name: "truncate below a nanosecond", in: ".29999999999999999999d", want: 7*time.Hour + 12*time.Minute - time.Nanosecond},
		{name: "day overflow", in: "106752d", wantErr: "such as"},
		{name: "composite fractions", in: "1h.5w.5d30m", want: 97*time.Hour + 30*time.Minute},
		{name: "missing digits", in: ".d", wantErr: "such as"},
		{name: "repeated decimal point", in: "1..5d", wantErr: "such as"},
		{name: "two fractions in one unit", in: "2h.5.5w", wantErr: "such as"},
		{name: "zero", in: "0s", wantErr: "positive duration"},
		{name: "negative", in: "-1h", wantErr: "positive duration"},
		{name: "prose", in: "24 hours", wantErr: "such as"},
		{name: "months are not a unit", in: "2mo", wantErr: "such as"},
		{name: "empty", in: "", wantErr: "such as"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseScheduleDelay(tt.in)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
