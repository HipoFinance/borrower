package borrower

import (
	"fmt"
	"log"
	"math/big"

	"github.com/xssnick/tonutils-go/tlb"
)

// SeatInputs is what a seat mode pass knows when it sizes a bid. Amounts are nanoGRAM, rates nanoGRAM
// per GRAM lent.
type SeatInputs struct {
	Loan *big.Int
	// Stake is borrow.stake, own stake that rides on top of the collateral.
	Stake *big.Int
	// MaxStake is the cap sent, after the raise to stake_cap_floor or to the stake ceiling; 0 for no cap.
	MaxStake *big.Int
	// Posted is the collateral of our standing request, 0 when there is none.
	Posted *big.Int
	// Standing is our standing request, nil when there is none. A re-send that lowers the rate is judged
	// against what that request can pay, on its own fields.
	Standing *Request
	// Slack is what the attached request fee exceeds the treasury's request_loan_fee read by. The
	// treasury keeps the fee itself, so the slack stays as collateral.
	Slack *big.Int
	// RMin and RPool are get_treasury_state indices 33 and 34.
	RMin, RPool *big.Int
	// BorrowerFee is index 20: while it is above 0 the loan owes the burn floor.
	BorrowerFee uint16
	// Flat and Prop are config 40's fines (the contract's punishment_params).
	Flat, Prop *big.Int
	// MaxSeatFee is borrow.max_seat_fee, the most seat fee per loan including top-up; 0 when unset.
	MaxSeatFee *big.Int
	Cfg        SeatConfig
	Punishment PunishmentFunc
	// Limits is true against a treasury with the loan size limits, where the top-up pays no seat fee and no
	// consent to it is asked.
	Limits bool
}

// SeatTerms are the parts of a seat bid that do not depend on the fee actually sent.
type SeatTerms struct {
	// FMin is the fee at the treasury's minimum rate, FBid the fee at the rate this config bids, and FCap
	// the most fee max_seat_rate allows on this loan.
	FMin, FBid, FCap *big.Int
	// RBid is the rate bid, Lifted whether the treasury's minimum raised a fixed seat_rate to it.
	RBid   *big.Int
	Lifted bool
	// Pool is m, the pool floor of the loan, and Burn b.
	Pool, Burn *big.Int
}

// PlanSeatTerms works out the fee and the pool floor of the configured bid, and refuses, with the
// reason, when the operator's consent does not cover them: max_seat_rate unset or below the treasury's
// minimum, a pool floor rate above max_pool_floor_rate, or a rate the treasury would refuse outright.
func PlanSeatTerms(in SeatInputs) (SeatTerms, string) {
	var t SeatTerms
	if in.Loan.Sign() <= 0 {
		return t, "borrow.loan must be above 0"
	}
	if in.Cfg.MaxRate == nil {
		return t, fmt.Sprintf("The treasury's minimum seat fee rate is %v GRAM per 1,000,000 lent. Nothing is sent "+
			"until borrow.max_seat_rate is set to the most you agree to pay per 1,000,000 GRAM lent",
			RateString(in.RMin))
	}
	if in.RPool.Cmp(in.Cfg.MaxPoolRate) > 0 {
		return t, fmt.Sprintf("The treasury's pool floor is %v GRAM per 1,000,000 lent, above "+
			"borrow.max_pool_floor_rate (%v). Nothing is sent. Set borrow.max_pool_floor_rate to the most you "+
			"agree to pay the pool per 1,000,000 GRAM lent to bid again", RateString(in.RPool),
			RateString(in.Cfg.MaxPoolRate))
	}
	t.RBid, t.Lifted = SeatBidRate(in.RMin, in.Cfg)
	t.FMin = SeatFeeFor(in.RMin, in.Loan)
	t.FBid = SeatFeeFor(t.RBid, in.Loan)
	t.FCap = SeatFeeFor(in.Cfg.MaxRate, in.Loan)
	if t.FBid.Cmp(t.FCap) > 0 {
		return t, fmt.Sprintf("The treasury's minimum seat fee rate is %v GRAM per 1,000,000 lent, above "+
			"borrow.max_seat_rate (%v). Nothing is sent. Raise borrow.max_seat_rate to bid again",
			RateString(in.RMin), RateString(in.Cfg.MaxRate))
	}
	if !RateCapOK(t.FBid, in.Loan) || !RateCapOK(t.FCap, in.Loan) {
		return t, "A seat fee of 1/256 per GRAM lent or more is refused by the treasury. Lower borrow.seat_rate " +
			"and borrow.max_seat_rate, or raise borrow.loan"
	}
	t.Pool = PoolFloorFor(in.RPool, in.Loan)
	t.Burn = new(big.Int)
	if in.BorrowerFee > 0 {
		t.Burn.Set(minBurn)
	}
	return t, ""
}

// SeatBid is a bid at a fixed seat fee F: its collateral and what top-up that collateral lets the loan
// take.
type SeatBid struct {
	F          *big.Int
	Collateral *big.Int
	Punishment *big.Int
	// OK is false when the closed form came out short of the treasury's own punishment figure; Refusal
	// says so. Nothing may be sent then.
	OK      bool
	Refusal string
	// TopUp is A_max, nil for no limit, and FeeWithTopUp is F'_max, nil for no bound.
	TopUp, FeeWithTopUp *big.Int
	// Consent is why the top-up is not agreed to, "" when it is, or when no top-up can be bought.
	Consent string
	// Lowering is a line to log when the bid lowers the standing request's fee and so is sent although its
	// top-up fee is above max_seat_fee: it strictly reduces what the operator can pay.
	Lowering string
}

// SizeSeatBid sizes the collateral of a bid of fee F, the top-up it can take, and checks the operator's
// consent to the seat fee that top-up would pay.
func SizeSeatBid(in SeatInputs, t SeatTerms, fee *big.Int) SeatBid {
	b := SeatBid{F: fee}
	s, p, ok := SizeSeatRequest(in.Loan, t.Pool, t.Burn, fee, in.Stake, in.Cfg.Headroom, in.Flat, in.Prop,
		in.Punishment)
	if !ok {
		b.Refusal = "The collateral this bid needs does not cover the treasury's own punishment figure; the " +
			"treasury would refuse it. Nothing is sent"
		return b
	}
	b.OK, b.Collateral, b.Punishment = true, s, p

	// A replacement only tops up, and every send attaches the fee with its slack, which the treasury keeps
	// as stake: it holds max(S, posted) + slack.
	lower := s
	if in.Posted.Cmp(lower) > 0 {
		lower = in.Posted
	}
	held := new(big.Int).Add(lower, in.Slack)
	b.TopUp = TopUpRoom(in.Loan, held, lower, in.MaxStake, t.Pool, fee, t.Burn, in.Flat, in.Prop)
	b.FeeWithTopUp = SeatFeeWithTopUpFor(in.Limits, fee, in.Loan, b.TopUp)
	if in.Limits {
		// A loan pays at most its seat fee F, which max_seat_rate already bounds: nothing more to agree to.
		return b
	}

	buys := new(big.Int).Add(in.Stake, in.Cfg.Headroom).Sign() > 0
	posted := in.Posted.Cmp(new(big.Int).Add(s, in.Slack)) > 0
	if !buys && !posted {
		return b
	}
	if b.FeeWithTopUp != nil && b.FeeWithTopUp.Cmp(in.MaxSeatFee) <= 0 {
		return b
	}
	if st := in.Standing; st != nil && b.FeeWithTopUp != nil &&
		new(big.Int).Mul(fee, st.LoanAmount).Cmp(new(big.Int).Mul(st.SeatFee, in.Loan)) < 0 {
		// Lowering the rate of the standing request: allowed when it strictly lowers the most that request can
		// pay, whatever max_seat_fee says, because leaving the standing one in place is worse. The standing
		// request is measured on its own loan, cap, pool floor, fee and burn floor, with the collateral posted.
		burn := new(big.Int)
		if st.BorrowerFee > 0 {
			burn.Set(minBurn)
		}
		room := TopUpRoom(st.LoanAmount, in.Posted, in.Posted, st.MaxStake, st.MinPayment, st.SeatFee, burn,
			in.Flat, in.Prop)
		standingMax := SeatFeeWithTopUp(st.SeatFee, st.LoanAmount, room)
		if standingMax == nil || b.FeeWithTopUp.Cmp(standingMax) < 0 {
			b.Lowering = fmt.Sprintf("Lowering the seat fee to %v GRAM: the most it can pay with top-up, %v GRAM, is "+
				"below the %v GRAM the standing request can pay", tlb.FromNanoTON(fee).String(),
				grams(b.FeeWithTopUp), grams(standingMax))
			return b
		}
	}
	what := "Own stake and topup_headroom"
	if !buys {
		what = fmt.Sprintf("The collateral already posted for this round (%v GRAM, more than this bid needs)",
			tlb.FromNanoTON(in.Posted).String())
	}
	b.Consent = fmt.Sprintf("%v can buy a top-up of up to %v GRAM, which pays a seat fee of up to %v GRAM, above "+
		"borrow.max_seat_fee (%v GRAM). Nothing is sent. Raise borrow.max_seat_fee to at least that fee to "+
		"agree to it, or set borrow.stake and borrow.topup_headroom to 0", what, grams(b.TopUp),
		grams(b.FeeWithTopUp), tlb.FromNanoTON(in.MaxSeatFee).String())
	return b
}

// SeatFloorFell is true when the pool floor in force is below the one the standing request stored by at least
// requestFee, so the request is sent again at the lower floor. A performing loan pays the larger of its share
// and nine tenths of the stored min_payment, so the lower floor saves money only in a round that earns more than
// a tenth below the old rate, or for a loan that is not elected; then a 10% fall saves tens of GRAM per million
// lent. Otherwise the resend costs one request fee. The owner keeps it as insurance (2026-12-22). A fall smaller
// than the fee (a rounding step when the higher measured rate rolls off) is never resent. A floor that rose is no reason to resend: the stored, lower min_payment is kept
// (StandingSeatCollateral).
func SeatFloorFell(standing *Request, t SeatTerms, requestFee *big.Int) bool {
	saving := new(big.Int).Sub(standing.MinPayment, t.Pool)
	return saving.Sign() > 0 && saving.Cmp(requestFee) >= 0
}

// StandingSeatCollateral is the collateral a standing seat request needs to stay as it is, at fee F, and
// false when the closed form comes out short of the treasury's punishment figure. It is SizeSeatBid's
// collateral on the request's own stored pool floor (MinPayment) and burn floor, not on the pool floor of a
// new bid: the treasury keeps the stored min_payment until the request is replaced, and decide_loan_requests
// and recovery read that, so a pool floor that rose after a settlement while the request stood is no
// reason to top it up and pay another request fee. current is the collateral already sized for a new bid
// (t.Pool and t.Burn), returned as it is when the standing request's floors are the same, which saves a
// punishment read.
func StandingSeatCollateral(in SeatInputs, t SeatTerms, standing *Request, fee, current *big.Int) (*big.Int, bool) {
	burn := new(big.Int)
	if standing.BorrowerFee > 0 {
		burn.Set(minBurn)
	}
	if standing.MinPayment.Cmp(t.Pool) == 0 && burn.Cmp(t.Burn) == 0 {
		return current, true
	}
	s, _, ok := SizeSeatRequest(in.Loan, standing.MinPayment, burn, fee, in.Stake, in.Cfg.Headroom, in.Flat,
		in.Prop, in.Punishment)
	return s, ok
}

func grams(v *big.Int) string {
	if v == nil {
		return "any number of"
	}
	return tlb.FromNanoTON(v).String()
}

// considerSeatAnswer decides the seat fee to send for a standing request. It is the larger of the
// configured bid and the standing fee (an answer never lowers it), capped at max_seat_rate's fee, unless
// another request outranks ours and the cap can beat one, in which case it is the answer, which is also
// returned.
func considerSeatAnswer(participation *Participation, ourAddress *big.Int, standing *Request, answering Answering,
	state *roundState, loan *big.Int, t SeatTerms, step *big.Int, formattedRound string) (*big.Int, *big.Int) {
	target := t.FBid
	// The standing fee is compared as a rate: scaled to this loan, rounded up, since the loan may differ.
	scaled := standing.SeatFee
	if standing.LoanAmount.Cmp(loan) != 0 && standing.LoanAmount.Sign() > 0 {
		scaled = ceilMulDiv(standing.SeatFee, loan, standing.LoanAmount)
	}
	if scaled.Cmp(target) > 0 {
		target = scaled
	}
	if target.Cmp(t.FCap) > 0 {
		target = t.FCap
	}
	if !answering.Respond || participation.Requests == nil {
		return target, nil
	}
	all, err := participation.Requests.LoadAll()
	if err != nil {
		panic(fmt.Sprintf("Error in reading the round's requests: %v", err))
	}
	var rivals []RankedRequest
	for _, kv := range all {
		addr := kv.Key.MustLoadBigUInt(256)
		if isIgnored(addr, answering.Ignore) {
			continue
		}
		rivals = append(rivals, SeatRankOf(addr, LoadRequest(kv.Value.MustToCell())))
	}
	// Ranked as what is about to be sent, so a configured bid that already outranks the rival is no answer.
	ourKey := SeatSortKey(target, loan)
	outranking := Outranked(ourKey, ourAddress, rivals)
	if len(outranking) == 0 {
		return target, nil
	}
	f1 := SeatAnswer(target, loan, t.FMin, t.FCap, step, state.answers, outranking)
	if state.lastAnswer != nil && state.answers > 0 {
		// The same answer again is a re-send, not a further one: the step doubles with each answer sent, so
		// the answer that was last sent is the one computed with one answer fewer.
		if prev := SeatAnswer(target, loan, t.FMin, t.FCap, step, state.answers-1, outranking); prev != nil &&
			prev.Cmp(state.lastAnswer) == 0 {
			f1 = prev
		}
	}
	if f1 == nil {
		log.Printf("   🏁 Outranked in round %v by %v request(s), none the cap of %v GRAM per 1,000,000 lent can beat",
			formattedRound, len(outranking), RateOfCap(t.FCap, loan))
		return target, nil
	}
	if state.answers >= answering.MaxResponses && (state.lastAnswer == nil || state.lastAnswer.Cmp(f1) != 0) {
		log.Printf("   🛑 Outranked in round %v, but the %v answers allowed are used; not answering",
			formattedRound, answering.MaxResponses)
		return target, nil
	}
	log.Printf("   📣 Outranked in round %v; answering with seat fee %v GRAM (cap %v GRAM)",
		formattedRound, tlb.FromNanoTON(f1).String(), tlb.FromNanoTON(t.FCap).String())
	return f1, f1
}

// RateOfCap is the rate of a fee on a loan, as the logs show it.
func RateOfCap(fee, loan *big.Int) string { return RateString(RateOf(fee, loan)) }

// describeSeatBid says what a seat bid pays and what it can buy, for the log and the dry run.
func describeSeatBid(in SeatInputs, t SeatTerms, b SeatBid) []string {
	return []string{
		fmt.Sprintf("Seat fee: %v GRAM, %v GRAM per 1,000,000 lent (the treasury's minimum is %v; at most %v)",
			tlb.FromNanoTON(b.F).String(), RateOfCap(b.F, in.Loan), RateString(in.RMin),
			RateString(in.Cfg.MaxRate)),
		fmt.Sprintf("Pool floor: %v GRAM, %v GRAM per 1,000,000 lent, set by the treasury (at most %v)",
			tlb.FromNanoTON(t.Pool).String(), RateString(in.RPool), RateString(in.Cfg.MaxPoolRate)),
		fmt.Sprintf("Collateral: %v GRAM, covering the pool floor, the seat fee, the burn floor and a punishment of "+
			"%v GRAM", tlb.FromNanoTON(b.Collateral).String(), tlb.FromNanoTON(b.Punishment).String()),
		fmt.Sprintf("Top-up room A_max: %v GRAM; seat fee with it F'_max: %v GRAM (borrow.max_seat_fee: %v GRAM)",
			grams(b.TopUp), grams(b.FeeWithTopUp), tlb.FromNanoTON(in.MaxSeatFee).String()),
	}
}
