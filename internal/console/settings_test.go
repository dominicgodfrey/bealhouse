package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/console"
)

// The booking-ahead limit stops where the date picker does (audit BOOK-6), and
// the tax rate is bounded to something a real rate could be (audit UX-1, where a
// box that turned "8.5" into 85 met a server that took anything under 100).
func TestSettingsRefuseALimitThePickerCannotShowAndAnImplausibleTaxRate(t *testing.T) {
	o, _ := ops(t)
	ctx := context.Background()

	current, err := o.Settings(ctx)
	if err != nil {
		t.Fatalf("loading settings: %v", err)
	}
	// The suite raises the local limit to 24 so it can book far ahead; start
	// from something the console itself would save.
	current.MaxAdvanceMonths = 6

	cases := []struct {
		name string
		edit func(*console.Settings)
		ok   bool
	}{
		{"twelve months", func(s *console.Settings) { s.MaxAdvanceMonths = console.MaxAdvanceMonths }, true},
		{"thirteen months", func(s *console.Settings) { s.MaxAdvanceMonths = console.MaxAdvanceMonths + 1 }, false},
		{"no months", func(s *console.Settings) { s.MaxAdvanceMonths = 0 }, false},
		{"8.5 percent", func(s *console.Settings) { s.TaxRateScaled = 8500 }, true},
		{"25 percent", func(s *console.Settings) { s.TaxRateScaled = 25000 }, true},
		{"85 percent", func(s *console.Settings) { s.TaxRateScaled = 85000 }, false},
		{"negative", func(s *console.Settings) { s.TaxRateScaled = -1 }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := current
			c.edit(&in)
			err := o.SaveSettings(ctx, in)
			if c.ok && err != nil {
				t.Errorf("refused: %v", err)
			}
			if !c.ok {
				refusal(t, err, "")
			}
		})
	}
}

// Each of these reached the database and came back as "something went wrong":
// a payment grace of zero, which the box's own minimum allowed and the
// table's CHECK refuses, and numbers too big for the columns, which wrapped
// round into ones the CHECKs then refused — or, for the hold, into a negative
// hold that nobody would have been told about (P3-OWNER-4).
func TestSettingsRefuseWhatTheTableWouldWithASentence(t *testing.T) {
	cases := []struct {
		name string
		edit func(*console.Settings)
	}{
		{"no payment grace", func(s *console.Settings) { s.PaymentGraceMinutes = 0 }},
		{"negative payment grace", func(s *console.Settings) { s.PaymentGraceMinutes = -5 }},
		{"a grace past the column", func(s *console.Settings) { s.PaymentGraceMinutes = 1 << 32 }},
		{"a hold past the column", func(s *console.Settings) { s.HoldTTLMinutes = 1<<32 + 15 }},
		{"a longest stay past the column", func(s *console.Settings) { s.MaxStayNights = 1<<32 + 1 }},
		{"a shortest stay past the column", func(s *console.Settings) {
			s.DefaultMinStay = 1<<32 + 2
			s.MaxStayNights = 1<<32 + 3
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Its own transaction each: a refusal that reached the database
			// would abort the one it ran in.
			o, _ := ops(t)
			ctx := context.Background()
			in, err := o.Settings(ctx)
			if err != nil {
				t.Fatalf("loading settings: %v", err)
			}
			in.MaxAdvanceMonths = 6
			c.edit(&in)
			refusal(t, o.SaveSettings(ctx, in), "")
		})
	}
}
