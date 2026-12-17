package console_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"bealhouse/internal/console"
	"bealhouse/internal/gateway"
	"bealhouse/internal/testdb"
)

// Two saves of one whole document at once — the owners on two phones, or a
// save from a tab left open over another — must leave one of the two
// versions, not both of them run together (P7-SERVER-5).
//
// Each save deletes the document's rows and writes the new ones. The second
// save's DELETE could not see the rows the first had just written, so once the
// first committed, the second deleted nothing and added its own: every course
// twice on the public menu, every event listed twice, the local-area list
// doubled, a page's photographs shown twice over.
func TestTwoSavesOfOneDocumentAtOnceLeaveOneVersion(t *testing.T) {
	pool := testdb.Connect(t)
	testdb.Exclusive(t, pool)
	o := console.New(pool, nil, letterhead, console.Processor{Gateway: gateway.Disabled{}})

	for _, c := range []struct {
		name  string
		table string
		save  func(ctx context.Context, word string) error
		count func(ctx context.Context) (int, error)
		keep  func(ctx context.Context) (restore func(), err error)
	}{
		{
			name:  "the menu",
			table: "menu_sections",
			save: func(ctx context.Context, word string) error {
				return o.SaveMenu(ctx, []console.MenuSection{{Name: word}})
			},
			count: func(ctx context.Context) (int, error) { m, err := o.Menu(ctx); return len(m), err },
			keep: func(ctx context.Context) (func(), error) {
				m, err := o.Menu(ctx)
				return func() { _ = o.SaveMenu(context.Background(), m) }, err
			},
		},
		{
			name:  "the events",
			table: "events",
			save: func(ctx context.Context, word string) error {
				return o.SaveEvents(ctx, []console.Event{{Title: word, Photos: []console.Photo{}}})
			},
			count: func(ctx context.Context) (int, error) { e, err := o.Events(ctx); return len(e), err },
			keep: func(ctx context.Context) (func(), error) {
				e, err := o.Events(ctx)
				return func() { _ = o.SaveEvents(context.Background(), e) }, err
			},
		},
		{
			name:  "the local area",
			table: "local_attractions",
			save: func(ctx context.Context, word string) error {
				return o.SaveAttractions(ctx, []console.Attraction{{Name: word}})
			},
			count: func(ctx context.Context) (int, error) { a, err := o.Attractions(ctx); return len(a), err },
			keep: func(ctx context.Context) (func(), error) {
				a, err := o.Attractions(ctx)
				return func() { _ = o.SaveAttractions(context.Background(), a) }, err
			},
		},
		{
			name:  "a page's photographs",
			table: "page_photos",
			save: func(ctx context.Context, word string) error {
				return o.SavePagePhotos(ctx, "about", []console.Photo{{Path: "/media/" + word + ".jpg", Alt: word}})
			},
			count: func(ctx context.Context) (int, error) { p, err := o.PageFor(ctx, "about"); return len(p.Photos), err },
			keep: func(ctx context.Context) (func(), error) {
				p, err := o.PageFor(ctx, "about")
				return func() { _ = o.SavePagePhotos(context.Background(), "about", p.Photos) }, err
			},
		},
		{
			// Not given a lock of its own: the room's row is updated first,
			// and that is what makes two saves take turns. Here to hold that.
			name:  "a room's photographs",
			table: "room_photos",
			save: func(ctx context.Context, word string) error {
				room := firstRoom(t, ctx, o)
				room.Photos = []console.Photo{{Path: "/media/" + word + ".jpg", Alt: word}}
				return o.SaveRoom(ctx, room)
			},
			count: func(ctx context.Context) (int, error) { return len(firstRoom(t, ctx, o).Photos), nil },
			keep: func(ctx context.Context) (func(), error) {
				room := firstRoom(t, ctx, o)
				return func() { _ = o.SaveRoom(context.Background(), room) }, nil
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			restore, err := c.keep(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(restore)

			if err := c.save(ctx, "first"); err != nil {
				t.Fatal(err)
			}

			// A transaction holding the rows, so both saves start and queue
			// behind it with the same view of the table, as two requests a
			// moment apart do.
			blocker, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := blocker.Exec(ctx, "SELECT 1 FROM "+c.table+" FOR UPDATE"); err != nil {
				t.Fatal(err)
			}

			var wg sync.WaitGroup
			for _, word := range []string{"second", "third"} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := c.save(ctx, word); err != nil {
						t.Errorf("saving %s: %v", word, err)
					}
				}()
			}
			time.Sleep(300 * time.Millisecond)
			_ = blocker.Rollback(ctx)
			wg.Wait()

			if n, err := c.count(ctx); err != nil {
				t.Fatal(err)
			} else if n != 1 {
				t.Fatalf("two saves at once left %d entries; want one version, either one", n)
			}
		})
	}
}

func firstRoom(t *testing.T, ctx context.Context, o *console.Ops) console.RoomContent {
	t.Helper()
	rooms, err := o.Rooms(ctx)
	if err != nil || len(rooms) == 0 {
		t.Fatalf("loading the rooms: %v", err)
	}
	return rooms[0]
}
