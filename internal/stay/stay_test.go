package stay

import "testing"

func TestRemainingNeverNegative(t *testing.T) {
	cases := []struct{ total, paid, want int64 }{
		{50000, 0, 50000},
		{50000, 25000, 25000},
		{50000, 50000, 0},
		{50000, 60000, 0}, // paid twice: nothing owed, never a credit
		{0, 0, 0},
	}
	for _, c := range cases {
		if got := Remaining(c.total, c.paid); got != c.want {
			t.Errorf("Remaining(%d, %d) = %d, want %d", c.total, c.paid, got, c.want)
		}
	}
}

func TestOwedIsZeroOnceTheStayIsOver(t *testing.T) {
	for _, s := range []string{Cancelled, Expired} {
		if got := Owed(s, 50000, 25000); got != 0 {
			t.Errorf("Owed(%q) = %d, want 0", s, got)
		}
	}
	for _, s := range []string{Pending, Confirmed} {
		if got := Owed(s, 50000, 25000); got != 25000 {
			t.Errorf("Owed(%q) = %d, want 25000", s, got)
		}
	}
}

func TestCollectableOnlyWhenNothingElseWillCollect(t *testing.T) {
	cases := []struct {
		name               string
		status             string
		total, paid        int64
		scheduled, refused bool
		want               bool
	}{
		{"phone booking, nothing paid", Confirmed, 50000, 0, false, false, true},
		{"T-7 charge still coming", Confirmed, 50000, 25000, true, false, false},
		{"T-7 charge refused", Confirmed, 50000, 25000, true, true, true},
		{"paid in full", Confirmed, 50000, 50000, false, false, false},
		{"pending hold", Pending, 50000, 0, false, false, false},
		{"cancelled", Cancelled, 50000, 0, false, false, false},
		{"expired", Expired, 50000, 0, false, false, false},
	}
	for _, c := range cases {
		if got := Collectable(c.status, c.total, c.paid, c.scheduled, c.refused); got != c.want {
			t.Errorf("%s: Collectable = %v, want %v", c.name, got, c.want)
		}
	}
}
