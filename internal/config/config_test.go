package config

import (
	"strings"
	"testing"
)

// The letterhead URL is the one setting whose wrong answer is invisible here and
// obvious in a guest's inbox: a relative path renders as a broken image in every
// mail client. So the rule under test is that this function returns an absolute
// URL or nothing at all — never a path.
func TestEmailLogoURL(t *testing.T) {
	cases := []struct {
		name       string
		configured string
		siteURL    string
		want       string
	}{
		{
			name:    "defaults to the bundled asset on the site's own origin",
			siteURL: "https://bealhouse.com",
			want:    "https://bealhouse.com/logo-email.png",
		},
		{
			name:       "an explicit setting wins, for the day it moves to a CDN",
			configured: "https://cdn.example.com/beal/letterhead.png",
			siteURL:    "https://bealhouse.com",
			want:       "https://cdn.example.com/beal/letterhead.png",
		},
		{
			// The templates fall back to the inn's name in text, which reads.
			// A bare "/logo-email.png" would not.
			name: "no origin means no image rather than a relative one",
			want: "",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := emailLogoURL(c.configured, c.siteURL); got != c.want {
				t.Errorf("emailLogoURL(%q, %q) = %q, want %q",
					c.configured, c.siteURL, got, c.want)
			}
		})
	}
}

// SITE_URL is typed by hand into a deploy, so it arrives with a trailing slash
// often enough that joining it naively would produce "…com//logo-email.png".
func TestLoadTrimsTheSiteURLsTrailingSlash(t *testing.T) {
	t.Setenv("SITE_URL", "https://bealhouse.com/")
	t.Setenv("EMAIL_LOGO_URL", "")

	cfg := Load()

	if cfg.SiteURL != "https://bealhouse.com" {
		t.Errorf("SiteURL = %q, want the slash trimmed", cfg.SiteURL)
	}
	if want := "https://bealhouse.com/logo-email.png"; cfg.EmailLogoURL != want {
		t.Errorf("EmailLogoURL = %q, want %q", cfg.EmailLogoURL, want)
	}
}

// A production configuration that passes every rule, for the cases below to
// break one at a time.
func productionConfig() Config {
	return Config{
		Env:                  "production",
		SiteURL:              "https://thebealhouse.com",
		BookingLinkSecret:    "0123456789abcdef0123456789abcdef0123456789ab",
		StripeSecretKey:      "sk_live_abc",
		StripePublishableKey: "pk_live_abc",
		StripeWebhookSecret:  "whsec_abc",
		DatabaseURL:          "postgres://inn@localhost/bealhouse",
		OwnerEmail:           "owner@example.com",
	}
}

func TestAGoodProductionConfigStartsQuietly(t *testing.T) {
	warnings, err := productionConfig().Check()
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("warned about live keys: %q", warnings)
	}
}

func TestProductionRefusesTheFakeProcessor(t *testing.T) {
	c := productionConfig()
	c.StripeFake = true
	if _, err := c.Check(); err == nil || !strings.Contains(err.Error(), "STRIPE_FAKE") {
		t.Errorf("err = %v, want a refusal naming STRIPE_FAKE", err)
	}
}

// The server would create intents in one mode and the card form would load in
// the other, and checkout fails at its last step.
func TestProductionRefusesKeysFromDifferentModes(t *testing.T) {
	for _, keys := range [][2]string{
		{"sk_test_abc", "pk_live_abc"},
		{"sk_live_abc", "pk_test_abc"},
		{"rk_live_abc", "pk_test_abc"},
	} {
		c := productionConfig()
		c.StripeSecretKey, c.StripePublishableKey = keys[0], keys[1]
		if _, err := c.Check(); err == nil || !strings.Contains(err.Error(), "same mode") {
			t.Errorf("%s with %s: err = %v, want a mode mismatch", keys[0], keys[1], err)
		}
	}
}

func TestProductionRefusesAShortLinkSecret(t *testing.T) {
	for _, secret := range []string{"", "x", strings.Repeat("a", minLinkSecret-1)} {
		c := productionConfig()
		c.BookingLinkSecret = secret
		if _, err := c.Check(); err == nil || !strings.Contains(err.Error(), "BOOKING_LINK_SECRET") {
			t.Errorf("a %d-byte secret: err = %v, want a refusal", len(secret), err)
		}
	}

	c := productionConfig()
	c.BookingLinkSecret = strings.Repeat("a", minLinkSecret)
	if _, err := c.Check(); err != nil {
		t.Errorf("a %d-byte secret was refused: %v", minLinkSecret, err)
	}
}

func TestProductionRefusesASiteURLThatIsNotHTTPS(t *testing.T) {
	for _, site := range []string{"", "http://thebealhouse.com", "thebealhouse.com", "https://"} {
		c := productionConfig()
		c.SiteURL = site
		if _, err := c.Check(); err == nil || !strings.Contains(err.Error(), "SITE_URL") {
			t.Errorf("SITE_URL %q: err = %v, want a refusal", site, err)
		}
	}
}

// The staging site runs on test keys, so they start — and say so every time,
// because test keys left in at the cutover confirm stays nobody paid for.
func TestProductionAllowsTestKeysAndSaysSo(t *testing.T) {
	c := productionConfig()
	c.SiteURL = "https://new.thebealhouse.com"
	c.StripeSecretKey, c.StripePublishableKey = "sk_test_abc", "pk_test_abc"

	warnings, err := c.Check()
	if err != nil {
		t.Fatalf("test keys were refused: %v", err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "TEST mode") {
		t.Errorf("warnings = %q, want one about test mode", warnings)
	}
}

// Every reason is reported at once, not one per failed deploy.
func TestProductionReportsEveryProblemTogether(t *testing.T) {
	c := productionConfig()
	c.StripeFake = true
	c.BookingLinkSecret = ""
	c.SiteURL = "http://x"

	_, err := c.Check()
	for _, want := range []string{"STRIPE_FAKE", "BOOKING_LINK_SECRET", "SITE_URL"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to name %s", err, want)
		}
	}
}

// A laptop runs with nothing set, and that is what the defaults are for.
func TestDevIsNotChecked(t *testing.T) {
	warnings, err := Config{Env: "dev", StripeFake: true, StripeSecretKey: "sk_test_x"}.Check()
	if err != nil || len(warnings) != 0 {
		t.Errorf("dev: warnings %q, err %v; want neither", warnings, err)
	}
}

// Half a Stripe account boots today and fails in front of a guest (P7-OPS-7):
// a secret key with no webhook secret quietly turns payments off, and one
// with no publishable key creates intents a card form can never load. All
// three or none — none is the staging site before its account exists.
func TestProductionRefusesHalfAStripeAccount(t *testing.T) {
	for name, drop := range map[string]func(*Config){
		"no webhook secret":  func(c *Config) { c.StripeWebhookSecret = "" },
		"no publishable key": func(c *Config) { c.StripePublishableKey = "" },
		"no secret key":      func(c *Config) { c.StripeSecretKey = "" },
		"only a webhook":     func(c *Config) { c.StripeSecretKey, c.StripePublishableKey = "", "" },
		"only a publishable": func(c *Config) { c.StripeSecretKey, c.StripeWebhookSecret = "", "" },
		"only a secret key":  func(c *Config) { c.StripeWebhookSecret, c.StripePublishableKey = "", "" },
	} {
		c := productionConfig()
		drop(&c)
		if _, err := c.Check(); err == nil || !strings.Contains(err.Error(), "STRIPE_") {
			t.Errorf("%s: err = %v, want a refusal naming what is missing", name, err)
		}
	}

	c := productionConfig()
	c.StripeSecretKey, c.StripePublishableKey, c.StripeWebhookSecret = "", "", ""
	if _, err := c.Check(); err != nil {
		t.Errorf("no Stripe at all was refused: %v", err)
	}
}

// Without a database the binary serves a site whose every booking route
// answers 503. On a laptop that is the point; in production it is a missing
// line in the env file.
func TestProductionRefusesNoDatabase(t *testing.T) {
	c := productionConfig()
	c.DatabaseURL = ""
	if _, err := c.Check(); err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Errorf("err = %v, want a refusal naming DATABASE_URL", err)
	}
}

// OWNER_EMAIL is where a refused balance and a failed refund are reported.
// Allowed to be empty, and said at error level every start so it reaches
// Sentry: an inn that is not hearing about money going wrong cannot notice.
func TestProductionWarnsWithNoOwnerEmail(t *testing.T) {
	c := productionConfig()
	c.OwnerEmail = ""
	warnings, err := c.Check()
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "OWNER_EMAIL") {
		t.Errorf("warnings = %q, want one naming OWNER_EMAIL", warnings)
	}
}
