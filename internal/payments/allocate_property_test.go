package payments

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// However the money came in and however much has gone back already, one
// request's slices add up to exactly what it asked for (or to everything left,
// with the rest reported short), no slice takes more than its payment still
// holds, and nothing is invented: what goes back across every request never
// exceeds what was collected. Random ledgers, a fixed seed so a failure
// reproduces.
func TestRefundSlicesAlwaysSumExactly(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 2027))

	for round := range 20000 {
		var l ledger
		var collectedTotal int64
		for i := range 1 + r.IntN(3) {
			amount := 1 + r.Int64N(200000)
			l.charges = append(l.charges, collected{StripeID: fmt.Sprintf("pi_%d", i), AmountCents: amount})
			collectedTotal += amount
		}

		// Some earlier refunds, each within what its payment still held.
		for i := range r.IntN(3) {
			left := l.left()
			c := left[r.IntN(len(left))]
			if c.AmountCents <= 0 {
				continue
			}
			l.refunds = append(l.refunds, refunded{
				AmountCents: 1 + r.Int64N(c.AmountCents),
				From:        c.StripeID,
				Request:     fmt.Sprintf("earlier_%d", i),
			})
		}

		var available int64
		before := map[string]int64{}
		for _, c := range l.left() {
			available += c.AmountCents
			before[c.StripeID] = c.AmountCents
		}

		target := r.Int64N(collectedTotal + 2) // zero is "everything left"
		from := ""
		if r.IntN(2) == 0 {
			from = l.charges[r.IntN(len(l.charges))].StripeID
		}

		parts, short := l.allocate("this", target, from)

		var sum int64
		for _, p := range parts {
			if p.AmountCents <= 0 {
				t.Fatalf("round %d: a slice of %d", round, p.AmountCents)
			}
			if p.AmountCents > before[p.StripeID] {
				t.Fatalf("round %d: %d taken from %s, which held %d", round, p.AmountCents, p.StripeID, before[p.StripeID])
			}
			sum += p.AmountCents
		}

		want := target
		if target == 0 {
			want = available
		}
		if sum+short != want {
			t.Fatalf("round %d: slices %d + short %d != asked %d", round, sum, short, want)
		}
		if sum > available {
			t.Fatalf("round %d: sent %d with only %d left", round, sum, available)
		}

		// Recorded and run again, the same request sends nothing more.
		for _, p := range parts {
			l.refunds = append(l.refunds, refunded{AmountCents: p.AmountCents, From: p.StripeID, Request: "this"})
		}
		if again, _ := l.allocate("this", target, from); target != 0 && len(again) != 0 {
			t.Fatalf("round %d: a retry of a finished request sent %v", round, again)
		}
	}
}
