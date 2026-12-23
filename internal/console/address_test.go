package console_test

import (
	"context"
	"testing"

	"bealhouse/internal/console"
)

// The console's booking form is not a <form>, so the browser never checks the
// address in it. What the owner typed over the telephone is refused while the
// guest is still on the line, or it is a confirmed stay the guest never hears
// about and nobody is told so.
func TestAPhoneBookingWithAnUnusableAddressIsRefused(t *testing.T) {
	o, tx := ops(t)
	in := manual(t, firstRoomSlug(t, tx), 74, 76)
	in.Email = "ann@gmail,com"
	made, err := o.CreateBooking(context.Background(), in)
	if err == nil {
		t.Fatalf("%s was confirmed for a guest at %q, whom no letter can reach", made.Code, in.Email)
	}
	refusal(t, err, "email")
}

// The contact form promises a reply, and a reply to "ann@gmail" never arrives.
func TestAMessageWithAnUnusableAddressIsRefused(t *testing.T) {
	o, _ := ops(t)
	err := o.SubmitInquiry(context.Background(), console.NewInquiry{
		Name: "Ann", Email: "ann@gmail", Message: "Is the Rose Chamber quiet?",
	})
	refusal(t, err, "email")
}
