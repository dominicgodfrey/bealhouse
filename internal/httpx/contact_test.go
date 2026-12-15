package httpx

import "testing"

// The letterhead's number is the one the site's footer prints
// (web/src/lib/contact.ts), not the structured-data form it is stored in.
func TestContactReadsTheWayTheSiteWritesIt(t *testing.T) {
	email, phone := Contact()
	if email != "info@thebealhouse.com" {
		t.Errorf("email = %q", email)
	}
	if phone != "(603) 444-2661" {
		t.Errorf("phone = %q, want (603) 444-2661", phone)
	}
	if got := displayPhone("+44 20 7946 0000"); got != "+44 20 7946 0000" {
		t.Errorf("a non-NANP number was reformatted: %q", got)
	}
}
