package borrower

import (
	"math/big"
	"strings"
	"testing"
)

// Mainnet's config 17: the factor is 4.5 and the largest stake 10,000,000 GRAM.
const mainnetFactor = 294912

var mainnetMaxStake = new(big.Int).Mul(big.NewInt(10_000_000), oneGram)

func limitsAt(t *testing.T, minLoan string) *SizeLimits {
	t.Helper()
	return NewSizeLimits(gram(t, minLoan), new(big.Int), mainnetMaxStake, mainnetFactor)
}

func TestLimitsModeByLength(t *testing.T) {
	savedSeat := seatSeen.Load()
	defer func() { seatSeen.Store(savedSeat); limitsSeen.Store(false) }()
	limitsSeen.Store(false)

	for _, c := range []struct {
		n      int
		limits bool
	}{{35, false}, {36, false}, {38, false}, {39, true}, {40, true}} {
		if LimitsModeOf(c.n) != c.limits {
			t.Errorf("LimitsModeOf(%d) = %v", c.n, !c.limits)
		}
		b := ReadBidState(with(seatStateOf(c.n), map[int]any{29: bi(700000)}))
		if b.Mode != ModeSeat || b.NoBid != "" || b.Limits != c.limits {
			t.Errorf("%d values: %+v", c.n, b)
		}
		if c.limits {
			if b.MinLoan == nil || b.MinLoan.Cmp(gram0("700000")) != 0 || b.Floors != nil {
				t.Errorf("%d values: min loan %v, floors %v", c.n, b.MinLoan, b.Floors)
			}
		} else if b.MinLoan != nil || b.Floors == nil || b.Floors.MinRequestStake.Cmp(gram0("700000")) != 0 {
			t.Errorf("%d values read as v3.0.0 floors: %+v", c.n, b)
		}
	}
	// Index 28 and 31 still mean a floor or a flat fee that this bid does not carry.
	for _, i := range []int{28, 31} {
		if b := ReadBidState(with(seatStateOf(39), map[int]any{i: bi(1)})); b.NoBid == "" {
			t.Errorf("index %d non-zero in limits mode: bid", i)
		}
	}
	// A minimum loan out of range, or not a number, holds the bid.
	for _, v := range []any{bi(-1), new(big.Int).Lsh(bi(1), 32), nil} {
		if b := ReadBidState(with(seatStateOf(39), map[int]any{29: v})); b.NoBid == "" {
			t.Errorf("minimum loan %v: bid", v)
		}
	}

	// Sticky: once 39 values are read, 35 is a failed read, with the answer count left alone.
	seatSeen.Store(false)
	if b := rememberSeat(ReadBidState(seatStateOf(35))); b.NoBid != "" {
		t.Fatalf("35 values before the limits: %+v", b)
	}
	if b := rememberSeat(ReadBidState(seatStateOf(39))); b.Mode != ModeSeat || b.NoBid != "" {
		t.Fatalf("39 values: %+v", b)
	}
	lag := rememberSeat(ReadBidState(seatStateOf(35)))
	if lag.Mode != ModeSeat || lag.NoBid == "" || !strings.Contains(lag.NoBid, "ALERT") {
		t.Errorf("35 values after 39: %+v, want a held bid with an alert, still in seat mode", lag)
	}
	if b := rememberSeat(ReadBidState(seatStateOf(39))); b.NoBid != "" {
		t.Errorf("39 values again: %+v", b)
	}
}

func TestStakeCeiling(t *testing.T) {
	for _, c := range []struct{ minLoan, want string }{{"680000", "3060000"}, {"700000", "3150000"}} {
		got := limitsAt(t, c.minLoan).Ceiling
		if got.Cmp(gram(t, c.want)) != 0 {
			t.Errorf("T at minimum loan %v: %v, want %v GRAM", c.minLoan, got, c.want)
		}
	}
	// The product is above 2^64 and must not wrap.
	big64 := new(big.Int).Lsh(bi(1), 64)
	if new(big.Int).Mul(gram(t, "700000"), bi(mainnetFactor)).Cmp(big64) <= 0 {
		t.Fatal("the product fits in 64 bits, so this test proves nothing")
	}
	// The network's own maximum binds when the factor is raised.
	if got := StakeCeiling(gram(t, "680000"), new(big.Int), mainnetMaxStake, 16*65536); got.Cmp(mainnetMaxStake) != 0 {
		t.Errorf("T with a factor of 16: %v, want the config's max_stake", got)
	}
	// Floor of the division, not the rounded one: 3 nano at a factor of 1.5 is 4.
	if got := StakeCeiling(bi(3), new(big.Int), mainnetMaxStake, 98304); got.Cmp(bi(4)) != 0 {
		t.Errorf("floor(3 x 1.5) = %v", got)
	}
}

func TestMinLoanIsTheLoanAlone(t *testing.T) {
	l := limitsAt(t, "700000")
	loan := gram(t, "699999")
	why := l.CheckMinLoan(loan)
	if why == "" {
		t.Fatal("699,999 GRAM of loan with 2,000 of stake was sent")
	}
	if !strings.Contains(why, "by 1 GRAM") || !strings.Contains(why, "borrow.loan") {
		t.Errorf("message %q does not ask for 1 more GRAM of loan", why)
	}
	// What v3.0.0 checks, loan plus collateral, lets it through.
	floors := &AuctionFloors{MinRequestStake: gram(t, "700000"), StakeCapFloor: new(big.Int)}
	if CheckRequestStakeFloorFor(true, loan, gram(t, "2000"), floors) != "" {
		t.Fatal("the old check was meant to pass this loan")
	}
	if l.CheckMinLoan(gram(t, "700000")) != "" {
		t.Error("a loan at the minimum was refused")
	}
	if (*SizeLimits)(nil).CheckMinLoan(loan) != "" {
		t.Error("a treasury without limits refused a loan")
	}
}

func TestCapStoredAsCeiling(t *testing.T) {
	// What is sent.
	l := limitsAt(t, "680000")
	if got, ok := l.SendCap(gram(t, "2600000")); !ok || got.Cmp(gram(t, "3060000")) != 0 {
		t.Errorf("a cap of 2,600,000 under T 3,060,000 sends %v", got)
	}
	if got, ok := l.SendCap(bi(0)); ok || got.Sign() != 0 {
		t.Errorf("no cap sends %v", got)
	}
	if got, ok := l.SendCap(gram(t, "4000000")); ok || got.Cmp(gram(t, "4000000")) != 0 {
		t.Errorf("a cap above T sends %v", got)
	}

	// What stands.
	loan, fee, pool := gram(t, "1000000"), gram(t, "50"), gram(t, "585")
	standing := func(stored string) *Request {
		r := LoadRequest(seatRequestFull(fee, loan, pool, gram(t, "900"), gram(t, stored)))
		return &r
	}
	rec := sendRecord{round: 1, attempts: 1, minPayment: fee, collateral: gram(t, "900")}
	for _, c := range []struct{ stored, configured string }{
		{"2500000", "2000000"}, // stored before the upgrade, raised to the old floor
		{"2600000", "2600000"},
		{"3060000", "2600000"},
		{"3150000", "2600000"}, // T fell back after being stored at 3,150,000
	} {
		// The rule takes the configured cap and the stored one, never T, so it reads the same at T = 3,060,000
		// and at T = 3,150,000: the cap sent at either is above c, and what stands is what decide uses.
		for _, minLoan := range []string{"680000", "700000"} {
			ceiling := limitsAt(t, minLoan).Ceiling
			r := standing(c.stored)
			if !r.UnchangedSeatLimits(loan, fee, 100, gram(t, c.configured)) {
				t.Errorf("stored %v, c %v at T %v: UnchangedSeat read it as changed", c.stored, c.configured, tlbString(ceiling))
			}
			if !rec.settleSeatLimits(1, r, loan, 100, gram(t, c.configured)) {
				t.Errorf("stored %v, c %v at T %v: settleSeat did not settle", c.stored, c.configured, tlbString(ceiling))
			}
		}
	}
	// A raise of c above the stored cap, no cap against a stored one, and a cap against none, are re-sent.
	for _, c := range []struct{ stored, configured string }{
		{"2500000", "2600000"}, {"3060000", "3100000"}, {"3060000", "0"}, {"0", "2600000"},
	} {
		r := standing(c.stored)
		if r.UnchangedSeatLimits(loan, fee, 100, gram(t, c.configured)) {
			t.Errorf("stored %v, c %v: read as unchanged", c.stored, c.configured)
		}
		if rec.settleSeatLimits(1, r, loan, 100, gram(t, c.configured)) {
			t.Errorf("stored %v, c %v: settled", c.stored, c.configured)
		}
	}
	// No cap stands against no cap.
	if r := standing("0"); !r.UnchangedSeatLimits(loan, fee, 100, bi(0)) {
		t.Error("no cap against no cap read as changed")
	}
	// The other fields still count.
	if r := standing("3060000"); r.UnchangedSeatLimits(loan, gram(t, "51"), 100, gram(t, "2600000")) ||
		r.UnchangedSeatLimits(loan, fee, 101, gram(t, "2600000")) ||
		r.UnchangedSeatLimits(gram(t, "999999"), fee, 100, gram(t, "2600000")) {
		t.Error("a changed fee, share or loan read as unchanged")
	}
}

func TestCeilingRefusesOversizedStake(t *testing.T) {
	l := limitsAt(t, "680000") // T = 3,060,000
	requestFee := num(t, "800000000")
	heldFor := func(loan string) (*big.Int, *big.Int) {
		in := testSeatInputs(t)
		in.Loan, in.Stake, in.Limits = gram(t, loan), gram(t, "2000"), true
		terms, why := PlanSeatTerms(in)
		if why != "" {
			t.Fatal(why)
		}
		b := SizeSeatBid(in, terms, terms.FBid)
		if !b.OK {
			t.Fatal(b.Refusal)
		}
		return b.Collateral, new(big.Int).Add(b.Collateral, requestFee)
	}

	_, held := heldFor("3059000")
	why, _ := l.CheckCeiling(gram(t, "3059000"), held, nil)
	if why == "" {
		t.Fatal("a loan of 3,059,000 with 2,000 of stake at T 3,060,000 was sent")
	}

	// A loan with loan + collateral = T exactly: the fee's slack pushes it over.
	loan := gram(t, "3000000")
	for i := 0; i < 5; i++ {
		collateral, _ := heldFor(tlbString(loan))
		loan = new(big.Int).Sub(l.Ceiling, collateral)
		loan.Sub(loan, new(big.Int).Mod(loan, oneGram)) // whole GRAM, as heldFor takes it
	}
	collateral, held := heldFor(tlbString(loan))
	if new(big.Int).Add(loan, collateral).Cmp(l.Ceiling) > 0 {
		t.Fatalf("the search ended over T: %v", new(big.Int).Add(loan, collateral))
	}
	if why, _ := l.CheckCeiling(loan, held, nil); why == "" {
		t.Error("a loan with loan + collateral just under T and the request fee on top was sent")
	}

	// The suggested loan, applied, passes the check and the contract's loan + stake_amount <= T.
	why, suggested := l.CheckCeiling(loan, held, nil)
	if suggested == nil || !strings.Contains(why, tlbString(suggested)) {
		t.Fatalf("message %q suggests %v", why, suggested)
	}
	if again, _ := l.CheckCeiling(suggested, held, nil); again != "" {
		t.Errorf("the suggested loan of %v is refused: %v", suggested, again)
	}
	if new(big.Int).Add(suggested, held).Cmp(l.Ceiling) > 0 {
		t.Error("the suggested loan and the held collateral are over T")
	}
	// A smaller loan needs no more collateral than the held bound.
	_, smaller := heldFor(tlbString(new(big.Int).Sub(suggested, new(big.Int).Mod(suggested, oneGram))))
	if smaller.Cmp(held) > 0 {
		t.Error("a smaller loan held more than the bound")
	}

	// With respond: yes the message also says to leave room for answers.
	if why, _ := l.CheckCeiling(loan, held, gram(t, "12")); !strings.Contains(why, "room for answers") ||
		!strings.Contains(why, "12 GRAM") {
		t.Errorf("no room for answers in %q", why)
	}
	// No loan fits when the collateral alone is over T, or T is 0 (a stored minimum of 0).
	if why, s := l.CheckCeiling(gram(t, "700000"), gram(t, "3100000"), nil); why == "" || s != nil {
		t.Errorf("collateral over T: %q, %v", why, s)
	}
	if why, s := limitsAt(t, "0").CheckCeiling(gram(t, "700000"), gram(t, "2"), nil); why == "" || s != nil {
		t.Errorf("T of 0: %q, %v", why, s)
	}
	if why, _ := (*SizeLimits)(nil).CheckCeiling(gram(t, "9000000"), gram(t, "9"), nil); why != "" {
		t.Error("a treasury without limits refused a stake")
	}
	// T at a minimum loan of 700,000 does not wrap.
	if got := limitsAt(t, "700000").Ceiling; got.Cmp(gram(t, "3150000")) != 0 {
		t.Errorf("T at 700,000: %v", got)
	}
}

// tlbString is a whole-GRAM amount as the config writes it.
func tlbString(v *big.Int) string {
	return new(big.Int).Div(v, oneGram).String()
}

func TestFactorUnderNetwork(t *testing.T) {
	l := limitsAt(t, "700000") // phi = 4.5
	factor, _ := resolveMaxFactor(3.0, mainnetFactor)
	why := l.CheckFactor(factor)
	if why == "" || !strings.Contains(why, "max_factor_ratio") || !strings.Contains(why, "to 0") {
		t.Errorf("max_factor_ratio 3.0 with phi 4.5: %q", why)
	}
	// At 35 values there are no limits, and it is sent.
	if (*SizeLimits)(nil).CheckFactor(factor) != "" {
		t.Error("sent at 35 values: refused")
	}
	// The default and the network's own value pass.
	for _, ratio := range []float32{0, 4.5, 6} {
		f, _ := resolveMaxFactor(ratio, mainnetFactor)
		if l.CheckFactor(f) != "" {
			t.Errorf("max_factor_ratio %v refused", ratio)
		}
	}
}

func TestNoConsentOnTopUp(t *testing.T) {
	in := testSeatInputs(t)
	in.Loan, in.Stake = gram(t, "700000"), gram(t, "1000")
	in.Cfg.MaxRate = bi(60000) // max_seat_rate 60
	in.MaxSeatFee = bi(0)      // max_seat_fee unset
	terms, why := PlanSeatTerms(in)
	if why != "" {
		t.Fatal(why)
	}

	// At 35 values the v3.0.0 hold stands.
	if b := SizeSeatBid(in, terms, terms.FBid); !b.OK || b.Consent == "" {
		t.Fatalf("v3.0.0: consent %q", b.Consent)
	}
	// In limits mode it is sent, and a loan pays at most F.
	in.Limits = true
	b := SizeSeatBid(in, terms, terms.FBid)
	if !b.OK || b.Consent != "" || b.Lowering != "" {
		t.Fatalf("limits mode: %+v", b)
	}
	if b.FeeWithTopUp.Cmp(terms.FBid) != 0 {
		t.Errorf("F'_max %v, want F %v", b.FeeWithTopUp, terms.FBid)
	}
	// Unscaled also when the top-up is unknown.
	if got := SeatFeeWithTopUpFor(true, terms.FBid, in.Loan, nil); got == nil || got.Cmp(terms.FBid) != 0 {
		t.Errorf("unknown top-up: %v", got)
	}
	if SeatFeeWithTopUp(terms.FBid, in.Loan, nil) != nil {
		t.Error("v3.0.0 reading changed")
	}
}

func TestNoLoweringInLastWindow(t *testing.T) {
	const d = uint32(1_800_000_000)
	at := func(now, deadline uint32) (uint32, bool) { return PlanSend(now, deadline) }
	lowerLoan := LowersBid(gram(t, "700000"), gram(t, "35"), gram(t, "710000"), gram(t, "35.5"))

	// Close extended to D: a lowering is held from D - 960 on.
	if !lowerLoan {
		t.Fatal("a lower loan was not seen as a lowering")
	}
	deadline := SendDeadline(d, d, true, true)
	if deadline != d-900 {
		t.Fatalf("deadline %v, want D - 900", d-deadline)
	}
	if _, ok := at(d-905, deadline); ok {
		t.Error("a lowering at D - 905 was sent: its message could land inside the window")
	}
	valid, ok := at(d-1000, deadline)
	if !ok || valid > d-905 {
		t.Errorf("a lowering at D - 1000: sent %v, expires D - %v", ok, d-valid)
	}
	if _, ok := at(d-961, deadline); !ok {
		t.Error("a lowering at D - 961 was held")
	}
	if _, ok := at(d-960, deadline); ok {
		t.Error("a lowering at D - 960 was sent")
	}
	// A raise is bound by the close only.
	if raise := LowersBid(gram(t, "710000"), gram(t, "36"), gram(t, "700000"), gram(t, "35")); raise {
		t.Error("a raised loan and fee read as a lowering")
	}
	if _, ok := at(d-600, SendDeadline(d, d, true, false)); !ok {
		t.Error("a raise at D - 600 was held")
	}
	// Without the limits nothing changes.
	if SendDeadline(d, d, false, true) != d {
		t.Error("the deadline moved without the limits")
	}

	// A close at its base value, D - 14,400, not extended: a lowering at D - 7,200 is held, as everything is.
	base := d - 14400
	if _, ok := at(d-7200, SendDeadline(base, d, true, true)); ok {
		t.Error("a lowering at D - 7,200 after the base close was sent")
	}
	if SendDeadline(base, d, true, true) != base {
		t.Error("the base close was moved")
	}

	// A lower fee at the same loan is a lowering; a higher loan at a rate that rounds equal but is exactly
	// lower is one too: standing 700,000.000000001 GRAM at 50 per million, new 700,001 GRAM.
	if !LowersBid(gram(t, "700000"), gram(t, "34"), gram(t, "700000"), gram(t, "35")) {
		t.Error("a lower fee at the same loan is not a lowering")
	}
	standingLoan := num(t, "700000000000001")
	standingFee := SeatFeeFor(bi(50000), standingLoan)
	newLoan := gram(t, "700001")
	newFee := SeatFeeFor(bi(50000), newLoan)
	if RateOf(newFee, newLoan).Cmp(RateOf(standingFee, standingLoan)) != 0 {
		t.Fatal("the two rates were meant to round equal")
	}
	if !LowersBid(newLoan, newFee, standingLoan, standingFee) {
		t.Error("a raised loan at an exactly lower rate was not held")
	}
	// An equal bid and one with nothing before it do not lower.
	if LowersBid(newLoan, newFee, newLoan, newFee) || LowersBid(newLoan, newFee, nil, nil) {
		t.Error("an equal bid, or the first bid, read as a lowering")
	}
	// A last send from another mode has a loan but no fee to compare: only the loan counts.
	if LowersBid(newLoan, newFee, standingLoan, nil) {
		t.Error("a raised loan against a send without a fee read as a lowering")
	}
}
