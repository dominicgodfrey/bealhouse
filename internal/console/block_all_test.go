package console_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"bealhouse/internal/booking"
	"bealhouse/internal/civil"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/gateway"
	"bealhouse/internal/testdb"
)

// Blocking every room is one transaction that blocks what is free and names
// what is not, with what is in the way (audit BOOK-3). A guest's checkout hold
// is named as one, because unlike a booking it lapses and the room comes back
// on sale by itself.
func TestBlockingEveryRoomNamesWhatIsInTheWay(t *testing.T) {
	o, tx := ops(t)
	ctx := context.Background()
	q := db.New(tx)

	rooms, err := q.ListRooms(ctx)
	if err != nil || len(rooms) < 3 {
		t.Fatalf("listing rooms (need three): %v", err)
	}
	name, email, phone := guest(t)

	// A confirmed phone booking in one room...
	if _, err := o.CreateBooking(ctx, console.ManualBooking{
		RoomSlug: rooms[0].Slug, Checkin: date(60), Checkout: date(62), Guests: 1,
		Name: name, Email: email, Phone: phone,
	}); err != nil {
		t.Fatalf("booking: %v", err)
	}
	// ...and a guest halfway through paying for another.
	if _, err := booking.Create(ctx, tx, booking.Request{
		RoomSlug: rooms[1].Slug, Checkin: day(61), Checkout: day(63), Guests: 1,
		Guest:            booking.Guest{Name: name, Email: email, Phone: phone},
		AcceptedPolicies: true,
	}); err != nil {
		t.Fatalf("hold: %v", err)
	}

	done, err := o.BlockAll(ctx, console.NewBlock{From: date(60), To: date(64), Reason: "closed"})
	if err != nil {
		t.Fatalf("blocking every room: %v", err)
	}
	if len(done.Blocked) != len(rooms)-2 || len(done.Skipped) != 2 {
		t.Fatalf("blocked %d and skipped %d of %d rooms, want %d and 2",
			len(done.Blocked), len(done.Skipped), len(rooms), len(rooms)-2)
	}

	kinds := map[int64]console.SkippedRoom{}
	for _, s := range done.Skipped {
		kinds[s.RoomID] = s
	}
	if s := kinds[rooms[0].ID]; s.Kind != "booking" || !strings.Contains(s.Why, "booked by") {
		t.Errorf("the booked room was reported as %+v", s)
	}
	if s := kinds[rooms[1].ID]; s.Kind != "hold" || !strings.Contains(s.Why, "frees up") {
		t.Errorf("the held room was reported as %+v; the owner must learn it comes back on sale", s)
	}

	// The grid agrees: every room but those two now carries a block.
	grid, err := o.Grid(ctx, day(60), day(64))
	if err != nil {
		t.Fatalf("grid: %v", err)
	}
	blocked := 0
	for _, room := range grid.Rooms {
		for _, span := range room.Occupancy {
			if span.Kind == "block" && span.Reason == "closed" {
				blocked++
			}
		}
	}
	if blocked != len(rooms)-2 {
		t.Errorf("the grid shows %d new blocks, want %d", blocked, len(rooms)-2)
	}

	// Doing it again blocks nothing more, and calls the owner's own blocks
	// blocks rather than somebody else's booking.
	again, err := o.BlockAll(ctx, console.NewBlock{From: date(60), To: date(64)})
	if err != nil {
		t.Fatalf("blocking again: %v", err)
	}
	if len(again.Blocked) != 0 {
		t.Errorf("a second pass blocked %d rooms again", len(again.Blocked))
	}
	for _, s := range again.Skipped {
		if s.RoomID != rooms[0].ID && s.RoomID != rooms[1].ID && s.Kind != "block" {
			t.Errorf("an already-blocked room was reported as %+v", s)
		}
	}
}

// A bad span is a refusal that blocks nothing, not a room-by-room failure
// reported as "something already has them".
func TestBlockingEveryRoomWithBadDatesBlocksNothing(t *testing.T) {
	o, _ := ops(t)
	ctx := context.Background()

	for _, in := range []console.NewBlock{
		{From: "", To: date(5)},
		{From: date(5), To: date(5)},
		{From: date(6), To: date(5)},
	} {
		_, err := o.BlockAll(ctx, in)
		var bad console.BadRequest
		if !errors.As(err, &bad) {
			t.Errorf("%+v: got %v, want a BadRequest", in, err)
		}
	}
	grid, err := o.Grid(ctx, day(0), day(10))
	if err != nil {
		t.Fatalf("grid: %v", err)
	}
	for _, room := range grid.Rooms {
		if len(room.Occupancy) != 0 {
			t.Errorf("%s has %d spans after refused blocks", room.Name, len(room.Occupancy))
		}
	}
}

// Blocking every room claims several rooms in one transaction, the one place
// anything does. It claims them in id order so it cannot deadlock against
// another of itself or against guests checking out, each of whom claims one
// room. Committed, on the pool, as in production: two block-alls and a guest
// per room racing for the same nights. Every room must end with exactly one
// thing in it, and every loser must get an ordinary answer.
func TestBlockingEveryRoomRacesCleanlyWithGuests(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	ctx := context.Background()
	o := console.New(pool, nil, letterhead, console.Processor{Gateway: gateway.Disabled{}})

	// Inside this package's window (today+500), clear of the other tests here.
	from, to := day(80), day(84)
	cleanup := func() {
		_, _ = pool.Exec(ctx, "DELETE FROM bookings WHERE checkin >= $1 AND checkin < $2", from, to)
		_, _ = pool.Exec(ctx, "DELETE FROM room_occupancy WHERE during && daterange($1, $2, '[)')", from, to)
	}
	cleanup()
	t.Cleanup(cleanup)

	rooms, err := db.New(pool).ListRooms(ctx)
	if err != nil || len(rooms) == 0 {
		t.Fatalf("listing rooms: %v", err)
	}

	type outcome struct {
		done console.BlockedAll
		err  error
	}
	const blockers = 2
	blocks := make([]outcome, blockers)
	guests := make([]error, len(rooms))

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range blockers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			blocks[i].done, blocks[i].err = o.BlockAll(ctx, console.NewBlock{
				From: from.Format(time.DateOnly), To: to.Format(time.DateOnly), Reason: "race " + strconv.Itoa(i),
			})
		}(i)
	}
	for i, room := range rooms {
		wg.Add(1)
		go func(i int, slug string) {
			defer wg.Done()
			<-start
			_, guests[i] = booking.Create(ctx, pool, booking.Request{
				RoomSlug: slug, Checkin: civil.AddDays(from, 1), Checkout: civil.AddDays(from, 3), Guests: 1,
				Guest: booking.Guest{
					Name: "Racer", Email: "racer" + strconv.Itoa(i) + "@example.test", Phone: "603-555-0100",
				},
				AcceptedPolicies: true,
			})
		}(i, room.Slug)
	}
	close(start)
	wg.Wait()

	blocked := 0
	for i, b := range blocks {
		if b.err != nil {
			t.Fatalf("block-all %d failed: %v", i, b.err)
		}
		blocked += len(b.done.Blocked)
		if len(b.done.Blocked)+len(b.done.Skipped) != len(rooms) {
			t.Errorf("block-all %d accounted for %d rooms, want %d",
				i, len(b.done.Blocked)+len(b.done.Skipped), len(rooms))
		}
	}
	held := 0
	for i, err := range guests {
		switch {
		case err == nil:
			held++
		case booking.IsUnavailable(err):
		default:
			t.Errorf("guest %d got an unclean error: %v", i, err)
		}
	}
	if blocked+held != len(rooms) {
		t.Errorf("%d blocks and %d holds for %d rooms; each room must go to exactly one", blocked, held, len(rooms))
	}

	var overlaps int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM room_occupancy a JOIN room_occupancy b
		  ON a.room_id = b.room_id AND a.id < b.id AND a.during && b.during
		WHERE a.during && daterange($1, $2, '[)')`, from, to).Scan(&overlaps); err != nil {
		t.Fatalf("counting overlaps: %v", err)
	}
	if overlaps != 0 {
		t.Errorf("%d overlapping spans", overlaps)
	}
}
