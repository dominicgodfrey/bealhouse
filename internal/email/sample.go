package email

import "time"

// Sample is one filled-in payload per message, for the console's preview.
//
// The console renders a template against this rather than against a real
// booking, and that is deliberate on two counts. A preview must work on an inn
// that has taken no bookings yet — which is every inn on its first day, and
// exactly when somebody is writing this copy. And a preview of a real guest's
// stay would put their name and their money on a screen for no reason, in the
// one place on this system where nobody is asking about them.
//
// The figures are invented and look it: a code that is obviously a sample, a
// guest called Sample, round-ish numbers. An owner reading the preview should
// never wonder for a moment whether they are looking at a real reservation.
//
// Every field the payload carries is filled, including the optional ones. A
// preview whose ManageURL happened to be empty would show a template without
// its button and teach the owner that there isn't one — the interesting half of
// these templates is precisely the part that only appears when a field is set.
func Sample(name string) any {
	const (
		code  = "SAMPLE"
		guest = "Sample Guest"
	)
	// Written by Day and Money, the formatters the real payloads go through,
	// so the preview shows dates and amounts the way a guest will get them.
	// Typed out by hand they were "Friday, 12 June 2026" in the preview and
	// "Friday, June 12, 2026" in the inbox.
	arrive := time.Date(2026, time.June, 12, 0, 0, 0, 0, time.UTC)
	var (
		in       = Day(arrive)
		out      = Day(arrive.AddDate(0, 0, 2))
		chargeOn = Day(arrive.AddDate(0, 0, -7))
		half     = Money(16275)
		total    = Money(32550)
	)
	rooms := []string{"The Cornice Room"}

	switch name {
	case BookingConfirmation:
		return BookingConfirmationData{
			Code:      code,
			GuestName: guest,
			Rooms:     rooms,
			Checkin:   in,
			Checkout:  out,
			Nights:    "2",
			PaidNow:   half,
			Total:     total,

			// Set, so the preview shows the deposit shape. A stay paid in full
			// leaves both empty and the template says so instead — which is the
			// branch worth seeing, since getting it wrong tells a guest with
			// money outstanding that they are paid up.
			BalanceDue:      half,
			BalanceChargeOn: chargeOn,

			// The shape booking.Links.URL writes, token and all.
			ManageURL: "https://example.test/booking/SAMPLE?t=sample-token",
		}

	case OwnerNotification:
		return OwnerNotificationData{
			Code:       code,
			GuestName:  guest,
			GuestEmail: "sample.guest@example.test",
			Rooms:      rooms,
			Checkin:    in,
			Checkout:   out,
			Nights:     "2",
			PaidNow:    half,
			Total:      total,
		}

	case OwnerBalanceFailed:
		return OwnerBalanceFailedData{
			Code:        code,
			GuestName:   guest,
			GuestEmail:  "sample.guest@example.test",
			Checkin:     in,
			Checkout:    out,
			Outstanding: half,
		}

	case BalanceReceipt:
		return BalanceReceiptData{
			Code:      code,
			GuestName: guest,
			Amount:    half,
			Total:     total,
			Checkin:   in,
			Checkout:  out,
		}

	case BalanceFailed:
		return BalanceFailedData{
			Code:        code,
			GuestName:   guest,
			Outstanding: half,
			Checkin:     in,
			Checkout:    out,
		}

	case CancellationRefund:
		return CancellationRefundData{
			Code:      code,
			GuestName: guest,
			Refunded:  Money(15783),
			Checkin:   in,
			Checkout:  out,
		}

	case CheckoutReminder:
		return CheckoutReminderData{
			Code:         code,
			GuestName:    guest,
			Rooms:        rooms,
			Checkin:      in,
			Checkout:     out,
			Nights:       "2",
			CheckoutTime: "11am",
		}

	case PaymentRequest:
		return PaymentRequestData{
			Code:      code,
			GuestName: guest,
			Rooms:     rooms,
			Checkin:   in,
			Checkout:  out,
			Nights:    "2",
			Amount:    total,
			Total:     total,
			PayURL:    "https://example.test/bookings/SAMPLE/pay",
		}

	case RefundSent:
		return RefundSentData{
			Code:      code,
			GuestName: guest,
			Refunded:  Money(5000),
			Checkin:   in,
			Checkout:  out,
		}

	case OwnerRefundFailed:
		return OwnerRefundFailedData{
			Code:       code,
			GuestName:  guest,
			GuestEmail: "sample.guest@example.test",
			Checkin:    in,
			Checkout:   out,
			Amount:     Money(5000),
		}

	default:
		return nil
	}
}

// Preview renders copy that has not been saved yet.
//
// The point is to answer "what will this look like" before committing to it,
// so it takes the subject and body from the editor rather than reading the
// stored row — previewing only what is already saved would answer the question
// after it stopped being interesting.
//
// It goes through Parse for the same reason every save does: copy that will not
// compile has to fail here, in front of the person who typed it, rather than at
// send time, which is after a guest's card has been charged and with nothing on
// screen to connect the failure to the sentence that caused it.
//
// The layout is the shipped one, exactly as in Render — so what the owner sees
// is the letterhead a guest gets, and not a fragment floating on its own.
func (r *Renderer) Preview(name, subject, body string) (Message, error) {
	set, err := Parse(name, subject, body)
	if err != nil {
		return Message{}, err
	}
	return r.assemble(set, name, Sample(name))
}
