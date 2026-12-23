package booking

import (
	"strings"
	"unicode"
)

// Reachable reports whether an address could be somebody's: a name, one "@", and
// a domain with an ending. The website, the console and the contact form all ask
// it, so that nobody is promised a letter that cannot be sent.
//
// It refuses only what no mail can go to. A plus sign, an apostrophe, a long or
// a Chinese ending, letters with accents and the old Japanese mobile addresses
// with a dot before the "@" are all real, and net/mail turns the last away. A
// wrong address that is well formed ("gmail.con") cannot be told from here.
func Reachable(address string) bool {
	name, domain, ok := strings.Cut(address, "@")
	if !ok || name == "" || strings.Contains(domain, "@") || strings.ContainsFunc(address, neverInAnAddress) {
		return false
	}
	labels := strings.Split(domain, ".")
	for _, label := range labels {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") ||
			strings.ContainsFunc(label, neverInADomain) {
			return false
		}
	}
	// "localhost" has no ending, and "192.168.1.1" ends in a number.
	ending := labels[len(labels)-1]
	return len(labels) > 1 && strings.ContainsFunc(ending, func(r rune) bool { return !unicode.IsDigit(r) })
}

// neverInAnAddress is what gives away two addresses in one box, a name pasted
// with its address, or a comma for a full stop. The invisible marks a copied
// address can bring with it (unicode.Cf) are here too: they do not show, and no
// mail server takes them.
func neverInAnAddress(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) ||
		strings.ContainsRune(`,;:<>()[]"\`, r)
}

// neverInADomain is a slip of the finger, or a quotation mark copied with the
// address. After the "@" there are only letters, digits, hyphens and, rarely,
// underscores. Other scripts have marks of their own that are allowed there, so
// of what is not ASCII only curly quotation marks are turned away.
func neverInADomain(r rune) bool {
	if r > unicode.MaxASCII {
		return unicode.In(r, unicode.Pi, unicode.Pf)
	}
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_'
}
