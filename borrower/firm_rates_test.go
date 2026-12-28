package borrower

import (
	"encoding/hex"
	"math/big"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/ton/wallet"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

// The treasury's next release refuses a change that lowers the rate, and one that raises it by less than 1 GRAM
// per 1,000,000 lent in the last 15 minutes before the close (specs/firm-rates.md). These tests run whole passes
// through PlanSeatPass, on a round as the treasury would show it.

const (
	firmSince = uint32(1_800_000_000) // participate_since
	firmClose = firmSince - 7200      // a close that bids have moved, still two hours before it
	ourWallet = 500                   // our address in the round's requests
	firmRound = firmSince + 3600      // the round the sends are recorded for
	poolRate  = 585938                // the pool floor rate of testSeatInputs
	oddLoan   = "800000000010001"     // a loan whose fees never divide evenly, in nanoGRAM
	bigStake  = "10000"               // more collateral than any bid here needs, so that nothing asks a top-up
)

// refusedByTreasury is the contract's test of a change (request_loan_v2 of its commit d4d3478): the loan may not
// fall in the last 15 minutes before participate_since, and the exact rate may not fall at all, and must rise by
// the step in the last 15 minutes before the close.
func refusedByTreasury(a AuctionClose, landsAt uint32, oldFee, oldLoan, fee, loan *big.Int) bool {
	closes := a.RequestDeadline()
	if landsAt >= closes || landsAt+900 > a.ParticipateSince && loan.Cmp(oldLoan) < 0 {
		return true
	}
	minRaise := new(big.Int)
	if landsAt >= closes-900 {
		minRaise.SetInt64(1000)
	}
	offered := new(big.Int).Mul(fee, oneGram)
	offered.Mul(offered, oldLoan)
	needed := new(big.Int).Mul(oldFee, oneGram)
	needed.Mul(needed, loan)
	minRaise.Mul(minRaise, loan).Mul(minRaise, oldLoan)
	return offered.Cmp(needed.Add(needed, minRaise)) < 0
}

// firmRequest is a request as the treasury stores it, at the pool floor rate of the tests.
func firmRequest(fee, loan, stake, maxStake *big.Int) Request {
	return LoadRequest(seatRequestFull(fee, loan, PoolFloorFor(bi(poolRate), loan), stake, maxStake))
}

// firmPass is a pass of a config that bids seat_rate 50 for 1,000,000 GRAM and answers up to 100, with our request
// standing exactly as configured, an hour before the last 15 minutes and with nothing in flight.
func firmPass(t *testing.T) SeatPass {
	t.Helper()
	in := testSeatInputs(t)
	in.Limits = true
	in.Cfg.Min, in.Cfg.Rate = false, bi(50000)
	in.Posted = gram(t, bigStake)
	p := SeatPass{In: in, RewardShare: 100, ConfiguredCap: bi(0), Limits: limitsAt(t, "700000"),
		MinStake: gram(t, "300000"), RequestFee: num(t, "800000000"), MaxFactor: mainnetFactor,
		Auction: AuctionClose{Status: 1, Close: firmClose, BaseClose: firmSince - 14400, ParticipateSince: firmSince},
		Now:     firmClose - 4500, Round: "r", OurAddress: bi(ourWallet),
		Answering: Answering{Respond: true, MaxResponses: 10}, State: &roundState{},
		Balance: func() *big.Int { return gram(t, "100000") }}
	p.stand(gram(t, "50"), gram(t, "1000000"), bi(0))
	return p
}

// stand puts our request in the round.
func (p *SeatPass) stand(fee, loan, maxStake *big.Int) {
	r := firmRequest(fee, loan, p.In.Posted, maxStake)
	p.Standing = &r
	p.rivals()
}

// rivals puts the other requests of the round beside ours, as pairs of a seat fee and a loan.
func (p *SeatPass) rivals(others ...*big.Int) {
	d := cell.NewDict(256)
	put := func(addr int64, r Request) {
		c := seatRequestFull(r.SeatFee, r.LoanAmount, r.MinPayment, r.StakeAmount, r.MaxStake)
		if err := d.Set(cell.BeginCell().MustStoreBigUInt(bi(addr), 256).EndCell(), c); err != nil {
			panic(err)
		}
	}
	if p.Standing != nil {
		put(ourWallet, *p.Standing)
	}
	for i := 0; i+1 < len(others); i += 2 {
		put(int64(7+i), firmRequest(others[i], others[i+1], gram0(bigStake), bi(0)))
	}
	p.Participation = &Participation{Requests: d}
}

// closeAtSince moves the close to participate_since, where a bidding war ends.
func (p *SeatPass) closeAtSince() {
	p.Auction.Close = firmSince
}

// inFlight records a send of ours that the round does not show, signed at a time with an expiry.
func (p *SeatPass) inFlight(fee, loan, maxStake *big.Int, signedAt, validUntil uint32) {
	p.Last = sendRecord{}
	p.Last.record(firmRound, fee, p.In.Posted, time.Unix(int64(signedAt), 0))
	p.Last.loan, p.Last.maxStake, p.Last.validUntil, p.Last.seqno = loan, maxStake, validUntil, 9
	p.look(p.Now, 0, 0)
}

// look sets the time of the pass and what it knows of the last send. A block of time 0 is one that cannot be read.
func (p *SeatPass) look(now, blockTime, seqno uint32) {
	p.Now = now
	p.Unshown = p.Last.unshown(time.Unix(int64(now), 0), 1000, func() walletView {
		return walletView{blockTime: blockTime, seqno: seqno, seqnoRead: blockTime != 0}
	})
}

func wantSend(t *testing.T, what string, plan SeatPlan, loan, fee *big.Int) {
	t.Helper()
	if plan.Outcome != seatSend {
		t.Fatalf("%v: outcome %v (%v), want a send", what, plan.Outcome, plan.Why)
	}
	if plan.In.Loan.Cmp(loan) != 0 || plan.Bid.F.Cmp(fee) != 0 {
		t.Fatalf("%v: sends a loan of %v at %v, want %v at %v", what, plan.In.Loan, plan.Bid.F, loan, fee)
	}
}

func wantOutcome(t *testing.T, what string, plan SeatPlan, want seatOutcome) {
	t.Helper()
	if plan.Outcome != want {
		t.Fatalf("%v: outcome %v, want %v (why %q)", what, plan.Outcome, want, plan.Why)
	}
}

func TestLoweredSeatRateKeepsTheStandingRate(t *testing.T) {
	for _, respond := range []bool{false, true} {
		p := firmPass(t)
		p.Answering.Respond = respond
		p.stand(gram(t, "60"), gram(t, "1000000"), bi(0))
		plan := PlanSeatPass(p)
		wantOutcome(t, "seat_rate lowered from 60 to 50", plan, seatStands)
		if !strings.Contains(plan.KeptRate, "stays for this round") || !strings.Contains(plan.KeptRate, "60") ||
			!strings.Contains(plan.KeptRate, "50") {
			t.Errorf("the log does not say that the rate stays: %q", plan.KeptRate)
		}
		// With the loan changed too, the request sent has exactly the least fee that keeps the rate.
		for _, loan := range []*big.Int{gram(t, "1200000"), gram(t, "900000"), num(t, oddLoan)} {
			p.In.Loan = loan
			want := KeptSeatFee(gram(t, "60"), gram(t, "1000000"), loan)
			wantSend(t, "seat_rate lowered and the loan changed", PlanSeatPass(p), loan, want)
		}
	}
	// A rate that is not lowered says nothing.
	if note := PlanSeatPass(firmPass(t)).KeptRate; note != "" {
		t.Errorf("an unchanged config logged %q", note)
	}
}

func TestLoweredMaxSeatRateKeepsTheStandingBid(t *testing.T) {
	for _, respond := range []bool{false, true} {
		p := firmPass(t)
		p.Answering.Respond = respond
		p.stand(gram(t, "60"), gram(t, "1000000"), bi(0))
		p.In.Cfg.MaxRate = bi(55000)
		plan := PlanSeatPass(p)
		wantOutcome(t, "max_seat_rate lowered to 55 under a rate of 60", plan, seatStands)
		if !strings.Contains(plan.KeptRate, "cannot be lowered") || !strings.Contains(plan.KeptRate, "max_seat_rate") {
			t.Errorf("the log does not say that a rate cannot be lowered: %q", plan.KeptRate)
		}
		// Nor is any change sent at a rate over the ceiling, or an answer.
		p.In.Loan = gram(t, "1200000")
		p.rivals(gram(t, "61"), gram(t, "1000000"))
		plan = PlanSeatPass(p)
		wantOutcome(t, "the loan changed at a rate over max_seat_rate", plan, seatHeld)
		if !strings.Contains(plan.Why, "cannot be lowered") {
			t.Errorf("held for %q", plan.Why)
		}
	}
}

func TestCeilingIgnoresTheRoundingOfAHeldRate(t *testing.T) {
	p := firmPass(t)
	oldLoan, loan := num(t, "800000000010001"), gram(t, "1200000")
	oldFee := SeatFeeFor(bi(50000), oldLoan)
	p.stand(oldFee, oldLoan, bi(0))
	p.In.Loan, p.In.Cfg.MaxRate = loan, bi(50000)
	kept := KeptSeatFee(oldFee, oldLoan, loan)
	if kept.Cmp(SeatFeeFor(bi(50000), loan)) <= 0 {
		t.Fatal("the kept fee is not over the ceiling's fee, so this test proves nothing")
	}
	wantSend(t, "a rate over max_seat_rate only by its rounding", PlanSeatPass(p), loan, kept)
	// A rate one unit of the settings over the ceiling is over it.
	p.stand(new(big.Int).Add(oldFee, bi(800000001)), oldLoan, bi(0))
	wantOutcome(t, "a rate 1 GRAM per million over max_seat_rate", PlanSeatPass(p), seatHeld)
}

func TestLeastSeatFeesAreTheContractsTestSolved(t *testing.T) {
	random := rand.New(rand.NewSource(20261227))
	early := AuctionClose{Status: 1, Close: firmClose, ParticipateSince: firmSince}
	between := func(low, high int64) *big.Int { return bi(low + random.Int63n(high-low)) }
	for i := 0; i < 100_000; i++ {
		oldLoan, loan := between(700_000_000_000_000, 3_150_000_000_000_000), between(700_000_000_000_000, 3_150_000_000_000_000)
		oldFee := SeatFeeFor(bi(random.Int63n(3_906_000)), oldLoan)
		oldFee.Add(oldFee, bi(random.Int63n(1000)))
		for _, c := range []struct {
			name    string
			fee     *big.Int
			landsAt uint32
		}{
			{"KeptSeatFee", KeptSeatFee(oldFee, oldLoan, loan), firmClose - 901},
			{"RaisedSeatFee", RaisedSeatFee(oldFee, oldLoan, loan), firmClose - 900},
		} {
			if refusedByTreasury(early, c.landsAt, oldFee, oldLoan, c.fee, loan) {
				t.Fatalf("%v of %v on %v for %v = %v: refused", c.name, oldFee, oldLoan, loan, c.fee)
			}
			less := new(big.Int).Sub(c.fee, bi(1))
			if !refusedByTreasury(early, c.landsAt, oldFee, oldLoan, less, loan) {
				t.Fatalf("%v of %v on %v for %v = %v: one nanoGRAM less is taken", c.name, oldFee, oldLoan, loan, c.fee)
			}
		}
	}
}

// A change at the rate the request has is signed at C - 951 s, held from C - 950 s, and expires by C - 930 s.
func TestAChangeLandsBeforeTheLastMinutes(t *testing.T) {
	changes := map[string]func(*SeatPass){
		"a larger loan": func(p *SeatPass) { p.In.Loan = gram(t, "1200000") },
		"a lower loan":  func(p *SeatPass) { p.In.Loan = gram(t, "900000") },
		"max_stake": func(p *SeatPass) {
			p.ConfiguredCap, p.In.MaxStake = gram(t, "3200000"), gram(t, "3200000")
		},
		"a fallen pool floor": func(p *SeatPass) { p.In.RPool = bi(poolRate * 9 / 10) },
		"a top-up":            func(p *SeatPass) { p.In.Stake = gram(t, "20000") },
	}
	for name, change := range changes {
		for _, closesAt := range []uint32{firmClose, firmSince} {
			for _, respond := range []bool{false, true} {
				p := firmPass(t)
				p.Answering.Respond = respond
				p.Auction.Close = closesAt
				change(&p)
				for before := uint32(1300); before > 0; before-- {
					p.Now = closesAt - before
					plan := PlanSeatPass(p)
					if before < 951 {
						wantOutcome(t, name+" too late", plan, seatHeld)
						if !plan.ForTheRound {
							t.Fatalf("%v at C - %v: tried again every minute", name, before)
						}
						continue
					}
					wantOutcome(t, name, plan, seatSend)
					if validUntil, ok := plan.Window.plan(p.Now); !ok || validUntil > closesAt-930 {
						t.Fatalf("%v at C - %v: signed until C - %v", name, before, closesAt-validUntil)
					}
				}
			}
		}
	}
	// The message as signed keeps to it too: a slow build is held, not sent late.
	window := sendWindow{signBefore: firmClose - 950, expireBy: firmClose - 930}
	for _, latency := range []uint32{0, 1, 5} {
		now, ttl := firmClose-960, uint32(0)
		ext, err := buildExpiring(window, func() uint32 { return now }, func(v uint32) error { ttl = v; return nil },
			extBuilder(func() uint32 { now += latency; return now + ttl }), firstNumber)
		if err != nil {
			if latency < 5 {
				t.Errorf("a build of %v s: %v", latency, err)
			}
			continue
		}
		if got, _ := firstNumber(ext.Body); got > firmClose-930 || now >= firmClose-950 {
			t.Errorf("a build of %v s: signed at C - %v until C - %v", latency, firmClose-now, firmClose-got)
		}
	}
}

// A change that raises the rate by the step goes out until the usual cutoff, but a lowered loan still has to land
// before the last 15 minutes before participate_since.
func TestARaiseIsHeldOnlyForALowerLoan(t *testing.T) {
	p := firmPass(t)
	p.closeAtSince()
	p.In.Cfg.Rate = bi(52000)
	p.Now = firmSince - 61
	wantSend(t, "seat_rate raised at C - 61", PlanSeatPass(p), gram(t, "1000000"), gram(t, "52"))
	p.Now = firmSince - 60
	wantOutcome(t, "seat_rate raised at C - 60", PlanSeatPass(p), seatHeld)
	p.In.Loan = gram(t, "900000")
	p.Now = firmSince - 949
	wantOutcome(t, "raised with a lower loan at P - 949", PlanSeatPass(p), seatHeld)
	p.Now = firmSince - 951
	plan := PlanSeatPass(p)
	wantSend(t, "raised with a lower loan at P - 951", plan, gram(t, "900000"), gram(t, "46.8"))
	if validUntil, _ := plan.Window.plan(p.Now); validUntil > firmSince-930 {
		t.Errorf("signed until P - %v", firmSince-validUntil)
	}
	// With the close two hours before participate_since only the close binds it.
	p.Auction.Close, p.Now = firmClose, firmClose-61
	wantSend(t, "raised with a lower loan before an early close", PlanSeatPass(p), gram(t, "900000"), gram(t, "46.8"))
}

func TestAnswersGoOutWhileAChangeIsHeld(t *testing.T) {
	million := gram(t, "1000000")
	// seat_rate 50 to 50.5, which is less than the step, with a rival at 50.3.
	p := firmPass(t)
	p.Now = firmClose - 600
	p.In.Cfg.Rate = bi(50500)
	p.rivals(gram(t, "50.3"), million)
	plan := PlanSeatPass(p)
	if plan.Outcome != seatSend || plan.Answer == nil || plan.In.Loan.Cmp(million) != 0 ||
		plan.Bid.F.Cmp(gram(t, "51")) < 0 {
		t.Errorf("50.5 with a rival at 50.3: outcome %v, answer %v", plan.Outcome, plan.Answer)
	}

	// 1,000,000 edited to 900,000, with a rival of 950,000 at the same rate. The edited loan would rank first, the
	// standing one does not.
	p = firmPass(t)
	p.Now = firmClose - 600
	p.In.Loan = gram(t, "900000")
	p.rivals(gram(t, "47.5"), gram(t, "950000"))
	plan = PlanSeatPass(p)
	if plan.Outcome != seatSend || plan.Answer == nil || plan.In.Loan.Cmp(million) != 0 ||
		plan.Bid.F.Cmp(gram(t, "51")) < 0 {
		t.Errorf("a smaller rival at the same rate: outcome %v, answer %v", plan.Outcome, plan.Answer)
	}
	if notes := strings.Join(plan.Notes, "\n"); !strings.Contains(notes, "too late to change") {
		t.Errorf("the log does not say why the change waits: %q", notes)
	}

	// The same edit with the close at participate_since and a rival at 51.
	p = firmPass(t)
	p.closeAtSince()
	p.Now = firmSince - 600
	p.In.Loan = gram(t, "900000")
	p.rivals(gram(t, "51"), million)
	plan = PlanSeatPass(p)
	if plan.Outcome != seatSend || plan.Answer == nil || plan.In.Loan.Cmp(million) != 0 ||
		RateOf(plan.Bid.F, million).Cmp(bi(52000)) != 0 {
		t.Errorf("the close at participate_since: outcome %v, answer %v", plan.Outcome, plan.Answer)
	}
	// Before the last 15 minutes the edit itself goes out, with an answer on the new loan.
	p.Now = firmSince - 1500
	plan = PlanSeatPass(p)
	if plan.Outcome != seatSend || plan.In.Loan.Cmp(gram(t, "900000")) != 0 || plan.Answer == nil {
		t.Errorf("the edit in time: outcome %v, loan %v", plan.Outcome, plan.In.Loan)
	}
}

// The answer keeps the standing request's max_stake and posts only what the treasury needs beyond what it holds.
func TestAnAnswerInPlaceOfAHeldChangeKeepsTheRequestsTerms(t *testing.T) {
	p := firmPass(t)
	p.Now = firmClose - 600
	needed := SizeSeatBid(p.In, mustTerms(t, p.In), gram(t, "50")).Collateral
	p.In.Posted = needed
	p.stand(gram(t, "50"), gram(t, "1000000"), gram(t, "3300000"))
	p.In.Stake, p.In.Cfg.Headroom = gram(t, "700"), gram(t, "300")
	p.ConfiguredCap, p.In.MaxStake = gram(t, "3400000"), gram(t, "3400000")
	p.rivals(gram(t, "60"), gram(t, "1000000"))
	plan := PlanSeatPass(p)
	// The configured bid as an answer is a raise too, so it may go out in the last 15 minutes with its own terms.
	if plan.Outcome != seatSend || plan.In.MaxStake.Cmp(gram(t, "3400000")) != 0 {
		t.Fatalf("outcome %v, max_stake %v", plan.Outcome, plan.In.MaxStake)
	}
	// With too little in the wallet for that, the standing terms are used.
	p.Balance = func() *big.Int { return gram(t, "500") }
	plan = PlanSeatPass(p)
	if plan.Outcome != seatSend || plan.Answer == nil || plan.In.MaxStake.Cmp(gram(t, "3300000")) != 0 {
		t.Fatalf("outcome %v (%v), max_stake %v", plan.Outcome, plan.Why, plan.In.MaxStake)
	}
	raise := new(big.Int).Sub(plan.Bid.F, gram(t, "50"))
	if want := raise.Add(raise, p.RequestFee); plan.Value.Cmp(want) != 0 {
		t.Errorf("the answer attaches %v, want the raise and the request fee, %v", plan.Value, want)
	}
	// The pool floor in force is what the answer is sized on.
	p.In.RPool, p.In.Cfg.MaxPoolRate = bi(700000), bi(1250000)
	higher := PlanSeatPass(p)
	if higher.Outcome != seatSend || higher.Terms.Pool.Cmp(gram(t, "700")) != 0 || higher.Value.Cmp(plan.Value) <= 0 {
		t.Errorf("at a higher pool floor: outcome %v, floor %v, value %v", higher.Outcome, higher.Terms.Pool, higher.Value)
	}
	// Every other reason a change is held leads there too.
	for name, change := range map[string]func(*SeatPass){
		"a loan under the minimum":    func(p *SeatPass) { p.In.Loan = gram(t, "600000") },
		"a loan over the ceiling":     func(p *SeatPass) { p.In.Loan = gram(t, "3149000") },
		"a max_stake under the stake": func(p *SeatPass) { p.In.MaxStake = gram(t, "1000001") },
	} {
		p := firmPass(t)
		change(&p)
		p.rivals(gram(t, "60"), gram(t, "1000000"))
		plan := PlanSeatPass(p)
		if plan.Outcome != seatSend || plan.In.Loan.Cmp(gram(t, "1000000")) != 0 || plan.Answer == nil {
			t.Errorf("%v: outcome %v (%v)", name, plan.Outcome, plan.Why)
		}
	}
}

func mustTerms(t *testing.T, in SeatInputs) SeatTerms {
	t.Helper()
	terms, why := PlanSeatTerms(in)
	if why != "" {
		t.Fatal(why)
	}
	return terms
}

func TestSeatPollSchedule(t *testing.T) {
	for _, start := range []uint32{5000, 4999, 1777, 1231, 1201, 1200, 990} {
		passes := []uint32{start} // seconds before the close
		for now := firmClose - start; now < firmClose; {
			wait := SeatPollInterval(now, firmClose, firmSince)
			if wait <= 0 || wait > time.Minute || wait%time.Second != 0 {
				t.Fatalf("at C - %v: %v", firmClose-now, wait)
			}
			now += uint32(wait / time.Second)
			if now < firmClose {
				passes = append(passes, firmClose-now)
			}
		}
		at965 := false
		for i, before := range passes {
			at965 = at965 || before == 965
			if i > 0 && passes[i-1] <= 1200 && passes[i-1]-before > 15 {
				t.Errorf("from C - %v: no pass between C - %v and C - %v", start, passes[i-1], before)
			}
			if i > 0 && passes[i-1] > 1200 && before < 1200 {
				t.Errorf("from C - %v: the pass at C - 1200 is skipped", start)
			}
		}
		if !at965 {
			t.Errorf("from C - %v: no pass at C - 965", start)
		}
	}
	// After the close in our view a late bid may have moved it: every 15 s until participate_since.
	if got := SeatPollInterval(firmClose+5, firmClose, firmSince); got != 15*time.Second {
		t.Errorf("after the close: %v", got)
	}
	if got := SeatPollInterval(firmSince, firmClose, firmSince); got != 0 {
		t.Errorf("at participate_since: %v", got)
	}
	// Only an answering pass keeps to it.
	a := AuctionClose{Status: 1, Close: firmClose, ParticipateSince: firmSince}
	at := time.Unix(int64(firmClose-1100), 0)
	if got := seatRecheck(time.Hour, at, firmRound, a, true, sendRecord{}); got != 15*time.Second {
		t.Errorf("answering: %v", got)
	}
	if got := seatRecheck(time.Hour, at, firmRound, a, false, sendRecord{}); got != time.Hour {
		t.Errorf("not answering: %v", got)
	}
	if got := seatRecheck(0, at, firmRound, a, false, sendRecord{}); got != time.Minute {
		t.Errorf("a held request: %v", got)
	}
}

func TestAnswerRaisesByTheStepInTheLastMinutes(t *testing.T) {
	million := gram(t, "1000000")
	p := firmPass(t)
	p.In.Cfg.Step = bi(100) // answer_step 0.1
	p.rivals(gram(t, "50.2"), million)
	// Before the last 15 minutes the small step stands.
	plan := PlanSeatPass(p)
	if plan.Outcome != seatSend || plan.Bid.F.Cmp(gram(t, "50.4")) >= 0 {
		t.Errorf("before: outcome %v, fee %v", plan.Outcome, plan.Bid.F)
	}
	for _, before := range []uint32{950, 949, 900, 500, 61} {
		p.Now = firmClose - before
		plan = PlanSeatPass(p)
		wantSend(t, "answer_step 0.1", plan, million, gram(t, "51"))
		if plan.Answer == nil {
			t.Error("the answer is not counted as one")
		}
		// Exactly the room it needs is enough, and less is not.
		p.In.Cfg.MaxRate = bi(51000)
		wantSend(t, "max_seat_rate 51", PlanSeatPass(p), million, gram(t, "51"))
		p.In.Cfg.MaxRate = bi(50999)
		wantOutcome(t, "max_seat_rate 50.999", PlanSeatPass(p), seatStands)
		p.In.Cfg.MaxRate = bi(100000)
	}
	// On a loan whose fees round up, the step may be a nanoGRAM over the cap's fee and still be at the cap.
	odd := num(t, oddLoan)
	p.In.Loan, p.In.Cfg.MaxRate = odd, bi(51000)
	p.stand(SeatFeeFor(bi(50000), odd), odd, bi(0))
	p.rivals(gram(t, "50.2"), million)
	plan = PlanSeatPass(p)
	wantSend(t, "an odd loan", plan, odd, RaisedSeatFee(SeatFeeFor(bi(50000), odd), odd, odd))
	if RateOf(plan.Bid.F, odd).Cmp(bi(51000)) > 0 {
		t.Errorf("the answer is over max_seat_rate: %v", RateOf(plan.Bid.F, odd))
	}
}

func TestOnlyTheSameRequestFollowsOneInFlight(t *testing.T) {
	million := gram(t, "1000000")
	signed := firmClose - 3000
	// An answer at 60 is in flight over a request standing at 50. Whatever else changes, it waits.
	for name, change := range map[string]func(*SeatPass){
		"no change":           func(p *SeatPass) {},
		"seat_rate 55":        func(p *SeatPass) { p.In.Cfg.Rate = bi(55000) },
		"seat_rate 65":        func(p *SeatPass) { p.In.Cfg.Rate = bi(65000) },
		"another loan":        func(p *SeatPass) { p.In.Loan = gram(t, "1100000") },
		"a rival at 55":       func(p *SeatPass) { p.rivals(gram(t, "55"), million) },
		"a rival at 70":       func(p *SeatPass) { p.rivals(gram(t, "70"), million) },
		"ours was pushed out": func(p *SeatPass) { p.Standing = nil; p.rivals() },
	} {
		p := firmPass(t)
		change(&p)
		p.inFlight(gram(t, "60"), million, bi(0), signed, signed+177)
		for after := uint32(1); after < 177+30; after++ {
			p.look(signed+after, 0, 0)
			if plan := PlanSeatPass(p); plan.Outcome != seatWaits && plan.Outcome != seatStands {
				t.Fatalf("%v, %v s after the send: outcome %v at %v", name, after, plan.Outcome, plan.Bid.F)
			}
		}
	}
	// The same loan and seat fee goes again once the view is late enough, with the configured terms around it.
	p := firmPass(t)
	p.In.Cfg.Rate = bi(60000)
	p.inFlight(gram(t, "60"), million, bi(0), signed, signed+177)
	p.look(signed+119, 0, 0)
	wantOutcome(t, "too soon", PlanSeatPass(p), seatWaits)
	p.look(signed+120, 0, 0)
	wantSend(t, "the same request again", PlanSeatPass(p), million, gram(t, "60"))
	// But not a fourth time.
	p.Last.attempts = maxSends
	wantOutcome(t, "a fourth send in flight", PlanSeatPass(p), seatWaits)
	p.look(signed+207, 0, 0)
	wantOutcome(t, "a fourth send", PlanSeatPass(p), seatStopped)
}

func TestALostSendIsNotRepeatedTooLate(t *testing.T) {
	// A changed loan signed at C - 1025 and lost.
	p := firmPass(t)
	p.In.Loan = gram(t, "1200000")
	p.Now = firmClose - 1025
	plan := PlanSeatPass(p)
	wantSend(t, "the changed loan", plan, gram(t, "1200000"), gram(t, "60"))
	validUntil, _ := plan.Window.plan(p.Now)
	p.inFlight(plan.Bid.F, plan.In.Loan, bi(0), p.Now, validUntil)
	for before := uint32(1025); before > 0; before-- {
		p.look(firmClose-before, 0, 0)
		if plan := PlanSeatPass(p); plan.Outcome == seatSend {
			t.Fatalf("sent again at C - %v", before)
		}
	}
	p.look(firmClose-905, 0, 0)
	if p.Unshown.TooSoon || !p.Unshown.InFlight {
		t.Fatalf("at C - 905 only the time should hold it: %+v", p.Unshown)
	}

	// A first request lost in an empty round is sent again until the usual cutoff before participate_since.
	first := func(status int) SeatPass {
		p := firmPass(t)
		p.Standing, p.In.Posted = nil, bi(0)
		p.Auction = AuctionClose{Status: status, Close: firmClose, BaseClose: firmClose, ParticipateSince: firmSince}
		p.rivals()
		return p
	}
	p = first(0)
	p.inFlight(gram(t, "50"), gram(t, "1000000"), bi(0), firmSince-300, firmSince-123)
	p.look(firmSince-150, 0, 0)
	wantSend(t, "a first request again", PlanSeatPass(p), gram(t, "1000000"), gram(t, "50"))
	p.look(firmSince-61, 0, 0)
	wantSend(t, "a first request again at P - 61", PlanSeatPass(p), gram(t, "1000000"), gram(t, "50"))
	p.look(firmSince-60, 0, 0)
	wantOutcome(t, "a first request again at P - 60", PlanSeatPass(p), seatHeld)

	// Once another borrower has bid, the close is what counts, and the last 15 minutes do not.
	p = first(1)
	p.rivals(gram(t, "50"), gram(t, "1000000"))
	p.inFlight(gram(t, "50"), gram(t, "1000000"), bi(0), firmClose-300, firmClose-123)
	p.look(firmClose-61, 0, 0)
	wantSend(t, "beside a rival at C - 61", PlanSeatPass(p), gram(t, "1000000"), gram(t, "50"))
	for before := uint32(60); before > 0; before-- {
		p.look(firmClose-before, 0, 0)
		wantOutcome(t, "beside a rival after the cutoff", PlanSeatPass(p), seatHeld)
	}
}

func TestAWalletThatNeverTookTheSendEndsTheWait(t *testing.T) {
	million := gram(t, "1000000")
	p := firmPass(t)
	p.closeAtSince()
	p.rivals(gram(t, "55"), million)
	p.State.recordAnswer(gram(t, "52"))
	p.inFlight(gram(t, "52"), million, bi(0), firmSince-260, firmSince-83)
	now := firmSince - 70
	for _, c := range []struct {
		name             string
		blockTime, seqno uint32
		sends            bool
	}{
		{"a block from P - 78 with the seqno unchanged", firmSince - 78, 9, true},
		{"a later block", firmSince - 72, 9, true},
		{"a block from P - 79", firmSince - 79, 9, false},
		{"a wallet that took a message", firmSince - 72, 10, false},
		{"no block could be read", 0, 0, false},
	} {
		p.look(now, c.blockTime, c.seqno)
		plan := PlanSeatPass(p)
		if (plan.Outcome == seatSend) != c.sends || (plan.Outcome == seatWaits) == c.sends {
			t.Errorf("%v: outcome %v (%v)", c.name, plan.Outcome, plan.Why)
		}
		if c.sends && (plan.Answer == nil || plan.Bid.F.Cmp(gram(t, "55")) <= 0) {
			t.Errorf("%v: answers with %v", c.name, plan.Answer)
		}
	}
	// The chain is not asked before a block could tell.
	p.Last.unshown(time.Unix(int64(firmSince-79), 0), 1000, func() walletView {
		t.Error("the chain was read at P - 79")
		return walletView{}
	})
}

// The seqno is read back from the signed message of every wallet version.
func TestSignedSeqno(t *testing.T) {
	signature := make([]byte, 64)
	regular := cell.BeginCell().MustStoreSlice(signature, 512).MustStoreUInt(1, 32).MustStoreUInt(777, 32).
		MustStoreUInt(9, 32).MustStoreInt(0, 8).EndCell()
	v5 := cell.BeginCell().MustStoreUInt(0x7369676e, 32).MustStoreUInt(1, 32).MustStoreUInt(777, 32).
		MustStoreUInt(9, 32).MustStoreSlice(signature, 512).EndCell()
	for _, c := range []struct {
		spec any
		body *cell.Cell
	}{{&wallet.SpecV3{}, regular}, {&wallet.SpecV4R2{}, regular}, {&wallet.SpecV5R1Final{}, v5}} {
		if validUntil, seqno, err := signedExpiry(c.spec, c.body); err != nil || validUntil != 777 || seqno != 9 {
			t.Errorf("%T: valid_until %v, seqno %v, %v", c.spec, validUntil, seqno, err)
		}
	}
}

func TestAPassLooksForASendThatHasNotShown(t *testing.T) {
	a := AuctionClose{Status: 1, Close: firmClose, ParticipateSince: firmSince}
	at := func(unix uint32) time.Time { return time.Unix(int64(unix), 0) }
	p := firmPass(t)
	validUntil := firmClose - 930
	p.inFlight(gram(t, "50"), gram(t, "1200000"), bi(0), validUntil-21, validUntil)
	for _, base := range []time.Duration{0, standingCheck, time.Hour} {
		if got := seatRecheck(base, at(validUntil-20), firmRound, a, false, p.Last); got != 28*time.Second {
			t.Errorf("base %v: a pass in %v, want one 8 s after the expiry", base, got)
		}
	}
	// A sooner pass is kept, and that pass plans the one at 8 s in turn.
	if got := seatRecheck(standingCheck, at(validUntil-20), firmRound, a, true, p.Last); got != 15*time.Second {
		t.Errorf("answering: %v", got)
	}
	if got := seatRecheck(standingCheck, at(validUntil-5), firmRound, a, true, p.Last); got != 13*time.Second {
		t.Errorf("answering, 5 s before the expiry: %v", got)
	}
	// A pass whose block is still too old looks again soon, until the send is given up.
	if got := seatRecheck(time.Hour, at(validUntil+8), firmRound, a, false, p.Last); got != 5*time.Second {
		t.Errorf("8 s after the expiry: %v", got)
	}
	// 30 s past the expiry by our clock the block is still behind, so the looks go on.
	if got := seatRecheck(time.Hour, at(validUntil+30), firmRound, a, false, p.Last); got != 5*time.Second {
		t.Errorf("30 s after the expiry: %v", got)
	}
	if got := seatRecheck(time.Hour, at(validUntil+45), firmRound, a, false, p.Last); got != time.Hour {
		t.Errorf("given up: %v", got)
	}
	// Another round's send plans nothing.
	if got := seatRecheck(time.Hour, at(validUntil-20), firmRound+1, a, false, p.Last); got != time.Hour {
		t.Errorf("another round: %v", got)
	}
}

func TestLandedIsWhatTheSendCarried(t *testing.T) {
	fee, loan, posted := gram(t, "50"), gram(t, "1000000"), gram(t, "800")
	standing := firmRequest(fee, loan, posted, bi(0))
	carrying := func(change func(*sendRecord)) sendRecord {
		s := sendRecord{round: 1, attempts: 1, minPayment: fee, collateral: posted, loan: loan, maxStake: bi(0),
			poolFloor: standing.MinPayment}
		change(&s)
		return s
	}
	if !carrying(func(*sendRecord) {}).landed(1, &standing, 100, true) {
		t.Fatal("the request as sent is not landed")
	}
	for name, change := range map[string]func(*sendRecord){
		"a top-up":               func(s *sendRecord) { s.collateral = gram(t, "900") },
		"a resend after a fall":  func(s *sendRecord) { s.poolFloor = gram(t, "527") },
		"a changed loan":         func(s *sendRecord) { s.loan = gram(t, "900000") },
		"a raise":                func(s *sendRecord) { s.minPayment = gram(t, "51") },
		"a changed max_stake":    func(s *sendRecord) { s.maxStake = gram(t, "3200000") },
		"a send of the old kind": func(s *sendRecord) { s.minPayment, s.collateral = nil, nil },
	} {
		if carrying(change).landed(1, &standing, 100, true) {
			t.Errorf("%v that the view does not show is called landed", name)
		}
	}
	// A cap the treasury stored raised is the one sent.
	raised := firmRequest(fee, loan, posted, gram(t, "3150000"))
	if !carrying(func(s *sendRecord) { s.maxStake = gram(t, "3000000") }).landed(1, &raised, 100, true) {
		t.Error("a cap stored at the ceiling is not the one sent")
	}
	if carrying(func(*sendRecord) {}).landed(1, nil, 100, true) {
		t.Error("landed with no request standing")
	}
}

func TestNoAnswerOverMaxPoolFloorRate(t *testing.T) {
	for _, now := range []uint32{firmClose - 4500, firmClose - 600} {
		for _, loan := range []string{"1000000", "1200000"} {
			p := firmPass(t)
			p.Now = now
			p.In.Loan = gram(t, loan)
			p.rivals(gram(t, "55"), gram(t, "1000000"))
			p.In.RPool = new(big.Int).Add(p.In.Cfg.MaxPoolRate, bi(1))
			plan := PlanSeatPass(p)
			wantOutcome(t, "a pool floor over max_pool_floor_rate", plan, seatHeld)
			if !strings.Contains(plan.Why, "max_pool_floor_rate") {
				t.Errorf("held for %q", plan.Why)
			}
		}
	}
}

func TestALostAnswerIsRepeatedAtTheSamePrice(t *testing.T) {
	million := gram(t, "1000000")
	p := firmPass(t)
	p.rivals(gram(t, "51"), million)
	plan := PlanSeatPass(p)
	if plan.Outcome != seatSend || plan.Answer == nil || RateOf(plan.Bid.F, million).Cmp(bi(52000)) != 0 {
		t.Fatalf("outcome %v, answer %v, want about 52", plan.Outcome, plan.Answer)
	}
	first, signed := plan.Bid.F, p.Now
	p.State.recordAnswer(plan.Answer)
	p.inFlight(first, million, bi(0), signed, signed+177)
	for after := uint32(1); after < 300; after++ {
		p.look(signed+after, 0, 0)
		plan := PlanSeatPass(p)
		if after < 120 {
			wantOutcome(t, "too soon", plan, seatWaits)
			continue
		}
		wantSend(t, "the answer again", plan, million, first)
		if plan.Answer == nil {
			t.Fatal("the answer again is not an answer")
		}
	}
	p.State.recordAnswer(first)
	if p.State.answers != 1 {
		t.Errorf("%v answers counted, want 1", p.State.answers)
	}
}

// With an edit of the loan held in the last 15 minutes, four answers in a row land and are all sent.
func TestAnswersWithAHeldEditAreNotRefusedSends(t *testing.T) {
	million := gram(t, "1000000")
	p := firmPass(t)
	p.In.Loan = gram(t, "900000")
	last := sendRecord{}
	rival := gram(t, "51")
	for i := 1; i <= 4; i++ {
		p.closeAtSince()
		p.Now = firmSince - 800 + uint32(i)*30
		p.rivals(rival, million)
		if landed := p.lookForLastSend(&last, firmRound, time.Unix(int64(p.Now), 0), func() uint64 { return 1000 },
			func() walletView { return walletView{} }); landed != (i > 1) {
			t.Fatalf("before answer %v: the last one landed: %v", i, landed)
		}
		plan := PlanSeatPass(p)
		if plan.Outcome != seatSend || plan.In.Loan.Cmp(million) != 0 || plan.Answer == nil {
			t.Fatalf("answer %v: outcome %v (%v)", i, plan.Outcome, plan.Why)
		}
		p.State.recordAnswer(plan.Answer)
		validUntil, _ := plan.Window.plan(p.Now)
		last.recordSeat(firmRound, plan, validUntil, 9, time.Unix(int64(p.Now), 0))
		if last.attempts != 1 {
			t.Errorf("answer %v is send %v of the round", i, last.attempts)
		}
		p.In.Posted = new(big.Int).Set(plan.Staked)
		p.stand(plan.Bid.F, plan.In.Loan, plan.In.MaxStake)
		rival = new(big.Int).Add(plan.Bid.F, gram(t, "1.5"))
	}
	if p.State.answers != 4 {
		t.Errorf("%v answers counted, want 4", p.State.answers)
	}
}

func TestAnOutbidIsAnsweredWhenTheConfiguredStakeIsNotInTheWallet(t *testing.T) {
	p := firmPass(t)
	p.In.Posted = SizeSeatBid(p.In, mustTerms(t, p.In), gram(t, "50")).Collateral
	p.stand(gram(t, "50"), gram(t, "1000000"), bi(0))
	p.In.Stake = gram(t, "5000")
	p.Balance = func() *big.Int { return gram(t, "500") }
	plan := PlanSeatPass(p)
	wantOutcome(t, "stake raised with no rival", plan, seatHeld)
	if !strings.Contains(plan.Why, "Low balance") {
		t.Errorf("held for %q", plan.Why)
	}
	p.rivals(gram(t, "51"), gram(t, "1000000"))
	plan = PlanSeatPass(p)
	if plan.Outcome != seatSend || plan.Answer == nil || plan.In.Stake.Sign() != 0 ||
		plan.Value.Cmp(gram(t, "4")) > 0 {
		t.Errorf("an outbid: outcome %v (%v), value %v", plan.Outcome, plan.Why, plan.Value)
	}
}

func TestAWholeStepIsNotShortByItsRounding(t *testing.T) {
	odd := num(t, oddLoan)
	standing := SeatFeeFor(bi(50000), odd)
	if SeatFeeFor(bi(51000), odd).Cmp(RaisedSeatFee(standing, odd, odd)) >= 0 {
		t.Fatal("the configured fee already reaches the step, so this test proves nothing")
	}
	for _, maxRate := range []int64{51000, 100000} {
		p := firmPass(t)
		p.In.Loan, p.In.Cfg.Rate, p.In.Cfg.MaxRate = odd, bi(51000), bi(maxRate)
		p.stand(standing, odd, bi(0))
		p.Now = firmClose - 300
		plan := PlanSeatPass(p)
		wantSend(t, "seat_rate 50 to 51", plan, odd, RaisedSeatFee(standing, odd, odd))
		if RateOf(plan.Bid.F, odd).Cmp(bi(51000)) != 0 {
			t.Errorf("the rate is %v, want the configured 51", RateOf(plan.Bid.F, odd))
		}
	}
}

// A first request, and one sent after the standing one was pushed out, are what v3.2.0 sends: the configured bid at
// its own price and collateral, until 60 s before the close, or before participate_since in an empty round. The body
// is checked by its hash, which was taken from v3.2.0's own functions with these inputs.
func TestANewRequestIsUnchanged(t *testing.T) {
	stakeMsg := cell.BeginCell().MustStoreUInt(7, 8).EndCell()
	for _, status := range []int{0, 1} {
		for _, respond := range []bool{false, true} {
			p := firmPass(t)
			p.Answering.Respond = respond
			p.Standing, p.In.Posted = nil, bi(0)
			p.Auction.Status = status
			// The round is full of higher bids. A new request does not answer them.
			p.rivals(gram(t, "60"), gram(t, "1000000"), gram(t, "70"), gram(t, "1000000"))
			closes := firmClose
			if status == 0 {
				closes = firmSince
			}
			for _, before := range []uint32{5000, 1000, 951, 950, 900, 500, 61} {
				p.Now = closes - before
				plan := PlanSeatPass(p)
				wantSend(t, "a new request", plan, gram(t, "1000000"), gram(t, "50"))
				if plan.Answer != nil || plan.KeptRate != "" || len(plan.Notes) != 0 {
					t.Errorf("answer %v, notes %v %q", plan.Answer, plan.Notes, plan.KeptRate)
				}
				// 585.938 of pool floor, 1 of burn floor, 50 of seat fee and 101 of fine, and the request fee.
				if plan.Bid.Collateral.Cmp(num(t, "737938000000")) != 0 || plan.Value.Cmp(num(t, "738738000000")) != 0 ||
					plan.Staked.Cmp(plan.Bid.Collateral) != 0 {
					t.Errorf("collateral %v, value %v, staked %v", plan.Bid.Collateral, plan.Value, plan.Staked)
				}
				want := min(p.Now+180, closes-5)
				if got, ok := plan.Window.plan(p.Now); !ok || got != want {
					t.Errorf("C - %v: valid until C - %v, want C - %v", before, closes-got, closes-want)
				}
				body := RequestBodyV2(1, firmRound, plan.In.Loan, plan.Bid.F, plan.In.MaxStake, stakeMsg)
				if got := hex.EncodeToString(body.Hash()); got != newRequestHash {
					t.Errorf("body hash %v", got)
				}
				if m := BuildRequestMessage(address.NewAddress(0, 0, make([]byte, 32)), plan.Value, body); !m.InternalMessage.Bounce {
					t.Error("not bounceable")
				}
			}
			p.Now = closes - 60
			wantOutcome(t, "a new request at the cutoff", PlanSeatPass(p), seatHeld)
		}
	}
}

// Whatever the config, the round and the time, the treasury's next release takes every change this borrower sends,
// whenever the message lands before it expires and up to 29 s later.
func TestTheTreasuryTakesEveryChangeSent(t *testing.T) {
	random := rand.New(rand.NewSource(7))
	pick := func(from ...int64) int64 { return from[random.Intn(len(from))] }
	loans := []int64{800_000_000_010_001, 900_000_000_000_000, 950_000_000_000_003, 1_000_000_000_000_000,
		1_200_000_000_000_000}
	sends, answers := 0, 0
	for i := 0; i < 10_000; i++ {
		p := firmPass(t)
		if random.Intn(2) == 0 {
			p.closeAtSince()
		}
		p.In.Posted = gram(t, "2000")
		loan := bi(pick(loans...))
		p.stand(SeatFeeFor(bi(pick(50000, 50001, 50500, 51000, 53000)), loan), loan, bi(0))
		p.rivals(SeatFeeFor(bi(pick(49000, 50000, 50300, 51000, 54000, 99000)), bi(pick(loans...))), bi(pick(loans...)))
		p.In.Loan = bi(pick(loans...))
		p.In.Cfg.Rate = bi(pick(50000, 50500, 51000, 52000, 53000, 54000))
		p.In.Cfg.MaxRate = bi(pick(54000, 55000, 100000))
		p.In.Cfg.Step = bi(pick(1, 100, 1000, 3000))
		p.In.RPool = bi(pick(poolRate, poolRate*9/10))
		p.Answering.Respond = random.Intn(3) > 0
		closes := p.Auction.RequestDeadline()
		p.Now = closes - uint32(1+random.Intn(1300))
		plan := PlanSeatPass(p)
		if plan.Outcome != seatSend {
			continue
		}
		sends++
		if plan.Answer != nil {
			answers++
		}
		if RateOf(plan.Bid.F, plan.In.Loan).Cmp(p.In.Cfg.MaxRate) > 0 {
			t.Fatalf("sent %v over max_seat_rate %v", RateOf(plan.Bid.F, plan.In.Loan), p.In.Cfg.MaxRate)
		}
		validUntil, ok := plan.Window.plan(p.Now)
		if !ok || validUntil <= p.Now {
			t.Fatalf("signed at C - %v until C - %v", closes-p.Now, closes-validUntil)
		}
		for landsAt := p.Now; landsAt < validUntil+30 && landsAt < closes; landsAt++ {
			if refusedByTreasury(p.Auction, landsAt, p.Standing.SeatFee, p.Standing.LoanAmount, plan.Bid.F, plan.In.Loan) {
				t.Fatalf("signed at C - %v, landing at C - %v: %v on %v after %v on %v is refused", closes-p.Now,
					closes-landsAt, plan.Bid.F, plan.In.Loan, p.Standing.SeatFee, p.Standing.LoanAmount)
			}
		}
	}
	if sends < 2000 || answers < 500 {
		t.Errorf("only %v sends and %v answers, so this test proves little", sends, answers)
	}
}

// extBuilder builds a message whose body is only the valid_until it is stamped with, which firstNumber reads back.
func extBuilder(stamp func() uint32) func() (*tlb.ExternalMessage, error) {
	return func() (*tlb.ExternalMessage, error) {
		return &tlb.ExternalMessage{Body: (&ext0{stamp()}).msgBody()}, nil
	}
}

func firstNumber(b *cell.Cell) (uint32, error) {
	return uint32(b.MustBeginParse().MustLoadUInt(32)), nil
}

const newRequestHash = "034bb2ce5b3f24f40ef988ee88757a3dbd5a34e1d182de166ee86b45448c5577"

// A whole last hour of bidding, many times over, with messages that get lost or land late, a view that lags, a
// rival that bids again and settings that change. The passes run when seatRecheck says. The treasury of the next
// release never refuses a change, no more answers go out than allowed, and an outbid does not stay unanswered
// while there is time and the ceiling covers it.
func TestAnHourOfBiddingGetsNoChangeRefused(t *testing.T) {
	random := rand.New(rand.NewSource(20261228))
	million := gram(t, "1000000")
	landed, lost, stops, unanswered := 0, 0, 0, 0
	for round := 0; round < 60; round++ {
		p := firmPass(t)
		p.In.Posted = gram(t, "900")
		p.stand(gram(t, "50"), million, bi(0))
		if random.Intn(2) == 0 {
			p.closeAtSince()
			p.Auction.Close = firmSince - uint32(random.Intn(1800))
		}
		rivalFee := gram(t, "49")
		type view struct {
			standing Request
			rival    *big.Int
			closes   uint32
			seqno    uint32
			lt       uint64
		}
		now := p.Auction.Close - 3600
		chain := view{*p.Standing, rivalFee, p.Auction.Close, 1, 1000}
		history := map[uint32]view{now: chain}
		type message struct {
			plan                       SeatPlan
			seqno, takenAt, validUntil uint32
			lands                      uint32
			taken                      bool
		}
		var travelling []*message
		last, nextPass := sendRecord{}, now
		outbidAt, stopped := now, false
		for ; now < chain.closes; now++ {
			extend := func() {
				if now >= chain.closes-900 {
					chain.closes = max(chain.closes, min(now+900, firmSince))
				}
			}
			if random.Intn(120) == 0 {
				rivalFee = new(big.Int).Add(chain.rival, gram(t, []string{"0.4", "1", "2.5"}[random.Intn(3)]))
				if up := new(big.Int).Add(rivalFee, gram(t, "0.3")); up.Cmp(gram(t, "90")) < 0 {
					chain.rival, outbidAt = rivalFee, now
					extend()
				}
			}
			if random.Intn(600) == 0 {
				p.In.Loan = gram(t, []string{"900000", "1000000", "1200000"}[random.Intn(3)])
				p.In.Cfg.Rate = bi([]int64{50000, 50500, 52000, 55000}[random.Intn(4)])
			}
			for _, m := range travelling {
				// The wallet takes one message per seqno, before it expires.
				if !m.taken && now >= m.takenAt && now < m.validUntil && m.seqno == chain.seqno {
					m.taken, m.lands = true, now+uint32(1+random.Intn(3))
					chain.seqno++
				}
				if !m.taken || now != m.lands {
					continue
				}
				chain.lt += 10
				stands := chain.standing.LoanAmount.Cmp(m.plan.In.Loan) == 0 && chain.standing.SeatFee.Cmp(m.plan.Bid.F) == 0
				a := AuctionClose{Status: 1, Close: chain.closes, ParticipateSince: firmSince}
				if refusedByTreasury(a, now, chain.standing.SeatFee, chain.standing.LoanAmount, m.plan.Bid.F, m.plan.In.Loan) {
					// The same request sent again after 2 minutes may find the first one landed after all.
					if stands {
						continue
					}
					t.Fatalf("round %v: refused at C - %v, P - %v: %v on %v after %v on %v", round, chain.closes-now,
						firmSince-now, m.plan.Bid.F, m.plan.In.Loan, chain.standing.SeatFee, chain.standing.LoanAmount)
				}
				extend()
				chain.standing = firmRequest(m.plan.Bid.F, m.plan.In.Loan, m.plan.Staked, m.plan.In.MaxStake)
				landed++
			}
			history[now] = chain
			if now < nextPass {
				continue
			}

			// The pass, on a view that lags a few seconds, as RequestLoan makes it.
			lag := uint32(2 + random.Intn(5))
			seen, ok := history[now-lag]
			if !ok {
				seen = chain
			}
			p.Now, p.Auction.Close = now, seen.closes
			p.In.Posted = seen.standing.StakeAmount
			p.stand(seen.standing.SeatFee, seen.standing.LoanAmount, seen.standing.MaxStake)
			p.rivals(seen.rival, million)
			p.lookForLastSend(&last, firmRound, time.Unix(int64(now), 0), func() uint64 { return seen.lt },
				func() walletView { return walletView{blockTime: now - lag, seqno: seen.seqno, seqnoRead: true} })
			plan := PlanSeatPass(p)
			base := standingCheck
			switch plan.Outcome {
			case seatStands:
				if !p.Unshown.InFlight && !p.Unshown.OldView {
					last = sendRecord{}
				}
			case seatStopped:
				stopped = true
			case seatHeld:
				base = 0
			case seatSend:
				validUntil, _ := plan.Window.plan(now)
				if plan.Answer != nil {
					p.State.recordAnswer(plan.Answer)
				}
				last.recordSeat(firmRound, plan, validUntil, chain.seqno, time.Unix(int64(now), 0))
				m := &message{plan: plan, seqno: chain.seqno, validUntil: validUntil}
				m.takenAt = now + uint32(1+random.Intn(6))
				switch random.Intn(5) {
				case 0: // lost
					m.takenAt = validUntil
					lost++
				case 1: // taken at the last moment
					m.takenAt = validUntil - 1
				}
				travelling = append(travelling, m)
			}
			nextPass = now + uint32(seatRecheck(base, time.Unix(int64(now), 0), firmRound, p.Auction, true, last)/time.Second)
		}
		if p.State.answers > p.Answering.MaxResponses {
			t.Errorf("round %v: %v answers", round, p.State.answers)
		}
		outbid := RateOf(chain.rival, million).Cmp(RateOf(chain.standing.SeatFee, chain.standing.LoanAmount)) > 0
		if outbid && p.State.answers < p.Answering.MaxResponses && !stopped {
			unanswered++
			// Nothing goes out in the last 60 s, and a send that got lost before that is waited for up to 210 s.
			if since := now - outbidAt; since > 300 {
				t.Errorf("round %v ends outbid with the bid %v s old", round, since)
			}
		}
		if stopped {
			stops++
		}
	}
	t.Logf("%v landed, %v lost, %v rounds stopped after three lost sends, %v others end outbid", landed, lost, stops,
		unanswered)
	if landed < 200 || lost < 50 {
		t.Errorf("only %v landed and %v lost, so this test proves little", landed, lost)
	}
}

// noBlock is a view whose block could not be read.
func noBlock() walletView { return walletView{} }

func atUnix(unix uint32) time.Time { return time.Unix(int64(unix), 0) }

// withoutLimits makes the pass one against a treasury without the loan size limits.
func (p *SeatPass) withoutLimits(t *testing.T, maxStake string) {
	t.Helper()
	p.Limits, p.In.Limits = nil, false
	p.In.MaxSeatFee = gram(t, "1000")
	p.ConfiguredCap, p.In.MaxStake = gram(t, maxStake), gram(t, maxStake)
}

// Without the loan size limits the treasury stores the cap as it was sent, so the request with the old, higher cap
// is not the send. When the new one never lands the round gets three sends, not one on every pass.
func TestALoweredCapHasToBeSeen(t *testing.T) {
	p := firmPass(t)
	p.withoutLimits(t, "2200000")
	p.stand(gram(t, "50"), gram(t, "1000000"), gram(t, "2500000"))
	last, sends, start := sendRecord{}, 0, firmSince-14400
	p.closeAtSince()
	var plan SeatPlan
	for pass := uint32(0); pass < 12; pass++ {
		p.Now = start + pass*240
		if p.lookForLastSend(&last, firmRound, atUnix(p.Now), func() uint64 { return 1000 }, func() walletView {
			return walletView{blockTime: p.Now - 3}
		}) {
			t.Fatalf("pass %v: the request with the old cap counts as landed", pass)
		}
		if plan = PlanSeatPass(p); plan.Outcome == seatSend {
			sends++
			validUntil, _ := plan.Window.plan(p.Now)
			last.recordSeat(firmRound, plan, validUntil, 9, atUnix(p.Now))
		}
	}
	if sends != maxSends || plan.Outcome != seatStopped {
		t.Errorf("%v sends in 12 passes, last outcome %v; want %v sends and a stop", sends, plan.Outcome, maxSends)
	}
}

// An answer keeps the standing request's cap while the configured one waits, and it is the cap it carried that
// shows whether it landed.
func TestLandedComparesTheCapThatWasSent(t *testing.T) {
	million := gram(t, "1000000")
	for _, limits := range []bool{false, true} {
		for _, c := range []struct {
			configured, sent, stored string
			landed                   bool
		}{
			{"3400000", "3300000", "3300000", true},
			{"3300000", "3400000", "3300000", false},
			// The ceiling rose on the way, and with the limits the treasury stored the cap at it.
			{"3300000", "3300000", "3400000", limits},
		} {
			p := firmPass(t)
			if !limits {
				p.withoutLimits(t, c.configured)
			}
			p.ConfiguredCap, p.In.MaxStake = gram(t, c.configured), gram(t, c.configured)
			p.stand(gram(t, "52"), million, gram(t, c.stored))
			p.inFlight(gram(t, "52"), million, gram(t, c.sent), p.Now-20, p.Now+150)
			last := p.Last
			if got := p.lookForLastSend(&last, firmRound, atUnix(p.Now), func() uint64 { return 1000 }, noBlock); got != c.landed {
				t.Errorf("limits %v, %+v: landed %v", limits, c, got)
			}
			if p.Unshown.Exists == c.landed || (last.round == 0) != c.landed {
				t.Errorf("limits %v, %+v: unshown %+v, record of round %v", limits, c, p.Unshown, last.round)
			}
		}
	}
}

// The pool floor may rise while a send travels, and the treasury stores the one in force when it lands.
func TestAnAnswerThatLandsAfterThePoolFloorRoseIsSeen(t *testing.T) {
	million := gram(t, "1000000")
	sendAndLand := func(p SeatPass) (landed bool) {
		plan := PlanSeatPass(p)
		if plan.Outcome != seatSend {
			t.Fatalf("outcome %v (%v)", plan.Outcome, plan.Why)
		}
		last := sendRecord{}
		last.recordSeat(firmRound, plan, p.Now+177, 9, atUnix(p.Now))
		stored := LoadRequest(seatRequestFull(plan.Bid.F, plan.In.Loan, PoolFloorFor(bi(poolRate*11/10), plan.In.Loan),
			plan.Staked, plan.In.MaxStake))
		p.Standing = &stored
		p.Now += 15
		return p.lookForLastSend(&last, firmRound, atUnix(p.Now), func() uint64 { return 1000 }, noBlock)
	}
	answer := firmPass(t)
	answer.rivals(gram(t, "51"), million)
	loan := firmPass(t)
	loan.In.Loan = gram(t, "1200000")
	first := firmPass(t)
	first.Standing, first.In.Posted = nil, bi(0)
	first.rivals()
	for name, p := range map[string]SeatPass{"an answer": answer, "a changed loan": loan, "a first request": first} {
		if !sendAndLand(p) {
			t.Errorf("%v stored with a pool floor that rose is not called landed", name)
		}
	}

	// A resend after a floor fall carries the terms of the request it replaces, which still shows the old floor.
	fall := firmPass(t)
	fall.In.RPool = bi(poolRate * 9 / 10)
	plan := PlanSeatPass(fall)
	wantSend(t, "a resend after a floor fall", plan, million, gram(t, "50"))
	last := sendRecord{}
	last.recordSeat(firmRound, plan, fall.Now+177, 9, atUnix(fall.Now))
	if fall.lookForLastSend(&last, firmRound, atUnix(fall.Now+15), func() uint64 { return 1000 }, noBlock) {
		t.Error("the request at the old pool floor counts as the resend")
	}

	// A raise is sent, the floor falls, and the raise is sent again. The first copy lands at the old floor: the
	// second is still on its way, so it is not landed.
	raise := firmPass(t)
	raise.rivals(gram(t, "51"), million)
	plan = PlanSeatPass(raise)
	wantOutcome(t, "a raise", plan, seatSend)
	stored := LoadRequest(seatRequestFull(plan.Bid.F, million, plan.Terms.Pool, plan.Staked, plan.In.MaxStake))
	last = sendRecord{}
	last.recordSeat(firmRound, plan, raise.Now+177, 9, atUnix(raise.Now))
	plan.Terms.Pool = PoolFloorFor(bi(poolRate*9/10), million)
	last.recordSeat(firmRound, plan, raise.Now+121+177, 10, atUnix(raise.Now+121))
	raise.Standing = &stored
	if raise.lookForLastSend(&last, firmRound, atUnix(raise.Now+136), func() uint64 { return 1000 }, noBlock) {
		t.Error("the first copy at the old pool floor counts as the second")
	}
	// The same terms in another round are no repeat.
	last = sendRecord{}
	last.recordSeat(firmRound-1, plan, 1, 9, atUnix(1))
	last.recordSeat(firmRound, plan, raise.Now+177, 10, atUnix(raise.Now))
	if !last.newTerms {
		t.Error("a send of another round counts as the first copy")
	}
}

// A pass can fail before it has read any time of the round. It is tried again on the times last read, but never on
// those of another round.
func TestAFailedPassIsTriedAgainOnTheRoundsTimes(t *testing.T) {
	savedAuction, savedSent := knownAuction, sent
	defer func() { knownAuction, sent = savedAuction, savedSent }()
	sent = sendRecord{}
	a := AuctionClose{Status: 1, Close: firmClose, ParticipateSince: firmSince}
	known := auctionTimes{round: firmRound, auction: a, answering: true}
	for _, c := range []struct {
		name  string
		known auctionTimes
		now   uint32
		want  time.Duration
	}{
		{"before the last 20 minutes", known, firmClose - 1230, 30 * time.Second},
		{"C - 975", known, firmClose - 975, 10 * time.Second},
		{"C - 900", known, firmClose - 900, 15 * time.Second},
		{"after participate_since", known, firmSince, time.Minute},
		{"not answering", auctionTimes{round: firmRound, auction: a}, firmClose - 975, time.Minute},
		{"nothing known", auctionTimes{}, firmClose - 975, time.Minute},
	} {
		if got := c.known.retry(atUnix(c.now), sendRecord{}); got != c.want {
			t.Errorf("%v: %v, want %v", c.name, got, c.want)
		}
	}

	// Nothing can be sent for the round after participate_since, so a send of it is not looked for in a hurry either.
	if got := known.retry(atUnix(firmSince+5), sendRecord{round: firmRound, validUntil: firmSince - 5}); got != time.Minute {
		t.Errorf("after participate_since, with a send not shown: %v", got)
	}

	// A whole pass that fails at its first step, with no borrower.yaml to read.
	t.Chdir(t.TempDir())
	now := uint32(time.Now().Unix())
	knownAuction = auctionTimes{round: now + 7200, answering: true,
		auction: AuctionClose{Status: 1, Close: now + 1100, ParticipateSince: now + 3600}}
	if wait := RequestLoan(); LastRequestError() == nil || wait <= 0 || wait > 15*time.Second {
		t.Errorf("a failed pass 1100 s before the close: again in %v (%v)", wait, LastRequestError())
	}
	knownAuction = auctionTimes{}
	if wait := RequestLoan(); wait != time.Minute {
		t.Errorf("a failed pass with nothing known: again in %v", wait)
	}
}

func TestTheTimesOfAnotherRoundAreForgotten(t *testing.T) {
	saved := knownAuction
	defer func() { knownAuction = saved }()
	a := AuctionClose{Status: 1, Close: firmClose, ParticipateSince: firmSince}
	knownAuction = auctionTimes{round: firmRound, auction: a, answering: true}
	forgetOtherRounds(firmRound)
	if knownAuction.auction != a {
		t.Error("the times of the round itself are gone")
	}
	forgetOtherRounds(firmRound + 65536)
	if got := knownAuction.retry(atUnix(firmClose-975), sendRecord{}); got != time.Minute {
		t.Errorf("the next round is tried again in %v, on the times of the last one", got)
	}
}

// A held answer is about the request that stands. The configured loan and max_stake may be others by now.
func TestAHeldAnswerGivesNoAdviceOnTheConfiguredLoan(t *testing.T) {
	large := gram(t, "3140000") // under the ceiling of 3,150,000 only with less collateral than is posted
	pass := func(loan *big.Int) SeatPass {
		p := firmPass(t)
		p.stand(SeatFeeFor(bi(50000), loan), loan, bi(0))
		p.rivals(gram(t, "60"), gram(t, "1000000"))
		p.In.Loan = gram(t, "900000")
		p.closeAtSince() // so that the lower configured loan is too late
		p.Now = firmSince - 600
		return p
	}
	passes := map[string]SeatPass{"stake ceiling": pass(large)}
	low := pass(gram(t, "1000000"))
	low.Limits = limitsAt(t, "1000001")
	passes["minimum of"] = low
	capped := pass(gram(t, "1000000"))
	capped.withoutLimits(t, "2000000")
	capped.stand(gram(t, "50"), gram(t, "1000000"), gram(t, "1010000"))
	capped.rivals(gram(t, "60"), gram(t, "1000000"))
	passes["max_stake of"] = capped
	small := pass(gram(t, "1000000"))
	small.withoutLimits(t, "0")
	small.Floors = &AuctionFloors{StakeCapFloor: bi(0), MinRequestStake: gram(t, "2000000")}
	passes["min_request_stake"] = small
	network := pass(gram(t, "1000000"))
	network.MinStake = gram(t, "1500000")
	passes["network's min_stake"] = network
	rate := pass(gram(t, "1000000"))
	rate.In.Cfg.MaxRate = bi(4_000_000)
	passes["1/256"] = rate
	for name, p := range passes {
		plan := p.plan(p.standingInputs(), true)
		wantOutcome(t, name, plan, seatHeld)
		if !strings.Contains(plan.Why, name) {
			t.Errorf("held for %q, want one about %v", plan.Why, name)
		}
		if strings.Contains(plan.Why, "borrow.loan") || strings.Contains(plan.Why, "borrow.max_stake") {
			t.Errorf("%v: advice that does not apply: %q", name, plan.Why)
		}
		if name != "1/256" && !strings.Contains(plan.Why, "standing request") {
			t.Errorf("%v: the line does not name the standing request: %q", name, plan.Why)
		}
		if strings.Contains(plan.Why, "%!") {
			t.Errorf("%v: %q", name, plan.Why)
		}
	}
}

// After the wait for its transaction failed, a send has no logical time to compare the view with. A view that lags
// then still shows the request an edit replaced, and an answer on that one would undo the edit.
func TestALaggingViewDoesNotEndTheWait(t *testing.T) {
	million := gram(t, "1000000")
	p := firmPass(t)
	signed, validUntil := firmClose-3000, firmClose-2823
	p.rivals(gram(t, "55"), million)
	p.inFlight(gram(t, "60"), gram(t, "1200000"), bi(0), signed, validUntil) // the edit, which landed
	if p.Last.lt != 0 {
		t.Fatal("the send has a transaction, so this test proves nothing")
	}
	const accepted = 10 // the wallet took the message
	for _, now := range []uint32{validUntil + 30, validUntil + 60, validUntil + 300} {
		for _, blockTime := range []uint32{validUntil - 20, validUntil + 5, validUntil + 29} {
			p.look(now, blockTime, accepted)
			if plan := PlanSeatPass(p); plan.Outcome != seatWaits {
				t.Errorf("%v s after the expiry, on a block %v s after it: outcome %v on a loan of %v", now-validUntil,
					int64(blockTime)-int64(validUntil), plan.Outcome, plan.In.Loan)
			}
		}
	}
	// A block 30 s past the expiry would show it.
	p.look(validUntil+35, validUntil+30, accepted)
	if plan := PlanSeatPass(p); plan.Outcome != seatSend {
		t.Errorf("on a block 30 s after the expiry: outcome %v", plan.Outcome)
	}
	// With the block's time but not the seqno, only those 30 s count.
	p.Unshown = p.Last.unshown(atUnix(validUntil+20), 1000, func() walletView { return walletView{blockTime: validUntil + 15} })
	wantOutcome(t, "the seqno could not be read", PlanSeatPass(p), seatWaits)

	// A message signed close to its limit expires early. With no block to read it is waited for 120 s all the same.
	p.inFlight(gram(t, "60"), gram(t, "1200000"), bi(0), signed, signed+51)
	p.look(signed+119, 0, 0)
	wantOutcome(t, "119 s after the send, no block", PlanSeatPass(p), seatWaits)
	p.look(signed+120, 0, 0)
	if plan := PlanSeatPass(p); plan.Outcome != seatSend {
		t.Errorf("120 s after the send, no block: outcome %v", plan.Outcome)
	}
}

// A view older than the wallet's transaction proves nothing, even when the send's time is up.
func TestAViewOlderThanTheTransactionKeepsTheWait(t *testing.T) {
	p := firmPass(t)
	p.rivals(gram(t, "55"), gram(t, "1000000"))
	p.inFlight(gram(t, "52"), gram(t, "1000000"), bi(0), p.Now-300, p.Now-123)
	for lt, want := range map[uint64]seatOutcome{999: seatSend, 1000: seatWaits, 2000: seatWaits} {
		p.Last.lt = lt
		p.look(p.Now, p.Now-3, 10)
		if p.Unshown.InFlight {
			t.Fatal("still in flight, so this test proves nothing")
		}
		wantOutcome(t, "an old view", PlanSeatPass(p), want)
	}
}

func TestRecordOfASeatSend(t *testing.T) {
	million := gram(t, "1000000")
	p := firmPass(t)
	p.rivals(gram(t, "55"), million)
	plan := PlanSeatPass(p)
	if plan.Outcome != seatSend || plan.Bid.Collateral.Cmp(p.In.Posted) >= 0 {
		t.Fatalf("outcome %v, collateral %v; want an answer that needs less than is posted", plan.Outcome, plan.Bid.Collateral)
	}
	// The treasury keeps what is posted, and a view that shows less has not seen the send.
	if plan.Staked.Cmp(p.In.Posted) != 0 {
		t.Errorf("staked %v, want the posted %v", plan.Staked, p.In.Posted)
	}
	last := sendRecord{}
	last.recordSeat(firmRound, plan, firmClose-100, 77, atUnix(p.Now))
	if last.validUntil != firmClose-100 || last.seqno != 77 || last.loan.Cmp(million) != 0 ||
		last.minPayment.Cmp(plan.Bid.F) != 0 || last.collateral.Cmp(p.In.Posted) != 0 || last.attempts != 1 {
		t.Errorf("recorded %+v", last)
	}
	if last.expiry() != firmClose-100 {
		t.Errorf("expiry %v", last.expiry())
	}
}

// The treasury stored a cap at the ceiling of its day. When the ceiling rises the request still has the cap that is
// configured, and is not sent again.
func TestACapStoredAtAnOlderCeilingStands(t *testing.T) {
	p := firmPass(t)
	p.ConfiguredCap = gram(t, "2200000")
	raised, ok := p.Limits.SendCap(p.ConfiguredCap)
	stored := gram(t, "3100000")
	if !ok || raised.Cmp(stored) <= 0 {
		t.Fatalf("the cap is sent as %v, so this test proves nothing", raised)
	}
	p.In.MaxStake = raised
	p.stand(gram(t, "50"), gram(t, "1000000"), stored)
	wantOutcome(t, "a cap stored at an older ceiling", PlanSeatPass(p), seatStands)
}
