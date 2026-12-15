package pdf

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func stay() Confirmation {
	start := time.Date(2026, time.October, 9, 0, 0, 0, 0, time.UTC)
	return Confirmation{
		Code:     "BH-K4M27P",
		Guest:    "Ada Lovelace",
		RoomName: "Rose Chamber",
		Checkin:  start,
		Checkout: start.AddDate(0, 0, 3),
		Guests:   2,
		Nights: []Night{
			{Date: start, AmountCents: 24500},
			{Date: start.AddDate(0, 0, 1), AmountCents: 24500},
			{Date: start.AddDate(0, 0, 2), AmountCents: 28000},
		},
		TaxCents:        6545,
		TaxRatePercent:  "8.5",
		TotalCents:      83545,
		PaidCents:       41773,
		BalanceCents:    41772,
		BalanceChargeOn: start.AddDate(0, 0, -7),
	}
}

func rendered(t *testing.T, in Confirmation) []byte {
	t.Helper()
	out, err := Render(in)
	if err != nil {
		t.Fatalf("rendering: %v", err)
	}
	return out
}

func TestRenderProducesAPDF(t *testing.T) {
	out := rendered(t, stay())

	if !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Errorf("output does not start with a PDF header: %q", out[:min(8, len(out))])
	}
	if !bytes.Contains(out, []byte("%%EOF")) {
		t.Error("output has no PDF trailer")
	}
	if len(out) < 1000 {
		t.Errorf("output is %d bytes, which is too small to be the document", len(out))
	}
}

// The document renders for a stay with nothing in it rather than panicking on a
// nil slice or a zero date. It is reached from a URL, so the shapes it can be
// asked for are not all ones a booking produces.
func TestRenderSurvivesAnEmptyStay(t *testing.T) {
	out := rendered(t, Confirmation{Code: "BH-EMPTY"})
	if !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Error("an empty confirmation did not produce a PDF")
	}
}

// Names outside ASCII must reach the page as themselves.
//
// This is asserted on the encoder rather than on the rendered bytes, and that is
// the point of the test rather than a shortcut. The first version checked only
// that raw UTF-8 did *not* appear in the output — which passed while fpdf's own
// translator, unable to find its map file, was quietly replacing every accented
// character with a full stop. "Émilie du Châtelet" printed as ".milie du
// Ch.telet" on a document with her name at the top, and the test was happy.
// Asserting the bytes that must come out is the only version that fails.
func TestAnAccentedNameSurvivesEncoding(t *testing.T) {
	cases := []struct {
		in   string
		want []byte
	}{
		{"Émilie du Châtelet", []byte{0xC9, 'm', 'i', 'l', 'i', 'e', ' ', 'd', 'u', ' ', 'C', 'h', 0xE2, 't', 'e', 'l', 'e', 't'}},
		{"·", []byte{0xB7}},
		{"Ada Lovelace", []byte("Ada Lovelace")},

		// Outside cp1252 entirely. A visible "?" rather than a full stop, which
		// reads as a typo, or a dropped character, which reads as a wrong name.
		{"Ada 日本", []byte("Ada ??")},
	}

	for _, c := range cases {
		if got := cp1252(c.in); got != string(c.want) {
			t.Errorf("cp1252(%q) = % x, want % x", c.in, got, c.want)
		}
	}
}

// And the document still renders with one in it.
func TestAnAccentedNameDoesNotBreakTheDocument(t *testing.T) {
	in := stay()
	in.Guest = "Émilie du Châtelet"

	out := rendered(t, in)

	if !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Error("an accented name broke the document")
	}
	// The raw UTF-8 must not survive: that is the other failure, mojibake.
	if bytes.Contains(out, []byte("Châtelet")) {
		t.Error("the name reached the page as raw UTF-8 rather than cp1252")
	}
}

// The two payment states are genuinely different documents, not the same one
// with a different number: a stay paid in full says so and promises no charge.
func TestPaidInFullAndBalanceOutstandingDiffer(t *testing.T) {
	outstanding := stay()

	full := stay()
	full.PaidCents = full.TotalCents
	full.BalanceCents = 0
	full.BalanceChargeOn = time.Time{}

	if bytes.Equal(rendered(t, outstanding), rendered(t, full)) {
		t.Error("a stay paid in full renders identically to one with a balance due")
	}
}

func TestMoneyAndDatesReadTheWayTheEmailDoes(t *testing.T) {
	if got := money(88970); got != "$889.70" {
		t.Errorf("money(88970) = %q", got)
	}
	if got := money(0); got != "$0.00" {
		t.Errorf("money(0) = %q", got)
	}
	if got := day(time.Date(2026, time.October, 9, 0, 0, 0, 0, time.UTC)); !strings.HasPrefix(got, "Friday") {
		t.Errorf("day() = %q, want the weekday spelled out", got)
	}
}

func TestPlural(t *testing.T) {
	if got := plural(1, "guest", "guests"); got != "1 guest" {
		t.Errorf("plural(1) = %q", got)
	}
	if got := plural(2, "guest", "guests"); got != "2 guests" {
		t.Errorf("plural(2) = %q", got)
	}
}

// pageText renders uncompressed, so the words on the page can be searched for.
// MultiCell wraps long sentences, so assert on fragments shorter than a line.
func pageText(t *testing.T, in Confirmation) string {
	t.Helper()
	compress = false
	t.Cleanup(func() { compress = true })
	return string(rendered(t, in))
}

// The balance sentence says what the email, the held page and the policies
// say: the date, 12pm Eastern, seven days out. It once promised a day-before
// email that no longer exists (EMAIL-1).
func TestTheBalanceNoteMatchesTheChargePolicy(t *testing.T) {
	text := pageText(t, stay())

	for _, want := range []string{"12pm Eastern time", "before you arrive", "Friday, October 2, 2026"} {
		if !strings.Contains(text, want) {
			t.Errorf("the document does not say %q", want)
		}
	}
	if strings.Contains(text, "day before") {
		t.Error("the document still promises a day-before email")
	}
}

// A cancelled booking's document is a cancellation record and says nothing
// about a balance coming off the card (UX-2).
func TestACancelledBookingIsARecordNotAPromise(t *testing.T) {
	in := stay()
	in.Cancelled = true
	text := pageText(t, in)

	if !strings.Contains(text, "Cancellation record") {
		t.Error("the document is not titled as a cancellation record")
	}
	if strings.Contains(text, "Booking confirmation") {
		t.Error("a cancelled booking is still titled a confirmation")
	}
	// Nor does it send the guest to the cancellation email for a figure: a
	// stay cancelled with nothing to refund gets an email with no figure in it.
	for _, bad := range []string{"charged automatically", "12pm Eastern", "Balance", "gives the amount"} {
		if strings.Contains(text, bad) {
			t.Errorf("a cancelled booking's document says %q", bad)
		}
	}
}

// A balance with no charge coming — refused at T-7, or a stay booked by
// telephone — says how it gets paid rather than naming a date.
func TestABalanceWithNoChargeComingSaysHowItIsPaid(t *testing.T) {
	refused := stay()
	refused.BalanceChargeOn = time.Time{}
	refused.BalanceRefused = true

	phone := stay()
	phone.PaidCents = 0
	phone.BalanceCents = phone.TotalCents
	phone.BalanceChargeOn = time.Time{}

	for name, c := range map[string]struct {
		in   Confirmation
		want string
	}{
		"refused": {refused, "could not take the balance"},
		"phone":   {phone, "we will be in touch about it"},
	} {
		t.Run(name, func(t *testing.T) {
			text := pageText(t, c.in)
			if !strings.Contains(text, c.want) {
				t.Errorf("the document does not say %q", c.want)
			}
			if strings.Contains(text, "charged automatically") {
				t.Error("the document promises an automatic charge")
			}
		})
	}
}

// A stay booked by telephone with nothing paid owes its total, not a balance:
// the email says "the total of", and the document beside it must not call it
// the balance of a payment the guest never made.
func TestNothingPaidIsTheTotalNotTheBalance(t *testing.T) {
	phone := stay()
	phone.PaidCents = 0
	phone.BalanceCents = phone.TotalCents
	phone.BalanceChargeOn = time.Time{}

	text := pageText(t, phone)
	if !strings.Contains(text, "The total is still to pay") {
		t.Error("the document does not say the total is still to pay")
	}
	if strings.Contains(text, "Balance") || strings.Contains(text, "The balance") {
		t.Error("the document calls an unpaid total a balance")
	}
}
