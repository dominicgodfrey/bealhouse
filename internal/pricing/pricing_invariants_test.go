package pricing_test

import (
	"math/big"
	"os"
	"strconv"
	"sync"
	"testing"

	"bealhouse/internal/pricing"
)

// The arithmetic half of the money invariants. The numbers are shared with
// the half that drives the real booking and payment code
// (internal/httpx/money_invariants_test.go):
//
//	A1  deposit + balance = total, and total = room + tax. The deposit is half
//	    the total, the odd cent on the deposit's side.
//	A2  Tax is the exact product rounded to the nearest cent, half a cent up.
//	A3  A cancellation returns what was paid less the larger of the penalty and
//	    the processor's cut: never below zero, never more than was paid, and
//	    never so much that the inn keeps less than the processor took.
//	A4  Paying more never returns less, and cancelling in time never returns
//	    less than cancelling late.
//	A5  None of it overflows at the largest stay the owner can write down.
//
// Every one is checked against arithmetic of unbounded size (math/big) written
// from the definition rather than from the code: a different formula, not a
// copy of the same one.
//
// The ordinary run takes every amount from nothing to $2,000.00 at the rates
// that matter. BEALHOUSE_INVARIANTS set to anything takes every amount at every
// rate the settings screen can hold, which is some minutes.

const (
	scale     = 100_000
	everyCent = 200_000 // $2,000.00

	// What the settings screen accepts (console.SaveSettings).
	maxTaxRate  = 25_000
	maxKeptRate = 99_999

	// One night's price is a Postgres integer, and the owner's longest stay is
	// a year.
	maxNightly = 1<<31 - 1
	maxNights  = 365
)

func deep() bool { return os.Getenv("BEALHOUSE_INVARIANTS") != "" }

// reference is the arithmetic done again without int64.
type reference struct{ a, b, c big.Int }

// tax is base*rate/scale to the nearest cent, a half going up: the floor of
// (2*base*rate + scale) / (2*scale).
func (r *reference) tax(base, rate int64) int64 {
	r.a.SetInt64(base)
	r.b.SetInt64(rate)
	r.a.Mul(&r.a, &r.b)
	r.a.Lsh(&r.a, 1)
	r.b.SetInt64(scale)
	r.a.Add(&r.a, &r.b)
	r.c.Quo(&r.a, r.b.SetInt64(2*scale))
	return r.c.Int64()
}

// refund is the most whole cents that leave the inn at least rate of what was
// paid, and at least half the total when the guest cancelled late: the smaller
// of floor(paid * (1-rate)) and floor(paid - total/2), never below zero.
func (r *reference) refund(total, paid int64, late bool, rate int64) int64 {
	r.a.SetInt64(paid)
	r.b.SetInt64(scale - rate)
	r.a.Mul(&r.a, &r.b)
	r.c.Quo(&r.a, r.b.SetInt64(scale))
	out := r.c.Int64()
	if late {
		// floor((2*paid - total) / 2), Euclidean so it floors below zero too.
		r.a.SetInt64(paid)
		r.a.Lsh(&r.a, 1)
		r.a.Sub(&r.a, r.b.SetInt64(total))
		r.c.Div(&r.a, r.b.SetInt64(2))
		out = min(out, r.c.Int64())
	}
	return max(out, 0)
}

// quoteProblem holds one quote to A1 and A2.
func quoteProblem(q pricing.Quote, base, wantTax int64) string {
	switch {
	case q.RoomSubtotalCents != base || q.TaxableCents != base:
		return "A1: the nights do not add up to the room subtotal"
	case q.TaxCents != wantTax:
		return "A2: tax " + strconv.FormatInt(q.TaxCents, 10) + ", want " + strconv.FormatInt(wantTax, 10)
	case q.TotalCents != base+wantTax:
		return "A1: total is not room plus tax"
	case q.DepositCents+q.BalanceCents != q.TotalCents:
		return "A1: deposit and balance do not make the total"
	case q.DepositCents-q.BalanceCents != q.TotalCents%2:
		return "A1: the deposit is not half the total with the odd cent on it"
	case q.ChargeAtBooking(false) != q.DepositCents || q.ChargeAtBooking(true) != q.TotalCents:
		return "A1: the amount taken at booking is neither the deposit nor the total"
	}
	return ""
}

func TestInvariantA1A2EveryAmountAtTheRatesInUse(t *testing.T) {
	// New Hampshire's rate now, its neighbours, none, the most the screen
	// takes, and rates that do not divide anything evenly.
	rates := []int64{0, 1, 333, 8500, 8501, 9000, 24_999, maxTaxRate}
	var ref reference
	nights := make([]int64, 1)
	for _, rate := range rates {
		for base := int64(0); base <= everyCent; base++ {
			nights[0] = base
			q := pricing.Compute(pricing.Input{NightlyCents: nights, TaxRate: pricing.Rate(rate)})
			if p := quoteProblem(q, base, ref.tax(base, rate)); p != "" {
				t.Fatalf("room %d at rate %d: %s (%+v)", base, rate, p, q)
			}
		}
	}
}

// Every amount at every rate: 5,000 million quotes, checked against the
// definition of rounding to nearest in products too small to overflow, and one
// in every 997 against math/big as well.
func TestInvariantA1A2EveryAmountAtEveryRate(t *testing.T) {
	if !deep() {
		t.Skip("set BEALHOUSE_INVARIANTS to run every rate")
	}
	eachRate(t, maxTaxRate, func(rate int64) string {
		var ref reference
		nights := make([]int64, 1)
		for base := int64(0); base <= everyCent; base++ {
			nights[0] = base
			q := pricing.Compute(pricing.Input{NightlyCents: nights, TaxRate: pricing.Rate(rate)})

			// Nearest: no more than half a cent from the exact product, and at
			// exactly half, above it.
			off := 2 * (q.TaxCents*scale - base*rate)
			if off <= -scale || off > scale {
				return "room " + strconv.FormatInt(base, 10) + ": A2: tax is not the nearest cent"
			}
			if (base+rate)%997 == 0 {
				if want := ref.tax(base, rate); q.TaxCents != want {
					return "room " + strconv.FormatInt(base, 10) + ": A2: tax differs from math/big"
				}
			}
			if p := quoteProblem(q, base, q.TaxCents); p != "" {
				return "room " + strconv.FormatInt(base, 10) + ": " + p
			}
		}
		return ""
	})
}

// refundProblem holds one cancellation to A3.
func refundProblem(ref *reference, q pricing.Quote, paid int64, late bool, rate int64) string {
	got := q.Refund(paid, late, pricing.Rate(rate))
	if want := ref.refund(q.TotalCents, paid, late, rate); got != want {
		return "A3: returns " + strconv.FormatInt(got, 10) + ", want " + strconv.FormatInt(want, 10)
	}
	if got < 0 || got > paid {
		return "A3: returns more than was paid, or less than nothing"
	}
	if kept := paid - got; kept*scale < paid*rate {
		return "A3: the inn keeps less than the processor took"
	}
	return ""
}

func TestInvariantA3EveryTotal(t *testing.T) {
	rates := []int64{0, 1, 2900, 3000, 50_000, maxKeptRate}
	if deep() {
		rates = nil
		for r := int64(0); r <= maxKeptRate; r += 111 {
			rates = append(rates, r)
		}
	}
	var ref reference
	nights := make([]int64, 1)
	for total := int64(0); total <= everyCent; total++ {
		nights[0] = total
		q := pricing.Compute(pricing.Input{NightlyCents: nights})
		for _, rate := range rates {
			for _, paid := range [...]int64{q.DepositCents, q.TotalCents} {
				for _, late := range [...]bool{false, true} {
					if p := refundProblem(&ref, q, paid, late, rate); p != "" {
						t.Fatalf("total %d paid %d late %v rate %d: %s", total, paid, late, rate, p)
					}
				}
			}
		}
	}
}

// Every total up to a small one, every amount that could have been paid
// towards it, in time and late: where an off-by-one would show and where A4,
// which compares neighbours, means something.
func TestInvariantA3A4EverySmallCase(t *testing.T) {
	most, step := int64(60), int64(1501)
	if deep() {
		most, step = 150, 37
	}
	var ref reference
	for rate := int64(0); rate <= maxKeptRate; rate += step {
		for total := int64(0); total <= most; total++ {
			q := pricing.Compute(pricing.Input{NightlyCents: []int64{total}})
			var before [2]int64
			for paid := int64(0); paid <= total; paid++ {
				for i, late := range [...]bool{false, true} {
					if p := refundProblem(&ref, q, paid, late, rate); p != "" {
						t.Fatalf("total %d paid %d late %v rate %d: %s", total, paid, late, rate, p)
					}
					got := q.Refund(paid, late, pricing.Rate(rate))
					if got < before[i] {
						t.Fatalf("A4: total %d rate %d late %v: paying %d returns %d, a cent less returned %d",
							total, rate, late, paid, got, before[i])
					}
					before[i] = got
				}
				if before[1] > before[0] {
					t.Fatalf("A4: total %d rate %d paid %d: late returns %d, in time only %d",
						total, rate, paid, before[1], before[0])
				}
			}
		}
	}
}

// A5, and the rest over stays of any size: up to a year of nights at any price
// a night can have. The seeds run with the ordinary tests;
// `go test -fuzz FuzzInvariantsAnyStay ./internal/pricing` looks further.
func FuzzInvariantsAnyStay(f *testing.F) {
	f.Add(uint16(1), uint32(1), uint32(0), uint32(8500), uint32(3000), uint64(0))
	f.Add(uint16(2), uint32(20_000), uint32(7), uint32(8500), uint32(3000), uint64(21_700))
	f.Add(uint16(31), uint32(33_333), uint32(101), uint32(8501), uint32(2999), uint64(1<<40))
	f.Add(uint16(maxNights-1), uint32(maxNightly-1), uint32(0), uint32(maxTaxRate), uint32(maxKeptRate), uint64(1<<62))

	f.Fuzz(func(t *testing.T, n uint16, price, step, taxRate, keptRate uint32, pay uint64) {
		nights := make([]int64, 1+int(n)%maxNights)
		var sum big.Int
		for i := range nights {
			nights[i] = 1 + (int64(price)+int64(i)*int64(step))%maxNightly
			sum.Add(&sum, big.NewInt(nights[i]))
		}
		if !sum.IsInt64() {
			t.Fatalf("A5: %d nights do not fit", len(nights))
		}
		tax := int64(taxRate) % (maxTaxRate + 1)
		kept := int64(keptRate) % (maxKeptRate + 1)

		var ref reference
		base := sum.Int64()
		q := pricing.Compute(pricing.Input{NightlyCents: nights, TaxRate: pricing.Rate(tax)})
		if p := quoteProblem(q, base, ref.tax(base, tax)); p != "" {
			t.Fatalf("%d nights, room %d, rate %d: %s", len(nights), base, tax, p)
		}
		if q.Nights != len(nights) {
			t.Fatalf("%d nights counted as %d", len(nights), q.Nights)
		}

		some := int64(pay % uint64(q.TotalCents+1))
		for _, paid := range []int64{0, some, q.DepositCents, q.TotalCents} {
			for _, late := range []bool{false, true} {
				got := q.Refund(paid, late, pricing.Rate(kept))
				if want := ref.refund(q.TotalCents, paid, late, kept); got != want {
					t.Fatalf("A3: total %d paid %d late %v rate %d: returns %d, want %d",
						q.TotalCents, paid, late, kept, got, want)
				}
			}
		}
	})
}

// eachRate runs check for every rate up to most, on two cores.
func eachRate(t *testing.T, most int64, check func(rate int64) string) {
	t.Helper()
	rates := make(chan int64)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for rate := range rates {
				if t.Failed() {
					continue
				}
				if p := check(rate); p != "" {
					t.Errorf("rate %d: %s", rate, p)
				}
			}
		}()
	}
	for rate := int64(0); rate <= most; rate++ {
		rates <- rate
	}
	close(rates)
	wg.Wait()
}
