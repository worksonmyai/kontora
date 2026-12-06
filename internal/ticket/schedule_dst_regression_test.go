package ticket

import (
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBugHuntQ1ScheduleWallTime(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	for _, tc := range []struct{ input, want string }{
		{"2027-03-28 02:30", ""},
		{"2027-03-28T02:30:25", ""},
		{"2027-03-28 1:59", "2027-03-28T00:59:00Z"},
		{"2027-03-28T03:00", "2027-03-28T01:00:00Z"},
		{"2027-03-28T02:30:00+01:00", "2027-03-28T01:30:00Z"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			at, err := parseScheduleFlex(tc.input, loc)
			if tc.want == "" {
				require.ErrorContains(t, err, "does not exist in Europe/Berlin")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, FormatSchedule(at))
		})
	}
}
