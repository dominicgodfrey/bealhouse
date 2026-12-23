package httpx

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"bealhouse/internal/admin"
	"bealhouse/internal/console"
	db "bealhouse/internal/db/gen"
	"bealhouse/internal/gateway"
	"bealhouse/internal/testdb"
)

// The console's search asks twice at every letter, bookings and people. Behind
// the visitors' allowance (forty, then one a second) an owner typing one email
// address at an ordinary pace is told "too many requests" before the end of it
// and loses the list (CONSOLE-11). Someone signed in is not who that limit is
// for.
//
// The requests go out at once, so the ones the bucket would have earned back
// while the owner typed are left out rather than waited for.
func TestAnOwnerTypingAnEmailAddressIsNotRateLimited(t *testing.T) {
	pool := testdb.Connect(t)
	q := db.New(pool)
	rp, err := admin.NewRP("https://admin.test", false)
	if err != nil {
		t.Fatalf("building the relying party: %v", err)
	}
	signIn, err := admin.New(rp, q, pool)
	if err != nil {
		t.Fatalf("building the console: %v", err)
	}
	h := NewRouter(Deps{
		Pool: pool, SPA: testSPA(), SiteURL: "https://admin.test", Gateway: gateway.Disabled{},
		Console: signIn,
		Ops:     console.New(pool, nil, console.Letterhead{}, console.Processor{Gateway: gateway.Disabled{}}),
	})
	token := signedIn(t, pool, q)

	const typed = "margaret.whitfield@gmail.com" // 28 letters
	const lettersASecond = 5
	paths := []string{"/api/admin/me", "/api/admin/today", "/api/admin/bookings"}
	for i := 1; i <= len(typed); i++ {
		part := url.QueryEscape(typed[:i])
		paths = append(paths, "/api/admin/bookings?q="+part, "/api/admin/guests?q="+part)
	}
	earned := len(typed)/lettersASecond + 1
	for i, path := range paths[:len(paths)-earned] {
		if rec := adminRequest(t, h, http.MethodGet, path, token, nil); rec.Code != http.StatusOK {
			t.Fatalf("request %d of %d (%s) answered %d: %s", i+1, len(paths), path, rec.Code, rec.Body)
		}
	}
}

// The two allowances are apart both ways: a visitor on the inn's own Wi-Fi who
// has used theirs up does not shut the owner out, and the console is not
// without a limit.
func TestTheConsoleHasItsOwnAllowanceAndStillHasOne(t *testing.T) {
	reached := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := visitorsOrConsole(
		rateLimit(newLimiter(time.Hour, 2), false), rateLimit(newLimiter(time.Hour, 3), false))(reached)
	ask := func(path string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code
	}
	for i, c := range []struct {
		path string
		want int
	}{
		{"/api/rooms", 200}, {"/api/rooms", 200}, {"/api/rooms", 429},
		{"/api/admin/today", 200}, {"/api/admin/today", 200}, {"/api/admin/today", 200},
		{"/api/admin/today", 429}, {"/api/administrators", 429},
	} {
		if got := ask(c.path); got != c.want {
			t.Errorf("request %d, %s: %d, want %d", i+1, c.path, got, c.want)
		}
	}
}
