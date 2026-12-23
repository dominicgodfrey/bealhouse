package booking

import (
	"context"
	"errors"
	"sync"
	"testing"

	"bealhouse/internal/testdb"
)

// aRequest is a name for one press of "Hold this room", as the page makes them.
const aRequest = "3f1c9e0b7a5d4c62a1e8f0d97b36c254"

func held(room string) Request {
	req := request()
	req.RoomSlug, req.HoldRequest = room, aRequest
	return req
}

func storedGuest(t *testing.T, ctx context.Context, b Beginner, code string) (email, name string) {
	t.Helper()
	if err := conn(t, b).QueryRow(ctx, `
		SELECT g.email, b.guest_name FROM bookings b JOIN guests g ON g.id = b.guest_id
		WHERE b.code = $1`, code).Scan(&email, &name); err != nil {
		t.Fatalf("reading the guest: %v", err)
	}
	return email, name
}

// "Your confirmation goes here": a guest who corrects the address before pressing
// again must get their letters at the corrected one.
func TestAPressRepeatedWithACorrectedAddressCorrectsTheBooking(t *testing.T) {
	ctx, _, b := setup(t)
	req := held("rose-chamber")
	req.Guest.Email = "ada@exmaple.com"
	first := create(t, ctx, b, req)

	req.Guest.Email, req.Guest.Name = "ada@example.com", "Ada King"
	again := create(t, ctx, b, req)
	if again.Code != first.Code {
		t.Fatalf("answered %s, want the first press's %s", again.Code, first.Code)
	}
	if email, name := storedGuest(t, ctx, b, first.Code); email != "ada@example.com" || name != "Ada King" {
		t.Errorf("the booking is for %s at %s", name, email)
	}
	if again.Guest == nil || again.Guest.Email != "ada@example.com" {
		t.Errorf("the answer names %+v", again.Guest)
	}
}

// Once a payment is open the processor has the first details, so the booking
// keeps them, and the answer does not claim otherwise or give them away.
func TestAPressRepeatedAfterAPaymentIsOpenedChangesNothing(t *testing.T) {
	ctx, _, b := setup(t)
	req := held("rose-chamber")
	first := create(t, ctx, b, req)
	if _, err := conn(t, b).Exec(ctx,
		"UPDATE bookings SET payment_started_at = now() WHERE code = $1", first.Code); err != nil {
		t.Fatalf("opening the payment: %v", err)
	}
	req.Guest.Email = "grace@example.com"
	again := create(t, ctx, b, req)
	if again.Code != first.Code {
		t.Fatalf("answered %s, want the first press's %s", again.Code, first.Code)
	}
	if email, _ := storedGuest(t, ctx, b, first.Code); email != "ada@example.com" {
		t.Errorf("the booking moved to %s with a payment open", email)
	}
	if again.Guest != nil {
		t.Errorf("the answer carries details the booking does not have, or gives away the ones it does: %+v", again.Guest)
	}
}

// A hold that runs out with a payment open leaves a pending booking that holds
// nothing, for the grace period. Pressing again gets the room, not that booking
// and not an error about its name.
func TestAPressRepeatedAfterTheHoldWentGetsANewOne(t *testing.T) {
	ctx, q, b := setup(t)
	first := create(t, ctx, b, held("rose-chamber"))
	if _, err := conn(t, b).Exec(ctx, `
		UPDATE bookings SET payment_started_at = now() WHERE code = $1`, first.Code); err != nil {
		t.Fatalf("opening the payment: %v", err)
	}
	if _, err := conn(t, b).Exec(ctx, `
		UPDATE room_occupancy SET expires_at = now() - interval '1 second' WHERE kind = 'hold'`); err != nil {
		t.Fatalf("running the hold out: %v", err)
	}
	if _, _, err := Sweep(ctx, q); err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	if again, err := Get(ctx, q, first.Code); err != nil || again.Status != StatusPending {
		t.Fatalf("the first booking reads %s, %v; want it pending in its grace period", again.Status, err)
	}

	second := create(t, ctx, b, held("rose-chamber"))
	if second.Code == first.Code || second.HoldExpiresAt == nil {
		t.Errorf("answered %s holding until %v, want a new hold", second.Code, second.HoldExpiresAt)
	}
}

// A guest pressing again and again while every answer is slow: one booking, and
// every press answered with it.
func TestPressesAtTheSameMomentMakeOneBooking(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	reset := func() {
		testdb.ResetBookings(t, pool)
		testdb.ResetOccupancy(t, pool)
	}
	reset()
	t.Cleanup(reset)

	const presses = 6
	codes, errs := make([]string, presses), make([]error, presses)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range presses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := held("rose-chamber")
			// Two addresses, so the guest's own row does not put them in a line.
			if i%2 == 1 {
				req.Guest.Email = "ada.king@example.com"
			}
			<-start
			made, err := Create(context.Background(), pool, req)
			codes[i], errs[i] = made.Code, err
		}()
	}
	close(start)
	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		t.Fatalf("a press was refused: %v", err)
	}
	for _, code := range codes {
		if code != codes[0] {
			t.Fatalf("the presses were answered with different bookings: %v", codes)
		}
	}
}
