package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/payments"
	"bealhouse/internal/testdb"
)

const linkSecret = "httpx-test-manage-secret"

// A confirmed stay in this package's stretch of calendar, and a link to it.
func manageable(t *testing.T) (context.Context, pgx.Tx, *db.Queries, booking.Booking, string) {
	t.Helper()

	pool := testdb.Connect(t)
	tx := testdb.Tx(t, pool)
	ctx := context.Background()
	q := db.New(tx)

	made, err := booking.Create(ctx, tx, booking.Request{
		RoomSlug:         "rose-chamber",
		Checkin:          civil.AddDays(civil.Today(), stayStart),
		Checkout:         civil.AddDays(civil.Today(), stayEnd),
		Guests:           2,
		Guest:            booking.Guest{Name: "Ada Lovelace", Email: "ada@example.com", Phone: "603-555-0100"},
		AcceptedPolicies: true,
	})
	if err != nil {
		t.Fatalf("holding a room: %v", err)
	}

	if _, err := payments.RecordCharge(ctx, tx, payments.Charge{
		BookingCode: made.Code,
		StripeID:    "pi_manage_" + made.Code,
		Kind:        payments.KindDeposit,
		AmountCents: made.Quote.DepositCents,
	}); err != nil {
		t.Fatalf("recording the deposit: %v", err)
	}

	token := booking.NewLinks(linkSecret).Sign(made.Code, time.Now().Add(time.Hour))
	return ctx, tx, q, made, token
}

// call drives a handler with the code in chi's route context, the way the
// router would.
func call(t *testing.T, h http.HandlerFunc, method, code, token string) *httptest.ResponseRecorder {
	t.Helper()

	target := "/api/bookings/" + code + "/manage"
	if token != "" {
		target += "?t=" + token
	}

	req := httptest.NewRequest(method, target, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("code", code)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestManageAnswersTheStayAndItsRefundBehindTheLink(t *testing.T) {
	ctx, _, q, made, token := manageable(t)

	rec := call(t, manageBooking(q, booking.NewLinks(linkSecret)), http.MethodGet, made.Code, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("answered %d, want 200: %s", rec.Code, rec.Body)
	}

	var got manageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decoding the response: %v", err)
	}

	if got.Booking.Code != made.Code {
		t.Errorf("returned booking %q, want %q", got.Booking.Code, made.Code)
	}
	if !got.Cancellable {
		t.Errorf("a confirmed stay 400 days out is not cancellable: %q", got.Reason)
	}

	// The figure the page shows has to be the one cancelling would produce, or
	// the button lies. Both come from the same arithmetic against the same day.
	quote, err := payments.RefundFor(ctx, q, made.Code, civil.Today())
	if err != nil {
		t.Fatalf("quoting: %v", err)
	}
	if got.Refund.RefundCents != quote.RefundCents {
		t.Errorf("page shows %d, cancelling would return %d", got.Refund.RefundCents, quote.RefundCents)
	}
	if got.Refund.RefundCents >= made.Quote.DepositCents {
		t.Errorf("refund of %d does not keep the processor's cut of %d",
			got.Refund.RefundCents, made.Quote.DepositCents)
	}
}

// The gate. A booking code is short, spoken aloud and printed on paperwork, so
// it cannot be the only thing between a stranger and somebody else's stay.
func TestManageAndCancelRefuseWithoutAValidLink(t *testing.T) {
	ctx, tx, q, made, token := manageable(t)
	links := booking.NewLinks(linkSecret)

	elsewhere := booking.NewLinks("a-different-deployments-secret").
		Sign(made.Code, time.Now().Add(time.Hour))

	for _, c := range []struct {
		name  string
		token string
	}{
		{"no token at all", ""},
		{"a token that is not one", "nonsense"},
		{"a token signed with another secret", elsewhere},
		{"an expired token", links.Sign(made.Code, time.Now().Add(-time.Minute))},
	} {
		t.Run(c.name, func(t *testing.T) {
			read := call(t, manageBooking(q, links), http.MethodGet, made.Code, c.token)
			if read.Code != http.StatusForbidden {
				t.Errorf("manage answered %d, want 403", read.Code)
			}

			wrote := call(t, cancelBooking(tx, q, links), http.MethodPost, made.Code, c.token)
			if wrote.Code != http.StatusForbidden {
				t.Errorf("cancel answered %d, want 403", wrote.Code)
			}
		})
	}

	// And none of it touched the booking.
	after, err := q.GetBookingForPayment(ctx, made.Code)
	if err != nil {
		t.Fatalf("reading the booking back: %v", err)
	}
	if after.Status != booking.StatusConfirmed {
		t.Errorf("status %q after refused requests, want confirmed", after.Status)
	}

	// Sanity: the real token does work, so the 403s above are the gate rather
	// than something else being broken.
	if rec := call(t, manageBooking(q, links), http.MethodGet, made.Code, token); rec.Code != http.StatusOK {
		t.Errorf("the genuine link answered %d, want 200", rec.Code)
	}
}

// Nothing about the endpoint may reveal which six-character codes exist: the
// answer to an unknown booking is the same 403 as a bad token.
func TestAnUnknownCodeIsIndistinguishableFromABadToken(t *testing.T) {
	_, _, q, _, _ := manageable(t)
	links := booking.NewLinks(linkSecret)

	rec := call(t, manageBooking(q, links), http.MethodGet, "BH-NOSUCH", "nonsense")
	if rec.Code != http.StatusForbidden {
		t.Errorf("answered %d for a booking that does not exist, want the same 403", rec.Code)
	}
}

func TestTheConfirmationPDFIsBehindTheSameLink(t *testing.T) {
	_, _, q, made, token := manageable(t)
	links := booking.NewLinks(linkSecret)

	rec := call(t, confirmationPDF(q, links), http.MethodGet, made.Code, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("answered %d, want 200: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/pdf" {
		t.Errorf("Content-Type = %q", got)
	}
	// The filename is what a guest searches their downloads for.
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, made.Code) {
		t.Errorf("Content-Disposition = %q, want the reference in the filename", got)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte("%PDF-")) {
		t.Error("the body is not a PDF")
	}

	// It carries the guest's name, which is the reason it is behind the token at
	// all: the code alone must not hand that out.
	if bare := call(t, confirmationPDF(q, links), http.MethodGet, made.Code, ""); bare.Code != http.StatusForbidden {
		t.Errorf("answered %d without a token, want 403", bare.Code)
	}
}

func TestCancelThroughTheEndpointReleasesTheRoom(t *testing.T) {
	ctx, tx, q, made, token := manageable(t)
	links := booking.NewLinks(linkSecret)

	rec := call(t, cancelBooking(tx, q, links), http.MethodPost, made.Code, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("answered %d, want 200: %s", rec.Code, rec.Body)
	}

	var got refundPreview
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decoding the response: %v", err)
	}
	if got.RefundCents <= 0 {
		t.Errorf("refunded %d for a stay cancelled over a year out", got.RefundCents)
	}

	after, err := q.GetBookingForPayment(ctx, made.Code)
	if err != nil {
		t.Fatalf("reading the booking back: %v", err)
	}
	if after.Status != booking.StatusCancelled {
		t.Errorf("status %q, want cancelled", after.Status)
	}

	var occupancies int
	if err := tx.QueryRow(ctx,
		"SELECT count(*) FROM room_occupancy WHERE booking_id = $1", after.ID,
	).Scan(&occupancies); err != nil {
		t.Fatalf("reading occupancy: %v", err)
	}
	if occupancies != 0 {
		t.Errorf("the room is still held by %d rows after cancelling", occupancies)
	}

	// A second attempt is a conflict, not another refund.
	repeat := call(t, cancelBooking(tx, q, links), http.MethodPost, made.Code, token)
	if repeat.Code != http.StatusConflict {
		t.Errorf("cancelling twice answered %d, want 409", repeat.Code)
	}
}

// Once cancelled, nothing a guest can reach says the balance will be charged:
// not the manage answer, not the public one, not the PDF (UX-2).
func TestACancelledBookingPromisesNoCharge(t *testing.T) {
	ctx, tx, q, made, token := manageable(t)
	links := booking.NewLinks(linkSecret)

	// A deposit booking this far out has a charge date until it is cancelled.
	var before manageResponse
	if err := json.Unmarshal(call(t, manageBooking(q, links), http.MethodGet, made.Code, token).Body.Bytes(), &before); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if before.Booking.BalanceChargeOn == "" {
		t.Fatal("the confirmed booking has no charge date to begin with")
	}

	if rec := call(t, cancelBooking(tx, q, links), http.MethodPost, made.Code, token); rec.Code != http.StatusOK {
		t.Fatalf("cancelling answered %d: %s", rec.Code, rec.Body)
	}

	var managed manageResponse
	if err := json.Unmarshal(call(t, manageBooking(q, links), http.MethodGet, made.Code, token).Body.Bytes(), &managed); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if managed.Booking.BalanceChargeOn != "" {
		t.Errorf("the manage answer still carries a charge date, %s", managed.Booking.BalanceChargeOn)
	}
	if !strings.Contains(managed.Reason, "nothing more will be charged") {
		t.Errorf("reason = %q", managed.Reason)
	}

	var public booking.Booking
	if err := json.Unmarshal(call(t, getBooking(q), http.MethodGet, made.Code, "").Body.Bytes(), &public); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if public.BalanceChargeOn != "" {
		t.Errorf("the public answer still carries a charge date, %s", public.BalanceChargeOn)
	}

	found, err := booking.Get(ctx, q, made.Code)
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	paid, err := q.GetBookingForPayment(ctx, made.Code)
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	doc := confirmationFor(found, paid)
	if !doc.Cancelled || doc.BalanceCents != 0 || !doc.BalanceChargeOn.IsZero() {
		t.Errorf("the PDF for a cancelled booking is %+v, want a cancellation with no balance", doc)
	}
}

// Every guest-facing answer takes its money story from the booking's actual
// state: a charge date only while a charge is really coming, what has been
// paid, and a refusal only behind the signed link.
func TestTheGuestPagesSayWhatIsPaidAndWhatIsComing(t *testing.T) {
	links := booking.NewLinks(linkSecret)

	type want struct {
		paid      func(booking.Booking) int64
		scheduled bool
		refused   bool
		balance   func(booking.Booking) int64
	}
	deposit := func(b booking.Booking) int64 { return b.Quote.DepositCents }
	total := func(b booking.Booking) int64 { return b.Quote.TotalCents }
	none := func(booking.Booking) int64 { return 0 }

	for _, c := range []struct {
		name  string
		setup func(t *testing.T, ctx context.Context, tx pgx.Tx, q *db.Queries, made booking.Booking) booking.Booking
		want  want
	}{
		{
			name: "deposit paid, balance scheduled",
			setup: func(*testing.T, context.Context, pgx.Tx, *db.Queries, booking.Booking) booking.Booking {
				return booking.Booking{}
			},
			want: want{paid: deposit, scheduled: true, balance: func(b booking.Booking) int64 { return b.Quote.BalanceCents }},
		},
		{
			name: "balance refused at T-7",
			setup: func(t *testing.T, ctx context.Context, _ pgx.Tx, q *db.Queries, made booking.Booking) booking.Booking {
				paid, err := q.GetBookingForPayment(ctx, made.Code)
				if err != nil {
					t.Fatalf("reading back: %v", err)
				}
				if err := q.MarkBalanceChargeFailed(ctx, paid.ID); err != nil {
					t.Fatalf("flagging the refusal: %v", err)
				}
				return booking.Booking{}
			},
			want: want{paid: deposit, refused: true, balance: func(b booking.Booking) int64 { return b.Quote.BalanceCents }},
		},
		{
			name: "balance already paid",
			setup: func(t *testing.T, ctx context.Context, tx pgx.Tx, _ *db.Queries, made booking.Booking) booking.Booking {
				if _, err := payments.RecordCharge(ctx, tx, payments.Charge{
					BookingCode: made.Code,
					StripeID:    "pi_balance_" + made.Code,
					Kind:        payments.KindBalance,
					AmountCents: made.Quote.BalanceCents,
				}); err != nil {
					t.Fatalf("recording the balance: %v", err)
				}
				return booking.Booking{}
			},
			want: want{paid: total, balance: none},
		},
		{
			name: "booked by telephone, nothing paid",
			setup: func(t *testing.T, ctx context.Context, tx pgx.Tx, _ *db.Queries, _ booking.Booking) booking.Booking {
				phone, err := booking.Create(ctx, tx, booking.Request{
					RoomSlug:         "blue-room",
					Checkin:          civil.AddDays(civil.Today(), stayStart),
					Checkout:         civil.AddDays(civil.Today(), stayEnd),
					Guests:           2,
					Guest:            booking.Guest{Name: "Ada Lovelace", Email: "ada@example.com", Phone: "603-555-0100"},
					AcceptedPolicies: true,
					Manual:           true,
				})
				if err != nil {
					t.Fatalf("taking a phone booking: %v", err)
				}
				return phone
			},
			want: want{paid: none, balance: total},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, tx, q, made, token := manageable(t)
			if other := c.setup(t, ctx, tx, q, made); other.Code != "" {
				made = other
				token = links.Sign(made.Code, time.Now().Add(time.Hour))
			}

			var managed manageResponse
			if err := json.Unmarshal(call(t, manageBooking(q, links), http.MethodGet, made.Code, token).Body.Bytes(), &managed); err != nil {
				t.Fatalf("decoding: %v", err)
			}
			got := managed.Booking
			if got.PaidCents != c.want.paid(made) {
				t.Errorf("paid %d, want %d", got.PaidCents, c.want.paid(made))
			}
			if (got.BalanceChargeOn != "") != c.want.scheduled {
				t.Errorf("charge date %q, want one: %v", got.BalanceChargeOn, c.want.scheduled)
			}
			if got.BalanceRefused != c.want.refused {
				t.Errorf("refused %v, want %v", got.BalanceRefused, c.want.refused)
			}

			// The public answer behind the bare code: the same schedule, and
			// never whether a card was refused.
			var public booking.Booking
			if err := json.Unmarshal(call(t, getBooking(q), http.MethodGet, made.Code, "").Body.Bytes(), &public); err != nil {
				t.Fatalf("decoding: %v", err)
			}
			if public.PaidCents != got.PaidCents || public.BalanceChargeOn != got.BalanceChargeOn {
				t.Errorf("the public answer says paid %d on %q, the manage answer %d on %q",
					public.PaidCents, public.BalanceChargeOn, got.PaidCents, got.BalanceChargeOn)
			}
			if public.BalanceRefused {
				t.Error("the public answer says the card was refused")
			}

			found, err := booking.Get(ctx, q, made.Code)
			if err != nil {
				t.Fatalf("reading back: %v", err)
			}
			paid, err := q.GetBookingForPayment(ctx, made.Code)
			if err != nil {
				t.Fatalf("reading back: %v", err)
			}
			doc := confirmationFor(found, paid)
			if doc.BalanceCents != c.want.balance(made) {
				t.Errorf("the PDF's balance is %d, want %d", doc.BalanceCents, c.want.balance(made))
			}
			if doc.BalanceChargeOn.IsZero() == c.want.scheduled {
				t.Errorf("the PDF's charge date is %v, want one: %v", doc.BalanceChargeOn, c.want.scheduled)
			}
			if doc.BalanceRefused != c.want.refused {
				t.Errorf("the PDF says refused %v, want %v", doc.BalanceRefused, c.want.refused)
			}
		})
	}
}

// A link that no longer works sends the guest to the inn and promises nothing
// the inn cannot do. It used to say the inn could send a new link, and the
// console has no way to.
func TestARefusedLinkPromisesNoNewLink(t *testing.T) {
	_, _, q, made, _ := manageable(t)
	links := booking.NewLinks(linkSecret)

	rec := call(t, manageBooking(q, links), http.MethodGet, made.Code,
		links.Sign(made.Code, time.Now().Add(-time.Minute)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("answered %d, want 403", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "new one") || strings.Contains(body, "new link") {
		t.Errorf("the refusal promises a new link nothing can send: %s", body)
	}
	if !strings.Contains(body, "get in touch with the inn") {
		t.Errorf("the refusal does not say who to ask: %s", body)
	}
}
