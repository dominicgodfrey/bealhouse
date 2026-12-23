package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	stripe "github.com/stripe/stripe-go/v86"
)

// Stripe's list, read page by page to its end and handed on oldest first, each
// event still able to say what it asks for.
func TestStripesEventsAreReadToTheLastPageOldestFirst(t *testing.T) {
	since := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	one := func(id, code string) string { return string(event(id, eventPaymentSucceeded, succeeded(code))) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/v1/events" {
			t.Errorf("asked %s %s", r.Method, r.URL.Path)
		}
		if got := q.Get("created[gte]"); got != fmt.Sprint(since.Unix()) {
			t.Errorf("asked for events since %q", got)
		}
		for i, want := range EventTypes {
			if got := q.Get(fmt.Sprintf("types[%d]", i)); got != want {
				t.Errorf("types[%d] = %q, want %q", i, got, want)
			}
		}
		if q.Get("starting_after") == "" {
			_, _ = fmt.Fprintf(w, `{"object":"list","has_more":true,"data":[%s,%s]}`,
				one("evt_3", "BH-THREE3"), one("evt_2", "BH-TWOTWO"))
			return
		}
		_, _ = fmt.Fprintf(w, `{"object":"list","has_more":false,"data":[%s]}`, one("evt_1", "BH-ONEONE"))
	}))
	defer srv.Close()

	retries := int64(0)
	s := &Stripe{client: stripe.NewClient("sk_test_local", stripe.WithBackends(
		stripe.NewBackendsWithConfig(&stripe.BackendConfig{URL: stripe.String(srv.URL), MaxNetworkRetries: &retries})))}

	got, err := s.Events(context.Background(), since)
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, ev := range got {
		d, err := ev.Delivery()
		if err != nil || d.Action != Charged || d.Charge.EventID != ev.ID {
			t.Fatalf("%s: %+v, %v", ev.ID, d, err)
		}
		codes = append(codes, d.Charge.BookingCode)
	}
	if want := []string{"BH-ONEONE", "BH-TWOTWO", "BH-THREE3"}; !slices.Equal(codes, want) {
		t.Errorf("read %v, want %v", codes, want)
	}
}

// With nobody to ask there is nothing to hear, and that is not a failure: the
// hold sweep runs behind this every minute.
func TestNoProcessorHasNoEvents(t *testing.T) {
	for _, source := range []EventSource{Disabled{}, &Fake{}} {
		if got, err := source.Events(context.Background(), time.Now()); err != nil || len(got) != 0 {
			t.Errorf("%T: %v, %v", source, got, err)
		}
	}
}
