package booking

import (
	"errors"
	"testing"
)

// The guest's address is where the confirmation goes, with the only link to
// view or cancel the stay, and it is handed to the card processor, which
// refuses a payment for one it cannot read. The website's box lets through an
// address with no ending; the console's has no form around it, so the browser
// checks nothing there and a comma for a full stop, over the telephone, became
// a confirmed stay whose letters could never leave.
//
// So: refuse what cannot be anybody's address, and nothing that is somebody's.
// Go's net/mail is no use for the second half. It turns away the old Japanese
// mobile addresses with a dot before the @, which people still have.
func TestAnAddressThatCannotReceiveMailIsRefused(t *testing.T) {
	check := func(address string) error {
		return Request{
			Guest:            Guest{Name: "Ada Lovelace", Email: address, Phone: "603-555-0100"},
			AcceptedPolicies: true,
		}.validate()
	}

	for _, address := range []string{
		"ann@gmail", "ann@localhost", "ann@gmail.", "ann@.com", "ann@gmail..com",
		"ann@gmail,com", "ann @gmail.com", "ann@ gmail.com", "ann@gmail .com",
		"ann@gmail.com, bob@example.com", "ann@gmail.com;bob@example.com",
		"Ann <ann@gmail.com>", "ann@@gmail.com", "ann@home@gmail.com",
		"ann@gmail.com\nBcc: bob@example.com", "ann@192.168.1.1",
		"", "ann", "@gmail.com", "ann@", "ann@-gmail.com", "ann@gmail.com\u200b", "\u202aann@gmail.com",
		"ann@gmail.com/", "ann@gmail.com'", "ann@gma!l.com", "ann@gmail.com?", "ann@gmail.com|", "ann@gmail.com”",
	} {
		if err := check(address); !errors.Is(err, ErrGuestEmailRequired) {
			t.Errorf("%q: got %v, want it refused", address, err)
		}
	}

	for _, address := range []string{
		"ann@gmail.com", " ann@gmail.com ", "Ann.Smith+inn@example.co.uk",
		"o'brien@example.ie", "a/b=c@example.travel", "x@a.b.c.example.museum",
		"taro.@docomo.ne.jp", "ta..ro@docomo.ne.jp",
		"ann@xn--mller-kva.de", "ann@müller.de", "jörg@example.de", "用户@例子.中国",
		"ann@example.xn--fiqs8s", "ann@post_office.example.com", "ann@paral·lel.cat",
	} {
		if err := check(address); err != nil {
			t.Errorf("%q: refused (%v), and it is a real kind of address", address, err)
		}
	}
}
