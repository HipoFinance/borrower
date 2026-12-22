package borrower

import (
	"math/big"
	"testing"
)

// The treasury's recovery release (contract d99b494) keeps get_treasury_state at 39 values. Index 30, which
// reads 0 on the treasury before it, becomes the stored maximum stake, and index 34 becomes the pool floor
// rate derived from the measured rates. The borrower has no way to tell the two treasuries apart, so every
// test here runs on both shapes: the live one (index 30 at 0, the governor's 570 at index 34) and the new one
// (index 30 at 3,000,000, about 615 at index 34).

// limitsStateOf is a 39-value state with the minimum loan, the stored maximum stake and the pool floor rate.
func limitsStateOf(minLoan, maxStakeLimit, poolFloorRate int64) BidState {
	return ReadBidState(with(seatStateOf(39), map[int]any{
		minLoanIndex: bi(minLoan), maxStakeLimitIndex: bi(maxStakeLimit), poolFloorRateIndex: bi(poolFloorRate),
	}))
}

func TestStoredMaximumStakeLowersTheCeiling(t *testing.T) {
	for _, c := range []struct {
		minLoan, maxStakeLimit, want string
	}{
		{"700000", "0", "3150000"},       // no stored maximum: the live ceiling
		{"700000", "3000000", "3000000"}, // the first range of the release
		{"700000", "4000000", "3150000"}, // above the factor term it changes nothing
		{"700000", "3150000", "3150000"},
		{"0", "3000000", "0"}, // a minimum of 0 refuses every bid, as the contract's ceiling does
	} {
		got := StakeCeiling(gram(t, c.minLoan), gram0(c.maxStakeLimit), mainnetMaxStake, mainnetFactor)
		if got.Cmp(gram(t, c.want)) != 0 {
			t.Errorf("ceiling at minimum %v, maximum %v: %v, want %v GRAM", c.minLoan, c.maxStakeLimit, got, c.want)
		}
	}
	// The network's max_stake still binds below a larger stored maximum.
	if got := StakeCeiling(gram(t, "700000"), gram(t, "9000000"), gram(t, "2000000"), mainnetFactor); got.Cmp(gram(t, "2000000")) != 0 {
		t.Errorf("config max_stake under the stored maximum: %v", got)
	}
	// StakeCeiling does not change its inputs.
	maxStakeLimit := gram(t, "3000000")
	StakeCeiling(gram(t, "700000"), maxStakeLimit, mainnetMaxStake, mainnetFactor)
	if maxStakeLimit.Cmp(gram(t, "3000000")) != 0 {
		t.Error("StakeCeiling changed its input")
	}

	// Read from get_treasury_state, on both shapes.
	for _, c := range []struct {
		maxStakeLimit int64
		ceiling       string
	}{{0, "3150000"}, {3000000, "3000000"}} {
		b := limitsStateOf(700000, c.maxStakeLimit, 615000)
		if b.NoBid != "" || !b.Limits || b.Floors != nil {
			t.Fatalf("index 30 at %v: %+v", c.maxStakeLimit, b)
		}
		if b.MaxStakeLimit.Cmp(gram0(big.NewInt(c.maxStakeLimit).String())) != 0 {
			t.Errorf("index 30 at %v read as %v", c.maxStakeLimit, b.MaxStakeLimit)
		}
		l := NewSizeLimits(b.MinLoan, b.MaxStakeLimit, mainnetMaxStake, mainnetFactor)
		if l.Ceiling.Cmp(gram(t, c.ceiling)) != 0 {
			t.Errorf("index 30 at %v: ceiling %v, want %v GRAM", c.maxStakeLimit, l.Ceiling, c.ceiling)
		}
	}
	// Out of range, or not a number, holds the bid.
	for _, v := range []any{bi(-1), new(big.Int).Lsh(bi(1), 32), nil} {
		if b := ReadBidState(with(seatStateOf(39), map[int]any{29: bi(700000), 30: v})); b.NoBid == "" {
			t.Errorf("maximum stake %v: bid", v)
		}
	}

	// A stake the live ceiling lets through is refused under a stored maximum of 3,000,000, with a loan that
	// fits under it.
	held := gram(t, "2000")
	loan := gram(t, "2999000")
	live := NewSizeLimits(gram(t, "700000"), new(big.Int), mainnetMaxStake, mainnetFactor)
	stored := NewSizeLimits(gram(t, "700000"), gram(t, "3000000"), mainnetMaxStake, mainnetFactor)
	if why, _ := live.CheckCeiling(loan, held, nil); why != "" {
		t.Fatalf("3,001,000 under the live ceiling: %q", why)
	}
	why, suggested := stored.CheckCeiling(loan, held, nil)
	if why == "" || suggested == nil || suggested.Cmp(gram(t, "2998000")) != 0 {
		t.Errorf("3,001,000 under a stored maximum of 3,000,000: %q, suggested %v", why, suggested)
	}
	// A cap below the lower ceiling is sent as that ceiling, which is what the treasury stores.
	if sent, raised := stored.SendCap(gram(t, "1000000")); !raised || sent.Cmp(gram(t, "3000000")) != 0 {
		t.Errorf("max_stake 1,000,000 under a stored maximum: sent %v", sent)
	}
	if sent, raised := stored.SendCap(gram(t, "3100000")); raised || sent.Cmp(gram(t, "3100000")) != 0 {
		t.Errorf("max_stake 3,100,000 over the ceiling: sent %v", sent)
	}
}

// Read as the retired stake_cap_floor, a stored maximum of 3,000,000 would raise a borrower's cap of 1,000,000
// to it. In limits mode the floors are not read, so it lowers the ceiling and never raises a cap.
func TestIndex30IsNeverACapFloorInLimitsMode(t *testing.T) {
	configured := gram(t, "1000000")
	for _, maxStakeLimit := range []int64{0, 3000000} {
		b := limitsStateOf(700000, maxStakeLimit, 615000)
		if b.Floors != nil {
			t.Fatalf("index 30 at %v: floors %+v in limits mode", maxStakeLimit, b.Floors)
		}
		if got, raised := FloorCap(configured, b.Floors); raised || got.Cmp(configured) != 0 {
			t.Errorf("index 30 at %v: FloorCap raised the cap to %v", maxStakeLimit, got)
		}
		// What RequestLoan sends: the ceiling's raise first, the floor's otherwise.
		l := NewSizeLimits(b.MinLoan, b.MaxStakeLimit, mainnetMaxStake, mainnetFactor)
		sent, raised := l.SendCap(configured)
		if !raised {
			sent, _ = FloorCap(configured, b.Floors)
		}
		if sent.Cmp(l.Ceiling) != 0 {
			t.Errorf("index 30 at %v: sent cap %v, want the ceiling %v", maxStakeLimit, sent, l.Ceiling)
		}
	}
	// Before the limits (35 values) index 30 is still the stake cap floor, as v3.0.0 reads it.
	b := ReadBidState(with(seatStateOf(35), map[int]any{30: bi(3000000)}))
	if b.Floors == nil || b.Floors.StakeCapFloor.Cmp(gram(t, "3000000")) != 0 {
		t.Errorf("35 values: floors %+v", b.Floors)
	}
}

// After a settlement the pool floor rate can rise up to 25% (or fall up to 10%) while bids are open, but a
// standing request keeps the min_payment it was placed with, and decide_loan_requests and recovery read that.
// The standing check sizes the collateral on it, so a floor that rose is no reason to re-send; one that fell is
// sent again at the lower floor (SeatFloorFell, the owner's choice of 2026-12-22).
func TestStandingSeatRequestKeepsItsOwnPoolFloor(t *testing.T) {
	reads := 0
	counting := func(*big.Int) *big.Int { reads++; return gram(t, "101") }
	in := testSeatInputs(t)
	in.Limits = true
	in.Cfg.MaxPoolRate = bi(1250000)
	in.Punishment = counting

	sized := func(rate int64) (SeatTerms, *big.Int) {
		t.Helper()
		in.RPool = bi(rate)
		terms, why := PlanSeatTerms(in)
		if why != "" {
			t.Fatal(why)
		}
		b := SizeSeatBid(in, terms, terms.FBid)
		if !b.OK {
			t.Fatal(b.Refusal)
		}
		return terms, b.Collateral
	}
	fee := gram(t, "0.728")                            // the live request fee
	for _, placedAt := range []int64{570000, 615000} { // the live governor's rate, and the measured one
		placedTerms, placed := sized(placedAt)
		standing := LoadRequest(seatRequestCell(placedTerms.FBid, in.Loan, placedTerms.Pool))
		standing.StakeAmount = new(big.Int).Set(placed)

		// The same floor: the collateral already sized, with no second punishment read.
		reads = 0
		if need, ok := StandingSeatCollateral(in, placedTerms, &standing, placedTerms.FBid, placed); !ok ||
			need != placed || reads != 0 {
			t.Errorf("placed at %v, same floor: need %v, ok %v, %d reads", placedAt, need, ok, reads)
		}

		// A fall is sent again at the lower floor (SeatFloorFell), so only a rise keeps the placed collateral.
		if fellTerms, _ := sized(placedAt * 9 / 10); !SeatFloorFell(&standing, fellTerms, fee) {
			t.Errorf("placed at %v: a floor 10%% lower is not seen as a fall", placedAt)
		}
		if roseTerms, _ := sized(placedAt * 5 / 4); SeatFloorFell(&standing, roseTerms, fee) {
			t.Errorf("placed at %v: a floor 25%% higher is seen as a fall", placedAt)
		}
		if sameTerms, _ := sized(placedAt); SeatFloorFell(&standing, sameTerms, fee) {
			t.Errorf("placed at %v: the same floor is seen as a fall", placedAt)
		}
		// A rounding step: 1 nanoGRAM per GRAM less saves 0.001 GRAM on 1,000,000, under the request fee.
		if stepTerms, _ := sized(placedAt - 1); SeatFloorFell(&standing, stepTerms, fee) {
			t.Errorf("placed at %v: a fall of one step, under the request fee, is resent", placedAt)
		}
		for _, movedTo := range []int64{placedAt * 5 / 4} {
			terms, current := sized(movedTo)
			if !standing.UnchangedSeatLimits(in.Loan, terms.FBid, 100, bi(0)) {
				t.Fatalf("placed at %v, floor at %v: the moved floor changed the request", placedAt, movedTo)
			}
			need, ok := StandingSeatCollateral(in, terms, &standing, terms.FBid, current)
			if !ok || need.Cmp(placed) != 0 {
				t.Errorf("placed at %v, floor at %v: need %v, want the placed %v", placedAt, movedTo, need, placed)
			}
			if movedTo > placedAt && standing.StakeAmount.Cmp(current) >= 0 {
				t.Errorf("placed at %v, floor at %v: the current floor's collateral does not rise, so this test "+
					"proves nothing", placedAt, movedTo)
			}
			// Less than the placed collateral is still short, whatever the current floor needs.
			if short := new(big.Int).Sub(placed, bi(1)); short.Cmp(need) >= 0 {
				t.Errorf("placed at %v, floor at %v: %v covers %v", placedAt, movedTo, short, need)
			}
		}

		// A higher punishment still needs a top-up of the standing request.
		terms, current := sized(placedAt * 5 / 4)
		// Config 40 gives both the flat part the sizing starts from and the punishment it checks.
		in.Flat, in.Punishment = gram(t, "111"), func(*big.Int) *big.Int { return gram(t, "111") }
		if need, ok := StandingSeatCollateral(in, terms, &standing, terms.FBid, current); !ok ||
			standing.StakeAmount.Cmp(need) >= 0 {
			t.Errorf("placed at %v: a punishment 10 GRAM higher is covered by %v (need %v)", placedAt,
				standing.StakeAmount, need)
		}
		in.Flat, in.Punishment = gram(t, "101"), counting
	}
}

// The pool floor rate of both shapes passes ReadBidState and sizes min_payment as the contract does,
// ceil(index 34 x loan / 10^9).
func TestPoolFloorRateOnBothShapes(t *testing.T) {
	loan := gram(t, "1000000")
	for _, c := range []struct {
		rate int64
		want string
	}{{570000, "570000000000"}, {615000, "615000000000"}, {614999, "614999000000"}} {
		b := limitsStateOf(700000, 0, c.rate)
		if b.NoBid != "" || b.PoolFloorRate.Cmp(bi(c.rate)) != 0 {
			t.Fatalf("rate %v: %+v", c.rate, b)
		}
		if got := PoolFloorFor(b.PoolFloorRate, loan); got.Cmp(num(t, c.want)) != 0 {
			t.Errorf("rate %v: pool floor %v, want %v", c.rate, got, c.want)
		}
	}
}

// A bad index 30 leaves both limits unset, so RequestLoan, which builds the size limits before it reads NoBid,
// reports the read and does not dereference a nil maximum stake.
func TestBadMaximumStakeLeavesBothLimitsUnset(t *testing.T) {
	for _, maxStakeLimit := range []int64{-1, 1 << 32} {
		b := limitsStateOf(700000, maxStakeLimit, 617169)
		if b.NoBid == "" || b.MinLoan != nil || b.MaxStakeLimit != nil {
			t.Errorf("index 30 at %v: NoBid %q, MinLoan %v, MaxStakeLimit %v", maxStakeLimit, b.NoBid, b.MinLoan,
				b.MaxStakeLimit)
		}
	}
}

// A resend made because the floor fell carries the same fee and no more collateral. A view that still shows the
// old request, at its higher stored floor, must not settle it, or the next pass sees the fall again and sends
// another request fee, every poll while the view lags.
func TestStaleViewDoesNotSettleAFloorFallResend(t *testing.T) {
	fee, posted := gram(t, "50"), gram(t, "769.169")
	lowered := gram(t, "555.453")
	rec := sendRecord{round: 1, minPayment: fee, collateral: posted, poolFloor: lowered}
	old := Request{SeatFee: fee, StakeAmount: posted, MinPayment: gram(t, "617.169")}
	if rec.settleSeatWith(1, &old, true) {
		t.Error("the old request at the higher stored floor settled the resend")
	}
	resent := Request{SeatFee: fee, StakeAmount: posted, MinPayment: lowered}
	if !rec.settleSeatWith(1, &resent, true) {
		t.Error("the resend at the lower floor did not settle")
	}
	// Old mode records no floor, and settles as before.
	rec.poolFloor = nil
	if !rec.settleSeatWith(1, &old, true) {
		t.Error("with no recorded floor the request did not settle")
	}
}
