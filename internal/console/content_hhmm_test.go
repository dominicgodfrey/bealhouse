package console

import (
	"testing"
	"time"
)

// The settings screen and the policies page both write a time of day this way,
// zero-padded on the 24-hour clock, and the form field reads it back.
func TestATimeOfDayIsWrittenAsHoursAndMinutes(t *testing.T) {
	for _, tt := range []struct {
		at   time.Duration
		want string
	}{
		{15 * time.Hour, "15:00"},
		{11 * time.Hour, "11:00"},
		{9*time.Hour + 30*time.Minute, "09:30"},
		{0, "00:00"},
		{23*time.Hour + 59*time.Minute, "23:59"},
	} {
		if got := HHMM(tt.at.Microseconds()); got != tt.want {
			t.Errorf("HHMM(%v) = %q, want %q", tt.at, got, tt.want)
		}
	}
}
