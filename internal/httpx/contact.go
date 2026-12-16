package httpx

import "strings"

// Contact is the inn's public address for guests to write to and the telephone
// number as a guest dials it: "(603) 444-2661".
//
// The same two facts meta.go publishes as structured data, handed out rather
// than written down a third time, so the email letterhead and its Reply-To
// cannot drift from the site. They are the business's public details, already
// on every page, not anybody's personal ones.
func Contact() (email, phone string) {
	return innEmail, displayPhone(innPhone)
}

// Address is the inn's street address on one line, the way the site's footer
// writes it (web/src/lib/contact.ts innAddressLine): "2 West Main Street,
// Littleton, NH 03561". For the email footer, from the same constants meta.go
// publishes, so the letter and the site cannot give two addresses.
func Address() string {
	return innStreet + ", " + innLocality + ", " + innRegion + " " + innPostal
}

// displayPhone turns "+1-603-444-2661" into "(603) 444-2661", the way the
// site's footer writes it. Anything that is not a North American number comes
// back as it was given.
func displayPhone(e164ish string) string {
	var digits strings.Builder
	for _, r := range e164ish {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	d := strings.TrimPrefix(digits.String(), "1")
	if len(d) != 10 {
		return e164ish
	}
	return "(" + d[:3] + ") " + d[3:6] + "-" + d[6:]
}
