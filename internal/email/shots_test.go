//go:build shots

package email_test

// Writes every message the server can send to an HTML file, so a browser can
// photograph it (web/e2e/shots.spec.ts). Behind the `shots` build tag and an
// environment variable, so it is never part of an ordinary `go test ./...`:
//
//	EMAIL_SHOTS_DIR=web/shots/email-html go test -tags shots -run TestWriteEmailShots ./internal/email
//
// Rendered by the same Renderer the server sends with, against the sample data
// the console's preview uses plus the variants each template branches on, so
// the pictures are of the copy guests and the owner actually receive. No
// database: the shipped copy, not anybody's saved edits.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"bealhouse/internal/email"
	"bealhouse/internal/httpx"
)

type shot struct {
	name    string
	variant string
	payload any
}

func TestWriteEmailShots(t *testing.T) {
	dir := os.Getenv("EMAIL_SHOTS_DIR")
	if dir == "" {
		t.Skip("EMAIL_SHOTS_DIR is not set")
	}
	if !filepath.IsAbs(dir) {
		// go test runs in the package directory; the caller means the
		// repository root.
		dir = filepath.Join("..", "..", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	// The letterhead image beside the HTML, referenced relatively, so a page
	// opened from disk shows the logo a guest's mail client would.
	logo, err := os.ReadFile(filepath.Join("..", "..", "web", "public", "logo-email.png"))
	logoURL := ""
	if err == nil {
		if err := os.WriteFile(filepath.Join(dir, "logo-email.png"), logo, 0o644); err != nil {
			t.Fatal(err)
		}
		logoURL = "logo-email.png"
	}

	_, phone := httpx.Contact()
	r, err := email.New(email.Brand{
		LogoURL: logoURL,
		SiteURL: "https://thebealhouse.com",
		Phone:   phone,
		Address: httpx.Address(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	var shots []shot
	for _, name := range email.Names() {
		shots = append(shots, shot{name: name, variant: "sample", payload: email.Sample(name)})
	}
	shots = append(shots, variants()...)

	type entry struct {
		File    string `json:"file"`
		Name    string `json:"name"`
		Variant string `json:"variant"`
		Subject string `json:"subject"`
	}
	var manifest []entry

	for i, s := range shots {
		msg, err := r.Render(context.Background(), s.name, s.payload)
		if err != nil {
			t.Errorf("%s/%s: %v", s.name, s.variant, err)
			continue
		}
		file := fmt.Sprintf("%02d-%s-%s.html", i+1, s.name, s.variant)
		if err := os.WriteFile(filepath.Join(dir, file), []byte(msg.HTML), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file[:len(file)-len(".html")]+".txt"), []byte(msg.Subject+"\n\n"+msg.Text), 0o644); err != nil {
			t.Fatal(err)
		}
		manifest = append(manifest, entry{File: file, Name: s.name, Variant: s.variant, Subject: msg.Subject})
	}

	out, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), out, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d messages to %s", len(manifest), dir)
}

// variants are the branches inside the templates that the single sample does
// not reach: a stay paid in full, a phone booking with nothing taken, the three
// letters cancellation_refund carries, a checkout with money still owed, and a
// payment request after a refused balance.
func variants() []shot {
	base := email.Sample(email.BookingConfirmation).(email.BookingConfirmationData)

	paidInFull := base
	paidInFull.PaidNow = paidInFull.Total
	paidInFull.BalanceDue = ""
	paidInFull.BalanceChargeOn = ""

	phone := base
	phone.PaidNow = email.Money(0)
	phone.BalanceDue = phone.Total
	phone.BalanceChargeOn = ""

	shortNotice := base
	shortNotice.BalanceChargeOn = ""

	owner := email.Sample(email.OwnerNotification).(email.OwnerNotificationData)
	ownerPhone := owner
	ownerPhone.PaidNow = email.Money(0)

	cancel := email.Sample(email.CancellationRefund).(email.CancellationRefundData)
	cancelNothing := cancel
	cancelNothing.Refunded = email.Money(0)
	roomLost := cancel
	roomLost.RoomLost = true
	roomLost.Refunded = email.Money(32550)
	paidAfter := cancel
	paidAfter.PaidAfterCancelling = true
	paidAfter.Refunded = email.Money(16275)

	checkout := email.Sample(email.CheckoutReminder).(email.CheckoutReminderData)
	checkoutOwing := checkout
	checkoutOwing.Outstanding = email.Money(16275)

	request := email.Sample(email.PaymentRequest).(email.PaymentRequestData)
	refused := request
	refused.BalanceRefused = true
	refused.Amount = email.Money(16275)

	return []shot{
		{email.BookingConfirmation, "paid-in-full", paidInFull},
		{email.BookingConfirmation, "phone-nothing-paid", phone},
		{email.BookingConfirmation, "balance-not-scheduled", shortNotice},
		{email.OwnerNotification, "phone-nothing-paid", ownerPhone},
		{email.CancellationRefund, "nothing-refunded", cancelNothing},
		{email.CancellationRefund, "room-lost", roomLost},
		{email.CancellationRefund, "paid-after-cancelling", paidAfter},
		{email.CheckoutReminder, "balance-outstanding", checkoutOwing},
		{email.PaymentRequest, "balance-refused", refused},
	}
}
