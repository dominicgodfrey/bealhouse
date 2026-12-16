package email

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// The shared layout's invariants, checked on every message the server sends
// (UXEMAIL-2). Each is a rule about how mail clients render, or about how the
// inn's mail reads beside its site, that one edit to the layout could quietly
// undo for all of them at once.

// letterheadRenderer is the brand the server builds: a logo, a site, a phone
// and an address, so every part of the footer and letterhead is exercised.
func letterheadRenderer(t *testing.T) *Renderer {
	t.Helper()
	return renderer(t, Brand{
		LogoURL: "https://example.test/logo-email.png",
		SiteURL: "https://example.test",
		Phone:   "(603) 444-2661",
		Address: "2 West Main Street, Littleton, NH 03561",
	})
}

func renderSamples(t *testing.T, r *Renderer) map[string]Message {
	t.Helper()
	out := map[string]Message{}
	for _, name := range Names() {
		msg, err := r.Render(context.Background(), name, Sample(name))
		if err != nil {
			t.Fatalf("rendering %s: %v", name, err)
		}
		out[name] = msg
	}
	return out
}

var (
	// A <style> block is stripped by Gmail in several contexts and a class
	// with it, so everything is inline.
	styleBlock = regexp.MustCompile(`(?i)<style|\sclass=`)
	imgTag     = regexp.MustCompile(`(?i)<img\b[^>]*>`)
)

func TestTheLayoutHoldsInEveryMessage(t *testing.T) {
	for name, msg := range renderSamples(t, letterheadRenderer(t)) {
		h := msg.HTML

		if styleBlock.MatchString(h) {
			t.Errorf("%s: carries a <style> block or a class; mail clients strip them", name)
		}
		// Declared light, so Apple Mail and Outlook do not invent a dark
		// version of a palette that was never designed for one.
		if !strings.Contains(h, `<meta name="color-scheme" content="light"`) ||
			!strings.Contains(h, `<meta name="supported-color-schemes" content="light"`) {
			t.Errorf("%s: does not declare its colour scheme", name)
		}
		// Outlook's Word engine ignores max-width; the conditional table is
		// what keeps the sheet 560 wide there.
		if !strings.Contains(h, `<!--[if mso]>`) || !strings.Contains(h, `width="560"`) {
			t.Errorf("%s: has no fixed-width frame for Outlook", name)
		}
		for _, img := range imgTag.FindAllString(h, -1) {
			for _, attr := range []string{`alt="`, `width="`, `height="`} {
				if !strings.Contains(img, attr) {
					t.Errorf("%s: %s has no %s", name, img, strings.TrimSuffix(attr, `="`))
				}
			}
		}
		// The footer is the site's: name and address, then telephone and site.
		for _, want := range []string{"2 West Main Street, Littleton, NH 03561", "(603) 444-2661", ">example.test</a>"} {
			if !strings.Contains(h, want) {
				t.Errorf("%s: footer is missing %q", name, want)
			}
		}
		if !strings.Contains(msg.Text, "2 West Main Street, Littleton, NH 03561") {
			t.Errorf("%s: the text part has no address", name)
		}
	}
}

// The letterhead's alt text and dimensions hold when images are blocked, which
// for a first message from an unknown sender is most clients: a box the logo's
// size with the inn's name in it, not a collapsed line.
func TestTheLogoKeepsItsShapeWithImagesOff(t *testing.T) {
	msg := renderSamples(t, letterheadRenderer(t))[BookingConfirmation]
	img := imgTag.FindString(msg.HTML)
	for _, want := range []string{`alt="The Beal House"`, `width="160"`, `height="44"`} {
		if !strings.Contains(img, want) {
			t.Errorf("logo %s is missing %s", img, want)
		}
	}
}
