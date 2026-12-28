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
	// LastMinutes is true when a change can no longer land before the last 15 minutes before the close, so that an
	// answer must raise the standing rate by the step.
	LastMinutes bool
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
	// LastMinutes is SeatInputs.LastMinutes.
	LastMinutes bool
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
	t.LastMinutes = in.LastMinutes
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
// than the fee (a rounding step when the higher measured rate rolls off) is never resent. A floor that rose is no
// reason to resend: the stored, lower min_payment is kept (StandingSeatCollateral). The resend keeps the rate,
// so it goes out only while it can land before the last 15 minutes before the close (changeWindow).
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

// changedSeatFee is the seat fee the configured bid sends to replace a standing request, on a loan that may
// differ. The treasury refuses a lower rate, so it is the configured fee or the standing rate, whichever is
// higher. When the config is a whole step or more above the standing rate the fee is a whole step up at least, so
// that rounding cannot leave it a nanoGRAM short of what the last 15 minutes before the close ask for.
func changedSeatFee(standing *Request, loan, configured *big.Int) *big.Int {
	if standing.LoanAmount.Sign() <= 0 {
		return configured
	}
	fee := configured
	if kept := KeptSeatFee(standing.SeatFee, standing.LoanAmount, loan); kept.Cmp(fee) > 0 {
		fee = kept
	}
	step := new(big.Int).Add(RateOf(standing.SeatFee, standing.LoanAmount), lastMinutesRaise)
	configuredRate := RateOf(configured, loan)
	if configuredRate.Cmp(step) < 0 {
		return fee
	}
	raised := RaisedSeatFee(standing.SeatFee, standing.LoanAmount, loan)
	if raised.Cmp(fee) > 0 && RateOf(raised, loan).Cmp(configuredRate) <= 0 {
		fee = raised
	}
	return fee
}

// keptRateNote is the line that says why the standing request keeps a rate the config no longer asks for, "" when
// the config does not ask for less. configured is the rate this config bids and maxRate its max_seat_rate.
func keptRateNote(standing *Request, configured, maxRate *big.Int) string {
	if standing.LoanAmount.Sign() <= 0 {
		return ""
	}
	rate := RateOf(standing.SeatFee, standing.LoanAmount)
	if rate.Cmp(maxRate) > 0 {
		return fmt.Sprintf("The standing request's rate of %v GRAM per 1,000,000 lent is above borrow.max_seat_rate "+
			"(%v). A rate cannot be lowered while a request stands, so it stays as it is for this round and no "+
			"change to it is sent. borrow.max_seat_rate counts from the next round", RateString(rate),
			RateString(maxRate))
	}
	if rate.Cmp(configured) > 0 {
		return fmt.Sprintf("The standing request's rate of %v GRAM per 1,000,000 lent is above the configured %v. A "+
			"rate cannot be lowered while a request stands, so it stays for this round. The configured rate "+
			"counts from the next round", RateString(rate), RateString(configured))
	}
	return ""
}

// considerSeatAnswer decides the seat fee to send for a standing request. It is the larger of the
// configured bid and the standing rate (changedSeatFee: a change never lowers it), unless
// another request outranks ours and the cap can beat one, in which case it is the answer, which is also
// returned. The standing rate may be above max_seat_rate, which the caller checks; an answer never is.
func considerSeatAnswer(participation *Participation, ourAddress *big.Int, standing *Request, answering Answering,
	state *roundState, loan *big.Int, t SeatTerms, step *big.Int, formattedRound string) (*big.Int, *big.Int) {
	target := changedSeatFee(standing, loan, t.FBid)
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
	least, ceiling := t.FMin, t.FCap
	if t.LastMinutes && standing.LoanAmount.Sign() > 0 {
		if raised := RaisedSeatFee(standing.SeatFee, standing.LoanAmount, loan); raised.Cmp(least) > 0 {
			least = raised
		}
		// The rounding of a whole step may add a nanoGRAM over the cap's fee. The rate is then still the cap's.
		if least.Cmp(ceiling) > 0 && RateOf(least, loan).Cmp(RateOf(ceiling, loan)) <= 0 {
			ceiling = least
		}
	}
	f1 := SeatAnswer(target, loan, least, ceiling, step, state.answers, outranking)
	if state.lastAnswer != nil && state.answers > 0 {
		// The same answer again is a re-send, not a further one: the step doubles with each answer sent, so
		// the answer that was last sent is the one computed with one answer fewer.
		if prev := SeatAnswer(target, loan, least, ceiling, step, state.answers-1, outranking); prev != nil &&
			prev.Cmp(state.lastAnswer) == 0 {
			f1 = prev
		}
	}
	if f1 == nil && t.LastMinutes {
		log.Printf("   🏁 Outranked in round %v by %v request(s). In the last 15 minutes an answer must raise the rate by "+
			"at least 1 GRAM per 1,000,000 lent, and with the cap of %v none can beat one of them",
			formattedRound, len(outranking), RateOfCap(t.FCap, loan))
		return target, nil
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
