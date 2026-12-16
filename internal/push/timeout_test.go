package push

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// A push service that takes the request and never answers must cost one
// notification a retry, not the whole queue (SWEEP-1).
//
// The job runner runs one job at a time, and the hold sweeper, the balance
// charges, refunds and every guest email wait behind whatever is running. Sent
// with no deadline of its own, a stalled push service held that one job — and
// so all of them — until the process restarted: holds stopped expiring and the
// rooms they held stayed off sale.
func TestAPushServiceThatNeverAnswersDoesNotHoldTheQueue(t *testing.T) {
	release := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer stalled.Close()
	defer close(release)

	old := sendTimeout
	sendTimeout = 200 * time.Millisecond
	defer func() { sendTimeout = old }()

	private, public, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatalf("generating VAPID keys: %v", err)
	}
	sender := VAPID{Public: public, Private: private, Subject: "mailto:owner@example.test"}

	done := make(chan error, 1)
	go func() {
		// The job's own context, which nothing cancels short of a shutdown.
		done <- sender.Send(context.Background(), browser(t, stalled.URL), Notification{Title: "A new booking"})
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a push service that never answered was reported as delivered")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Send was still waiting on a push service that never answers")
	}
}

// browser is a subscription with real keys, so the payload encrypts and the
// request actually goes out.
func browser(t *testing.T, endpoint string) Subscription {
	t.Helper()

	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generating the browser key: %v", err)
	}
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		t.Fatalf("generating the auth secret: %v", err)
	}
	return Subscription{
		Endpoint: endpoint,
		P256dh:   base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(secret),
		Label:    "test phone",
	}
}
