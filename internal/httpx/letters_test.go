package httpx

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/encoding/charmap"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/email"
	"bealhouse/internal/payments"
	"bealhouse/internal/testdb"
)

// Everything the inn writes about a stay, read against the stay.
//
// Each case below takes one booking through real steps (the hold, the webhook's
// payment, the T-7 job, the console, the refund job). After every step the mail
// it queued is sent through the real sender, and the guest's PDF is rendered,
// and both are held to what the database says at that moment:
//
//   - every row of a panel ("Outstanding: $217.00") is that column's figure;
//   - every amount and every date anywhere is one the stay has;
//   - every sentence in `claims` appears only when it is true of the stay;
//   - a sentence with money in it that no claim covers fails, so new copy has
//     to say here when it may be sent.
//
// What is true is worked out here from the rows with plain SQL, never through
// stay, pricing or email's payload builders, which are what is being checked.

// stayFacts is one stay as the database has it.
type stayFacts struct {
	code, status, guest, room string
	arrive, leave, chargeOn   time.Time // chargeOn is zero with no charge scheduled
	nights                    int

	subtotal, tax, total, paid int64
	payments, returned         []int64 // each payment taken; each refund sent
	lastSent                   int64   // what the latest refund request sent, all of it
	failedRefunds              []int64
	promised                   int64 // refunds queued and not sent, 0 for "everything held"
	refused, taken             bool  // the card refused the balance; somebody else has the room
}

// owed is what is left to pay, on a stay still going ahead.
func (f stayFacts) owed() int64 {
	if f.status != "confirmed" && f.status != "pending" {
		return 0
	}
	return max(f.total-f.paid, 0)
}

func (f stayFacts) returning() bool { return len(f.returned) > 0 || f.promised > 0 }

func (f stayFacts) lastPayment() int64 {
	if len(f.payments) == 0 {
		return 0
	}
	return f.payments[len(f.payments)-1]
}

func innToday() time.Time { return civil.Today() }

// scheduled reports whether a saved card will be charged on a day still to come.
func (f stayFacts) scheduled() bool {
	return !f.chargeOn.IsZero() && !f.refused && !f.chargeOn.Before(innToday()) && f.owed() > 0
}

// claims is every sentence, or the telling part of one, that is only sometimes
// true, and when it is. Checked against the emails' text and the PDF's.
var claims = []struct {
	says string
	when func(stayFacts) bool
}{
	// What is owed.
	{"paid in full", func(f stayFacts) bool { return f.status == "confirmed" && f.owed() == 0 }},
	{"There is nothing further to pay", func(f stayFacts) bool { return f.owed() == 0 }},
	{"still to pay", func(f stayFacts) bool { return f.owed() > 0 && !f.scheduled() }},
	{"The total of", func(f stayFacts) bool { return f.owed() == f.total }},
	{"The total is still to pay", func(f stayFacts) bool { return f.owed() == f.total }},
	{"The balance of", func(f stayFacts) bool { return f.owed() > 0 && f.paid > 0 }},
	{"The balance is still to pay", func(f stayFacts) bool { return f.owed() > 0 && f.paid > 0 }},
	{"we will be in touch about it", func(f stayFacts) bool { return f.owed() > 0 && !f.scheduled() }},
	{"charged automatically", stayFacts.scheduled},
	{"at 12pm Eastern time, seven days before you arrive", func(f stayFacts) bool {
		return f.scheduled() && f.chargeOn.Equal(f.arrive.AddDate(0, 0, -7))
	}},
	{"is still open", func(f stayFacts) bool { return f.owed() > 0 }},
	{"There is no need to do anything on your way out", func(f stayFacts) bool { return f.owed() == 0 }},
	{"This is simply the bill", func(f stayFacts) bool { return f.owed() > 0 && f.chargeOn.IsZero() }},
	{"Nothing has been paid yet", func(f stayFacts) bool { return f.paid == 0 }},
	{"A booking has just been paid for", func(f stayFacts) bool { return f.paid > 0 }},
	{"We have received", func(f stayFacts) bool { return f.paid > 0 }},

	// The card.
	{"the payment was declined", func(f stayFacts) bool { return f.refused && f.owed() > 0 }},
	{"We could not take the balance", func(f stayFacts) bool { return f.refused && f.owed() > 0 }},
	{"We were not able to take the rest", func(f stayFacts) bool { return f.refused && f.owed() > 0 }},
	{"could not be taken from the card on file", func(f stayFacts) bool { return f.refused && f.owed() > 0 }},

	// Whether the stay is on.
	{"Your room is booked", func(f stayFacts) bool { return f.status == "confirmed" }},
	{"Your room is still yours", func(f stayFacts) bool { return f.status == "confirmed" }},
	{"Your booking stands", func(f stayFacts) bool { return f.status == "confirmed" }},
	{"Your room is held in your name", func(f stayFacts) bool { return f.status == "confirmed" }},
	{"The stay is still booked", func(f stayFacts) bool { return f.status == "confirmed" }},
	{"Booking confirmation", func(f stayFacts) bool { return f.status == "confirmed" }},
	{"booking has been cancelled", func(f stayFacts) bool { return f.status == "cancelled" }},
	{"This booking was cancelled", func(f stayFacts) bool { return f.status == "cancelled" }},
	{"Nothing else about your cancellation has changed", func(f stayFacts) bool { return f.status == "cancelled" }},
	{"sorry not to be seeing you this time", func(f stayFacts) bool { return f.status == "cancelled" && !f.taken }},
	{"the room was no longer free", func(f stayFacts) bool { return f.status == "cancelled" && f.taken }},

	// When it is.
	{"look forward to seeing you on", func(f stayFacts) bool { return !f.arrive.Before(innToday()) }},
	{"on arrival", func(f stayFacts) bool { return !f.arrive.Before(innToday()) }},
	{"today. ", func(f stayFacts) bool { return f.leave.Equal(innToday()) }},
	{"enjoyed your night with us", func(f stayFacts) bool { return f.nights == 1 }},
	{fmt.Sprint(" nights with us"), func(f stayFacts) bool { return f.nights > 1 }},

	// Money going back.
	{"We are returning", stayFacts.returning},
	{"We have sent", stayFacts.returning},
	{"Any refund due goes back", func(f stayFacts) bool { return f.status == "cancelled" }},
	{"reached us after your booking had been cancelled", func(f stayFacts) bool {
		return f.status == "cancelled" && f.promised == f.lastPayment()
	}},
	{"did not reach the guest's card", func(f stayFacts) bool { return len(f.failedRefunds) > 0 }},
}

// figures is every sum named inside a sentence, and which one it has to be.
var figures = []struct {
	says *regexp.Regexp
	is   func(stayFacts) int64
}{
	{regexp.MustCompile(`(?:The balance of|The total of|the remaining|Your balance of|Pay) (\$[\d,.]*\d)`), stayFacts.owed},
	{regexp.MustCompile(`(?:We have received|A payment of) (\$[\d,.]*\d)`), stayFacts.lastPayment},
	{regexp.MustCompile(`We are returning (?:the full )?(\$[\d,.]*\d)`), func(f stayFacts) int64 { return f.promised }},
	{regexp.MustCompile(`We have sent (\$[\d,.]*\d)`), func(f stayFacts) int64 { return f.lastSent }},
}

// rows is what each labelled row, in a panel or on the PDF, has to say. The
// letter it is in decides the ones about this message's own money.
func (f stayFacts) rows(letter string) map[string]string {
	out := map[string]string{
		"Reference": f.code, "Room": f.room, "Guest": f.guest,
		"Arriving": email.Day(f.arrive), "Leaving": email.Day(f.leave),
		"Nights":             strconv.Itoa(f.nights),
		"Total for the stay": email.Money(f.total), "Outstanding": email.Money(f.owed()),
		"Paid today": email.Money(f.lastPayment()), "Taken today": email.Money(f.lastPayment()),
	}
	if letter == email.OwnerRefundFailed {
		out["Refund"] = email.Money(f.failedRefunds[len(f.failedRefunds)-1])
		out["Amount"] = out["Refund"]
	}
	return out
}

// amounts is every sum of money a letter about this stay may name.
func (f stayFacts) amounts() map[string]bool {
	out := map[string]bool{}
	add := func(cents ...int64) {
		for _, c := range cents {
			out[email.Money(c)] = true
		}
	}
	add(f.total, f.paid, f.owed(), f.promised)
	add(f.payments...)
	add(f.returned...)
	add(f.lastSent)
	add(f.failedRefunds...)
	delete(out, email.Money(0))
	return out
}

var (
	moneyIn   = regexp.MustCompile(`-?\$[\d,]*\.?\d*\d`)
	dateIn    = regexp.MustCompile(`(?:Mon|Tues|Wednes|Thurs|Fri|Satur|Sun)day, [A-Z][a-z]+ \d{1,2}, \d{4}`)
	leftovers = []string{"{{", "<no value>", "%!", "&amp;", "&#", "&lt;", "<nil>", "undefined", "map["}
	markup    = regexp.MustCompile(`(?s)<head.*?</head>|<!--.*?-->|<[^>]+>`)
)

func words(s string) string { return strings.Join(strings.Fields(s), " ") }

// unnamed is a text without the guest's name, which may hold anything.
func (f stayFacts) unnamed(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, f.guest, "GUEST"), words(f.guest), "GUEST")
}

// holds checks one text against the facts: its claims, its money, its dates.
func (f stayFacts) holds(t *testing.T, what, text string) {
	t.Helper()
	text = f.unnamed(text)
	for _, c := range claims {
		if strings.Contains(text+" ", c.says) && !c.when(f) {
			t.Errorf("%s says %q, and it is not so.\nThe stay: %+v\nThe text: %s", what, c.says, f, text)
		}
	}
	for _, s := range figures {
		for _, m := range s.says.FindAllStringSubmatch(text, -1) {
			if right := email.Money(s.is(f)); m[1] != right {
				t.Errorf("%s says %q, and the figure is %s", what, m[0], right)
			}
		}
	}
	known := f.amounts()
	for _, m := range moneyIn.FindAllString(text, -1) {
		if !known[m] {
			t.Errorf("%s names %s, which is no figure this stay has (%v)", what, m, known)
		}
	}
	for _, d := range dateIn.FindAllString(text, -1) {
		if d != email.Day(f.arrive) && d != email.Day(f.leave) && d != email.Day(f.chargeOn) {
			t.Errorf("%s names %s, which is no date of this stay's", what, d)
		}
	}
	for _, l := range leftovers {
		if strings.Contains(text, l) {
			t.Errorf("%s has %q left in it: %s", what, l, text)
		}
	}
}

// posted is one message that went out.
type posted struct {
	template, to string
	msg          email.Message
}

func (p *posted) Send(_ context.Context, to string, msg email.Message) error {
	p.to, p.msg = to, msg
	return nil
}

func (p posted) check(t *testing.T, f stayFacts) {
	t.Helper()
	text := words(p.msg.Text)
	f.holds(t, p.template+"'s subject", p.msg.Subject)
	f.holds(t, p.template, text)

	if seen := words(seenIn(p.msg.HTML)); strings.Join(moneyIn.FindAllString(seen, -1), " ") !=
		strings.Join(moneyIn.FindAllString(text, -1), " ") {
		t.Errorf("%s: the plain text and the HTML name different money:\n%s\n%s", p.template, text, seen)
	}

	want, panel := f.rows(p.template), 0
	for _, line := range strings.Split(p.msg.Text, "\n") {
		label, value, ok := strings.Cut(line, ": ")
		if !ok || strings.Contains(label, ".") {
			continue
		}
		if right, known := want[label]; known {
			panel++
			if words(value) != words(right) {
				t.Errorf("%s: the row %q says %q, want %q", p.template, label, value, right)
			}
			continue
		}
		if moneyIn.MatchString(value) {
			t.Errorf("%s: a row nobody checks, %q", p.template, line)
		}
	}
	if panel == 0 && p.template != email.CheckoutReminder {
		t.Errorf("%s: no panel was found in it:\n%s", p.template, p.msg.Text)
	}

	// A sentence with money in it has to be one a claim covers.
	for _, para := range strings.Split(p.msg.Text, "\n\n") {
		para = f.unnamed(words(para))
		if !moneyIn.MatchString(para) || strings.Contains(para, "Reference: ") || strings.HasPrefix(para, "Pay $") {
			continue
		}
		covered := strings.Contains(para, "We tried to take the remaining")
		for _, c := range claims {
			covered = covered || strings.Contains(para, c.says)
		}
		if !covered {
			t.Errorf("%s: nothing here says when this may be sent: %q", p.template, para)
		}
	}
	if !strings.HasPrefix(p.template, "owner_") && !strings.Contains(text, "Dear "+words(f.guest)+",") {
		t.Errorf("%s: does not greet %q: %s", p.template, f.guest, text)
	}
}

func seenIn(s string) string {
	s = markup.ReplaceAllString(s, " ")
	for from, to := range map[string]string{"&#39;": "'", "&#34;": `"`, "&lt;": "<", "&gt;": ">", "&middot;": "·"} {
		s = strings.ReplaceAll(s, from, to)
	}
	return strings.ReplaceAll(s, "&amp;", "&")
}

// till is a card processor that does as it is told.
type till struct {
	refusal error // what the T-7 charge answers, nil for paid
	n       int
}

func (g *till) CreateIntent(context.Context, payments.IntentRequest) (payments.Intent, error) {
	return payments.Intent{}, errors.New("not used here")
}

func (g *till) ChargeOffSession(_ context.Context, in payments.OffSessionRequest) (payments.Intent, error) {
	return payments.Intent{ID: "pi_t7_" + in.BookingCode}, g.refusal
}

func (g *till) Refund(_ context.Context, in payments.RefundRequest) (string, error) {
	g.n++
	return fmt.Sprintf("re_%s_%d", in.BookingCode, g.n), nil
}

const innAddress = "owner@example.test"

// desk is one booking and everybody who acts on it.
type desk struct {
	t     *testing.T
	ctx   context.Context
	tx    pgx.Tx
	q     *db.Queries
	gw    *till
	links *booking.Links
	mail  *email.Renderer
	ops   *console.Ops

	name string
	made booking.Booking
	sent []string // the templates sent, in order

	lettersOnly bool // leave the PDF out from here on
}

func openDesk(t *testing.T, name string) *desk {
	t.Helper()
	pool := testdb.Connect(t)
	// Runs the T-7 and departure scans, which are over the whole database.
	testdb.Exclusive(t, pool)
	tx := testdb.Tx(t, pool)
	d := &desk{t: t, ctx: context.Background(), tx: tx, q: db.New(tx), gw: &till{},
		links: booking.NewLinks(linkSecret), name: name}
	// Letters this test did not cause are not its business.
	d.exec("DELETE FROM jobs")
	var err error
	if d.mail, err = email.New(email.Brand{SiteURL: "https://example.test"}, d.q); err != nil {
		t.Fatalf("building the renderer: %v", err)
	}
	d.ops = console.New(tx, nil, console.Letterhead{
		OwnerEmail: innAddress, SiteURL: "https://example.test",
		ManageURL: d.manageURL,
		PayLink: func(code string, until time.Time) string {
			return d.links.PayURL("https://example.test", code, until)
		},
	}, console.Processor{Gateway: d.gw})
	return d
}

func (d *desk) manageURL(code string, until time.Time) string {
	return d.links.URL("https://example.test", code, until)
}

func (d *desk) exec(sql string, args ...any) {
	d.t.Helper()
	if _, err := d.tx.Exec(d.ctx, sql, args...); err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
}

func (d *desk) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}

const theRoom = "rose-chamber"

// hold is the guest on the website.
func (d *desk) hold(in, nights int) {
	d.t.Helper()
	made, err := booking.Create(d.ctx, d.tx, booking.Request{
		RoomSlug: theRoom, Guests: 2,
		Checkin: civil.AddDays(innToday(), in), Checkout: civil.AddDays(innToday(), in+nights),
		Guest:            booking.Guest{Name: d.name, Email: "ada@example.com", Phone: "603-555-0100"},
		AcceptedPolicies: true,
	})
	d.must(err)
	d.made = made
}

// phone is the owner taking the booking.
func (d *desk) phone(in, nights int, payment string) {
	d.t.Helper()
	made, err := d.ops.CreateBooking(d.ctx, console.ManualBooking{
		RoomSlug: theRoom, Guests: 2, Payment: payment,
		Checkin:  civil.AddDays(innToday(), in).Format(time.DateOnly),
		Checkout: civil.AddDays(innToday(), in+nights).Format(time.DateOnly),
		Name:     d.name, Email: "ada@example.com", Phone: "603-555-0100",
	})
	d.must(err)
	d.made = made
	d.read()
}

func (d *desk) charge(id, kind string, cents int64) {
	d.t.Helper()
	_, err := payments.RecordCharge(d.ctx, d.tx, payments.Charge{
		BookingCode: d.made.Code, StripeID: id + d.made.Code, Kind: kind, AmountCents: cents,
		CustomerID: "cus_1", PaymentMethodID: "pm_1",
		OwnerEmail: innAddress, ManageURL: d.manageURL,
	})
	d.must(err)
	d.read()
}

// book is a website stay, held and paid for as it asks.
func (d *desk) book(in, nights int) {
	d.t.Helper()
	d.hold(in, nights)
	kind := payments.KindDeposit
	if d.made.ChargeNowCents == d.made.Quote.TotalCents {
		kind = payments.KindFull
	}
	d.charge("pi_first_", kind, d.made.ChargeNowCents)
}

func (d *desk) payBalance(id string) { d.charge(id, payments.KindBalance, d.made.Quote.BalanceCents) }
func (d *desk) payAll(id string)     { d.charge(id, payments.KindBalance, d.made.Quote.TotalCents) }

// move is the calendar going by: the same stay, now this many days off.
func (d *desk) move(in int) {
	d.t.Helper()
	nights := d.made.Nights
	args := []any{d.made.Code, civil.AddDays(innToday(), in), civil.AddDays(innToday(), in+nights)}
	d.exec(`UPDATE room_occupancy o SET during = daterange($2::date, $3::date)
		FROM bookings b WHERE b.id = o.booking_id AND b.code = $1`, args...)
	d.exec(`UPDATE booking_rooms br SET checkin = $2, checkout = $3
		FROM bookings b WHERE b.id = br.booking_id AND b.code = $1`, args...)
	d.exec(`UPDATE bookings SET checkin = $2, checkout = $3,
		balance_charge_at = CASE WHEN balance_charge_at IS NOT NULL THEN $2::date - 7 END
		WHERE code = $1`, args...)
	d.read()
}

// t7 runs the balance charge as it runs at noon on the day.
func (d *desk) t7(refusal error) {
	d.t.Helper()
	d.gw.refusal = refusal
	d.move(7)
	if _, err := payments.ChargeBalances(d.ctx, d.q, d.tx, d.gw, innToday()); err != nil {
		d.t.Fatalf("the T-7 job: %v", err)
	}
	d.read()
}

func (d *desk) cancel() payments.Cancellation {
	d.t.Helper()
	done, err := payments.Cancel(d.ctx, d.tx, d.made.Code, innToday())
	d.must(err)
	d.read()
	return done
}

func (d *desk) refund(cents int64) {
	d.t.Helper()
	d.must(d.ops.Refund(d.ctx, d.made.Code, cents))
	d.read()
	d.runRefunds()
}

// runRefunds sends what is queued to go back, one request at a time.
func (d *desk) runRefunds() {
	d.t.Helper()
	for id, payload := range d.jobs(payments.RefundJobKind) {
		d.must(payments.RefundJob(d.tx, d.gw)(d.ctx, payload))
		d.exec("DELETE FROM jobs WHERE id = $1", id)
	}
	d.read()
}

func (d *desk) leaveToday() {
	d.t.Helper()
	d.move(-d.made.Nights)
	if n, err := booking.SendCheckoutEmails(d.ctx, d.q, d.tx, innToday()); err != nil || n != 1 {
		d.t.Fatalf("the departure scan wrote to %d guests: %v", n, err)
	}
	d.read()
}

func (d *desk) jobs(kind string) map[int64][]byte {
	d.t.Helper()
	rows, err := d.tx.Query(d.ctx, "SELECT id, payload FROM jobs WHERE kind = $1", kind)
	d.must(err)
	defer rows.Close()
	out := map[int64][]byte{}
	for rows.Next() {
		var id int64
		var payload []byte
		d.must(rows.Scan(&id, &payload))
		out[id] = payload
	}
	return out
}

func (d *desk) facts() stayFacts {
	d.t.Helper()
	f := stayFacts{code: d.made.Code, guest: d.name}
	var charge *time.Time
	d.must(d.tx.QueryRow(d.ctx, `
		SELECT b.status, r.name, b.checkin, b.checkout, b.checkout - b.checkin, b.balance_charge_at,
		       b.room_subtotal_cents, b.tax_cents, b.total_cents, b.balance_charge_failed_at IS NOT NULL,
		       EXISTS (SELECT 1 FROM room_occupancy o WHERE o.room_id = br.room_id
		         AND o.booking_id <> b.id AND o.during && daterange(b.checkin, b.checkout))
		FROM bookings b JOIN booking_rooms br ON br.booking_id = b.id JOIN rooms r ON r.id = br.room_id
		WHERE b.code = $1`, f.code).Scan(&f.status, &f.room, &f.arrive, &f.leave, &f.nights, &charge,
		&f.subtotal, &f.tax, &f.total, &f.refused, &f.taken))
	if charge != nil {
		f.chargeOn = *charge
	}
	rows, err := d.tx.Query(d.ctx, `
		SELECT p.kind, p.status, p.amount_cents, coalesce(p.refund_request, '')
		FROM payments p JOIN bookings b ON b.id = p.booking_id
		WHERE b.code = $1 ORDER BY p.id`, f.code)
	d.must(err)
	defer rows.Close()
	var latest string
	for rows.Next() {
		var kind, status, request string
		var cents int64
		d.must(rows.Scan(&kind, &status, &cents, &request))
		switch {
		case kind == "refund" && status == "failed":
			f.failedRefunds = append(f.failedRefunds, cents)
		case kind == "refund":
			f.returned = append(f.returned, cents)
			if request != latest {
				latest, f.lastSent = request, 0
			}
			f.lastSent += cents
		case status == "succeeded":
			f.payments = append(f.payments, cents)
			f.paid += cents
		}
	}
	rows.Close()
	var everything bool
	d.must(d.tx.QueryRow(d.ctx, `
		SELECT coalesce(sum((payload->>'amountCents')::bigint), 0),
		       coalesce(bool_or(payload->>'amountCents' IS NULL), false)
		FROM jobs WHERE kind = $1 AND payload->>'code' = $2`,
		payments.RefundJobKind, f.code).Scan(&f.promised, &everything))
	if everything {
		f.promised = f.paid
	}
	return f
}

// read sends the mail queued so far and checks it, and the PDF, against the
// stay as it now is.
func (d *desk) read() {
	d.t.Helper()
	f := d.facts()

	rows, err := d.tx.Query(d.ctx, `SELECT payload->>'template', payload FROM jobs
		WHERE kind = $1 ORDER BY id`, email.JobKind)
	d.must(err)
	type letter struct {
		template string
		payload  []byte
	}
	var queued []letter
	for rows.Next() {
		var l letter
		d.must(rows.Scan(&l.template, &l.payload))
		queued = append(queued, l)
	}
	rows.Close()
	d.exec("DELETE FROM jobs WHERE kind = $1", email.JobKind)
	for _, l := range queued {
		p := &posted{template: l.template}
		d.must(d.mail.Handler(p)(d.ctx, l.payload))
		if p.to == "" {
			d.t.Errorf("%s was dropped rather than sent", l.template)
			continue
		}
		d.sent = append(d.sent, l.template)
		if owner := strings.HasPrefix(l.template, "owner_"); owner != (p.to == innAddress) {
			d.t.Errorf("%s went to %s", l.template, p.to)
		}
		p.check(d.t, f)
	}
	if !d.lettersOnly {
		d.readPDF(f)
	}
}

func (d *desk) readPDF(f stayFacts) {
	d.t.Helper()
	token := d.links.Sign(f.code, time.Now().Add(time.Hour))
	rec := call(d.t, confirmationPDF(d.q, d.links), http.MethodGet, f.code, token)
	if rec.Code != http.StatusOK {
		d.t.Fatalf("the PDF answered %d: %s", rec.Code, rec.Body)
	}
	lines := pdfLines(d.t, rec.Body.Bytes())

	// The built-in fonts have the Western alphabet and nothing past it.
	printed := f
	printed.guest = strings.Map(func(r rune) rune {
		if _, ok := charmap.Windows1252.EncodeRune(r); !ok {
			return '?'
		}
		return r
	}, f.guest)

	// Label and value are two strings, one after the other.
	at := func(label string) string {
		for i, l := range lines {
			if l == label && i+1 < len(lines) {
				return lines[i+1]
			}
		}
		return ""
	}
	last := func(label string) string {
		got := ""
		for i, l := range lines {
			if l == label && i+1 < len(lines) {
				got = lines[i+1]
			}
		}
		return got
	}
	want := map[string]string{
		"Guest": printed.guest, "Arriving": email.Day(f.arrive), "Departing": email.Day(f.leave),
		"Nights": strconv.Itoa(f.nights), "Party": "2 guests", "Total": email.Money(f.total),
	}
	kept := min(f.paid, f.total) // a second payment is going back and is not the stay's
	switch {
	case f.status == "cancelled":
		want["Status"], want["Paid before cancelling"] = "Cancelled", email.Money(kept)
	case f.owed() == 0:
		want["Paid"], want["Outstanding"] = email.Money(kept), email.Money(0)
	case f.paid == 0:
		want["Paid"], want["To pay"] = email.Money(0), email.Money(f.total)
	default:
		want["Paid"], want["Balance"] = email.Money(kept), email.Money(f.owed())
	}
	for label, right := range want {
		if got := at(label); got != right {
			d.t.Errorf("the PDF's %q is %q, want %q", label, got, right)
		}
	}
	if at("Room") != f.room || last("Room") != email.Money(f.subtotal) {
		d.t.Errorf("the PDF's room is %q at %q, want %q at %s", at("Room"), last("Room"), f.room, email.Money(f.subtotal))
	}

	// One priced line a night, and they come to the room's price.
	var nights int
	var sum int64
	for i := 0; i+1 < len(lines); i++ {
		if dateIn.FindString(lines[i]) == lines[i] && strings.HasPrefix(lines[i+1], "$") {
			if on := email.Day(f.arrive.AddDate(0, 0, nights)); lines[i] != on {
				d.t.Errorf("the PDF's night %d is %s, want %s", nights+1, lines[i], on)
			}
			nights++
			sum += cents(d.t, lines[i+1])
		}
	}
	if nights != f.nights || sum != f.subtotal {
		d.t.Errorf("the PDF prices %d nights at %s, want %d at %s",
			nights, email.Money(sum), f.nights, email.Money(f.subtotal))
	}

	// The sentences, less the table of nights.
	text := words(strings.Join(lines, " "))
	if i := strings.Index(text, " Payment "); i >= 0 {
		text = text[i:]
	}
	for _, c := range claims {
		if strings.Contains(text+" ", c.says) && !c.when(f) {
			d.t.Errorf("the PDF says %q, and it is not so.\nThe stay: %+v\nThe text: %s", c.says, f, text)
		}
	}
	for _, on := range dateIn.FindAllString(text, -1) {
		if on != email.Day(f.chargeOn) {
			d.t.Errorf("the PDF's payment section names %s, want the charge date", on)
		}
	}
}

func cents(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(strings.NewReplacer("$", "", ",", "", ".", "").Replace(s), 10, 64)
	if err != nil {
		t.Fatalf("%q is not money", s)
	}
	return n
}

var (
	pdfStream = regexp.MustCompile(`(?s)/Length (\d+)>>\s*stream\r?\n`)
	pdfText   = regexp.MustCompile(`(?s)\(((?:[^()\\]|\\.)*)\) ?Tj`)
	pdfEscape = regexp.MustCompile(`(?s)\\(.)`)
)

// pdfLines reads a document's text back out of it, in the order it was drawn.
func pdfLines(t *testing.T, doc []byte) []string {
	t.Helper()
	var out []string
	for _, at := range pdfStream.FindAllSubmatchIndex(doc, -1) {
		n, _ := strconv.Atoi(string(doc[at[2]:at[3]]))
		z, err := zlib.NewReader(bytes.NewReader(doc[at[1] : at[1]+n]))
		if err != nil {
			continue // not a page
		}
		page, err := io.ReadAll(z)
		if err != nil {
			t.Fatalf("reading the PDF: %v", err)
		}
		for _, m := range pdfText.FindAllSubmatch(page, -1) {
			raw := pdfEscape.ReplaceAllFunc(m[1], func(e []byte) []byte {
				if e[1] == 'r' {
					return []byte{'\r'}
				}
				return e[1:]
			})
			s, err := charmap.Windows1252.NewDecoder().Bytes(raw)
			if err != nil {
				t.Fatalf("decoding the PDF's text: %v", err)
			}
			out = append(out, strings.TrimSpace(string(s)))
		}
	}
	if len(out) == 0 {
		t.Fatal("no text was found in the PDF")
	}
	return out
}

const far = stayStart + 40 // this file's stretch of the package's calendar

func TestEveryLetterAgreesWithTheStayItIsAbout(t *testing.T) {
	declined := &payments.Declined{IntentID: "pi_no", Reason: "your card was declined"}
	const (
		confirmation, ownerCopy = email.BookingConfirmation, email.OwnerNotification
		receipt, refusal        = email.BalanceReceipt, email.BalanceFailed
		cancelled, bill         = email.CancellationRefund, email.PaymentRequest
		refundSent, goodbye     = email.RefundSent, email.CheckoutReminder
	)
	for _, c := range []struct {
		name string
		do   func(d *desk)
		want []string // the letters, in order
	}{
		{"deposit", func(d *desk) { d.book(far, 2) }, []string{confirmation, ownerCopy}},
		{"deposit, one night after the minimum is waived", func(d *desk) {
			d.exec("UPDATE rate_calendar SET min_stay = 1 WHERE room_id = (SELECT id FROM rooms WHERE slug = $1)", theRoom)
			d.book(far, 1)
		}, []string{confirmation, ownerCopy}},
		{"deposit, the longest website stay", func(d *desk) { d.book(far, 31) }, []string{confirmation, ownerCopy}},
		{"an odd cent in the total", func(d *desk) {
			d.exec("UPDATE rate_calendar SET price_cents = 12345 WHERE room_id = (SELECT id FROM rooms WHERE slug = $1)", theRoom)
			d.book(far, 3)
		}, []string{confirmation, ownerCopy}},
		{"short notice", func(d *desk) { d.book(5, 2) }, []string{confirmation, ownerCopy}},
		{"arriving today", func(d *desk) { d.book(0, 2) }, []string{confirmation, ownerCopy}},
		{"eight days off, the last deposit", func(d *desk) { d.book(8, 2) }, []string{confirmation, ownerCopy}},

		{"phone, unpaid", func(d *desk) { d.phone(far, 2, "") }, []string{confirmation, ownerCopy}},
		{"phone, one night tonight", func(d *desk) { d.phone(0, 1, "") }, []string{confirmation, ownerCopy}},
		{"phone, a year", func(d *desk) { d.phone(200, 365, "") }, []string{confirmation, ownerCopy}},
		{"phone, by link, then paid", func(d *desk) { d.phone(far, 2, "link"); d.payAll("pi_link_") },
			[]string{confirmation, ownerCopy, bill, receipt}},
		{"phone, unpaid, leaving", func(d *desk) { d.phone(3, 1, ""); d.lettersOnly = true; d.leaveToday() },
			[]string{confirmation, ownerCopy, goodbye}},

		{"balance taken", func(d *desk) { d.book(far, 2); d.t7(nil) },
			[]string{confirmation, ownerCopy, receipt}},
		{"balance taken, in the stay, leaving, gone", func(d *desk) {
			d.book(far, 3)
			d.t7(nil)
			d.move(-1)
			d.leaveToday()
			d.move(-20)
		}, []string{confirmation, ownerCopy, receipt, goodbye}},
		{"balance settling", func(d *desk) { d.book(far, 2); d.t7(payments.ErrProcessing) },
			[]string{confirmation, ownerCopy}},
		{"balance refused", func(d *desk) { d.book(far, 2); d.t7(declined) },
			[]string{confirmation, ownerCopy, refusal}},
		{"balance refused, then a link, then paid", func(d *desk) {
			d.book(far, 2)
			d.t7(declined)
			d.must(d.ops.RequestPayment(d.ctx, d.made.Code))
			d.read()
			d.payBalance("pi_link_")
		}, []string{confirmation, ownerCopy, refusal, bill, receipt}},
		{"balance refused, one night, leaving", func(d *desk) {
			d.exec("UPDATE rate_calendar SET min_stay = 1 WHERE room_id = (SELECT id FROM rooms WHERE slug = $1)", theRoom)
			d.book(far, 1)
			d.t7(declined)
			d.lettersOnly = true
			d.leaveToday()
		}, []string{confirmation, ownerCopy, refusal, goodbye}},

		{"part refunded", func(d *desk) { d.book(far, 2); d.refund(2000) },
			[]string{confirmation, ownerCopy, refundSent}},
		{"part refunded over both payments", func(d *desk) {
			d.book(far, 2)
			d.t7(nil)
			d.refund(d.made.Quote.DepositCents + 100)
		}, []string{confirmation, ownerCopy, receipt, refundSent}},
		{"paid twice", func(d *desk) {
			d.phone(far, 2, "")
			d.payAll("pi_one_")
			d.payAll("pi_two_")
			d.runRefunds()
		}, []string{confirmation, ownerCopy, receipt, refundSent}},
		{"a refund that failed", func(d *desk) {
			d.book(far, 2)
			d.refund(2000)
			_, err := payments.RecordRefundFailure(d.ctx, d.tx, payments.RefundFailure{
				BookingCode: d.made.Code, RefundID: "re_" + d.made.Code + "_1", EventID: "evt_" + d.made.Code,
				OwnerEmail: innAddress,
			})
			d.must(err)
			d.read()
		}, []string{confirmation, ownerCopy, refundSent, email.OwnerRefundFailed}},

		{"cancelled in time", func(d *desk) {
			d.book(far, 2)
			if d.cancel().RefundCents == 0 {
				d.t.Error("nothing back in time")
			}
			d.runRefunds()
		}, []string{confirmation, ownerCopy, cancelled}},
		{"cancelled late, nothing back", func(d *desk) {
			d.book(far, 2)
			d.t7(declined)
			d.move(3)
			if n := d.cancel().RefundCents; n != 0 {
				d.t.Errorf("%d back on a deposit cancelled late", n)
			}
		}, []string{confirmation, ownerCopy, refusal, cancelled}},
		{"cancelled late, half back", func(d *desk) { d.book(4, 2); d.cancel(); d.runRefunds() },
			[]string{confirmation, ownerCopy, cancelled}},
		{"cancelled after a goodwill refund", func(d *desk) {
			d.book(far, 2)
			d.refund(2500)
			d.cancel()
			d.runRefunds()
		}, []string{confirmation, ownerCopy, refundSent, cancelled}},
		{"phone, unpaid, cancelled", func(d *desk) { d.phone(far, 2, ""); d.cancel() },
			[]string{confirmation, ownerCopy, cancelled}},
		{"a balance that lands after cancelling", func(d *desk) {
			d.book(far, 2)
			d.cancel()
			d.runRefunds()
			d.payBalance("pi_late_")
		}, []string{confirmation, ownerCopy, cancelled, cancelled}},
		{"paid, and the room had gone", func(d *desk) {
			d.hold(far, 2)
			d.exec(`DELETE FROM room_occupancy o USING bookings b
				WHERE b.id = o.booking_id AND b.code = $1`, d.made.Code)
			mine := d.made
			d.hold(far, 2)
			d.made = mine
			d.charge("pi_late_", payments.KindDeposit, mine.ChargeNowCents)
			d.runRefunds()
		}, []string{cancelled}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := openDesk(t, "Ada Lovelace")
			c.do(d)
			if got := strings.Join(d.sent, " "); got != strings.Join(c.want, " ") {
				t.Errorf("sent %s\nwant %s", got, strings.Join(c.want, " "))
			}
		})
	}
}

// Whatever a guest is called reaches them as they wrote it, in every kind of
// letter, and never as markup or as a template.
func TestEveryLetterCarriesAnyName(t *testing.T) {
	for _, name := range []string{
		"Seán O'Brien-Núñez", `Bob "Ace" & Sons`, "<script>alert(1)</script>", "{{.Data.Code}}",
		"Smith, Jr., Ann", "李小龙", "מרים כהן", "Zoë 🏔 Ångström", "100% $5.00\\ (Ann)", "X",
		"Ann  Two   Spaces", "&amp; &#39;",
	} {
		t.Run(name, func(t *testing.T) {
			d := openDesk(t, name)
			d.book(far, 2)
			d.t7(&payments.Declined{IntentID: "pi_no", Reason: "no"})
			d.must(d.ops.RequestPayment(d.ctx, d.made.Code))
			d.read()
			d.payBalance("pi_link_")
			d.refund(2000)
			d.cancel()
			if len(d.sent) != 7 {
				t.Errorf("sent %v, want seven letters", d.sent)
			}
		})
	}
}
