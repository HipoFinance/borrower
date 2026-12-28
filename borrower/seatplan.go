package borrower

import (
	"fmt"
	"math/big"
	"time"

	"github.com/xssnick/tonutils-go/tlb"
)

// This file decides what one pass sends in the seat fee auction. It reads nothing itself: RequestLoan fills in a
// SeatPass from the chain and the config, and does what the SeatPlan says.

// SeatPass is what a pass knows when it decides.
type SeatPass struct {
	// In is the configured bid, with the posted collateral of the standing request.
	In SeatInputs
	// Standing is our request in the round, nil when there is none.
	Standing    *Request
	RewardShare uint16
	// ConfiguredCap is borrow.max_stake as written; In.MaxStake is what is sent for it.
	ConfiguredCap *big.Int
	// Limits is nil against a treasury without the loan size limits, and Floors against one with them.
	Limits     *SizeLimits
	Floors     *AuctionFloors
	MinStake   *big.Int
	RequestFee *big.Int
	MaxFactor  uint32
	Auction    AuctionClose
	Now        uint32
	// Round is the round as the logs show it.
	Round string

	Participation *Participation
	OurAddress    *big.Int
	Answering     Answering
	State         *roundState

	// Last is our last send for the round while the view does not show it, and Unshown what is known about it.
	Last    sendRecord
	Unshown unshownSend

	// Balance reads the wallet's balance.
	Balance func() *big.Int
}

// seatOutcome is what a pass does.
type seatOutcome int

const (
	// seatSend: send SeatPlan's request.
	seatSend seatOutcome = iota
	// seatStands: the standing request is the one this pass wants.
	seatStands
	// seatHeld: a request is wanted and cannot be sent; Why says so.
	seatHeld
	// seatWaits: our last send is not shown yet, and until it shows or expires nothing else is sent.
	seatWaits
	// seatStopped: the round has had all the sends it may have.
	seatStopped
)

// SeatPlan is what a pass sends, or why it sends nothing.
type SeatPlan struct {
	Outcome seatOutcome
	// Notes are lines to log whatever the outcome, and KeptRate one that is logged once.
	Notes    []string
	KeptRate string

	// Icon and Why are the line for seatHeld. ForTheRound is true when trying again in a minute cannot help.
	Icon, Why   string
	ForTheRound bool

	// The request of seatSend. In, Terms and Bid are what it was sized from; Bid.F is its seat fee.
	In    SeatInputs
	Terms SeatTerms
	Bid   SeatBid
	// Answer is the seat fee when the request answers an outbid, nil otherwise.
	Answer *big.Int
	// Replaces is the standing request it replaces, nil when there is none.
	Replaces *Request
	// Staked is the collateral the treasury holds once it lands, without the part of the fee it does not charge.
	Staked *big.Int
	// Value is what the message carries.
	Value  *big.Int
	Window sendWindow
}

func (p SeatPlan) held(icon, why string) SeatPlan {
	p.Outcome, p.Icon, p.Why = seatHeld, icon, why
	return p
}

// lookForLastSend looks for our last send of the round in this view, and reports whether it landed, outranked or
// not. The record of one that landed is cleared: it is not a refused request to send again. One that the view does
// not show goes into the pass with what is known about it.
func (p *SeatPass) lookForLastSend(last *sendRecord, round uint32, now time.Time, treasuryLT func() uint64,
	wallet func() walletView) (landed bool) {
	p.Unshown = unshownSend{}
	if last.landed(round, p.Standing, p.RewardShare, p.Limits != nil) {
		*last = sendRecord{}
		landed = true
	} else if last.round == round {
		p.Unshown = last.unshown(now, treasuryLT(), wallet)
	}
	p.Last = *last
	return landed
}

// PlanSeatPass plans the configured bid. When that is a change of the standing request and cannot be sent, whatever
// the reason, the pass goes on with the standing request as it is, so that an outbid is still answered: rivals are
// ranked against it and an answer keeps its loan and its max_stake.
func PlanSeatPass(p SeatPass) SeatPlan {
	p.In.LastMinutes = p.Standing != nil && inLastMinutes(p.Now, p.Auction)
	configured := p.plan(p.In, false)
	if p.Standing == nil || configured.Outcome == seatSend || configured.Outcome == seatStands ||
		configured.Outcome == seatStopped {
		return configured
	}
	answer := p.plan(p.standingInputs(), true)
	answer.KeptRate = configured.KeptRate
	if answer.Outcome == seatStands {
		// Not outranked, or no answer is possible: the reason the change waits is what there is to say.
		return configured
	}
	switch {
	case configured.Outcome != seatHeld || answer.Outcome == seatWaits || answer.Why == configured.Why:
	case answer.Outcome == seatSend:
		answer.Notes = append([]string{fmt.Sprintf("%v %v. The outbid is answered on the standing request's own loan "+
			"and max_stake", configured.Icon, configured.Why)}, answer.Notes...)
	default:
		answer.Notes = append([]string{fmt.Sprintf("%v %v", configured.Icon, configured.Why)}, answer.Notes...)
	}
	return answer
}

// standingInputs are the inputs of an answer that changes nothing but the seat fee. It posts only what the treasury
// needs beyond the collateral it already holds, so own stake and headroom are left out.
func (p SeatPass) standingInputs() SeatInputs {
	in := p.In
	in.Loan, in.Stake = p.Standing.LoanAmount, new(big.Int)
	in.Cfg.Headroom = new(big.Int)
	// The stored cap, raised as the treasury would raise it now.
	in.MaxStake = p.Standing.MaxStake
	if raised, ok := p.Limits.SendCap(in.MaxStake); ok {
		in.MaxStake = raised
	} else if raised, ok := FloorCap(in.MaxStake, p.Floors); ok {
		in.MaxStake = raised
	}
	return in
}

// plan works out one bid and every check on it. asItStands is true for the standing request itself, which is sent
// only as an answer.
func (p SeatPass) plan(in SeatInputs, asItStands bool) SeatPlan {
	plan := SeatPlan{In: in, Replaces: p.Standing}
	var why string
	if plan.Terms, why = PlanSeatTerms(in); why != "" {
		if asItStands && in.Cfg.MaxRate != nil && !RateCapOK(SeatFeeFor(in.Cfg.MaxRate, in.Loan), in.Loan) {
			why = "A seat fee of 1/256 per GRAM lent or more is refused by the treasury. Lower borrow.max_seat_rate"
		}
		return plan.held("⛔", why)
	}
	if plan.Terms.Lifted && !asItStands {
		plan.Notes = append(plan.Notes, fmt.Sprintf("ℹ️  borrow.seat_rate of %v is below the treasury's minimum of %v; "+
			"bidding the minimum, which max_seat_rate covers", RateString(in.Cfg.Rate), RateString(in.RMin)))
	}

	price := plan.Terms.FBid
	if p.Standing != nil {
		if asItStands {
			plan.Terms.FBid = p.Standing.SeatFee
		} else {
			plan.KeptRate = keptRateNote(p.Standing, plan.Terms.RBid, in.Cfg.MaxRate)
		}
		price, plan.Answer = considerSeatAnswer(p.Participation, p.OurAddress, p.Standing, p.Answering, p.State, in.Loan,
			plan.Terms, in.Cfg.Step, p.Round)
		if asItStands && plan.Answer == nil {
			plan.Outcome = seatStands
			return plan
		}
	}

	plan.Bid = SizeSeatBid(in, plan.Terms, price)
	if !plan.Bid.OK {
		return plan.held("⚠️ ", plan.Bid.Refusal)
	}
	collateral := plan.Bid.Collateral
	if !CoversMinStake(collateral, in.Loan, p.MinStake) {
		if asItStands {
			return plan.held("⚠️ ", p.unanswered(collateral, "Together they are under the network's "+
				"min_stake of %v GRAM plus 1", p.MinStake))
		}
		return plan.held("⚠️ ", fmt.Sprintf("A loan of %v GRAM with %v GRAM of collateral is under the "+
			"network's min_stake of %v GRAM plus 1; the treasury would refuse it. Raise borrow.loan",
			tlb.FromNanoTON(in.Loan).String(), tlb.FromNanoTON(collateral).String(), tlb.FromNanoTON(p.MinStake).String()))
	}

	if p.Standing != nil && plan.Answer == nil {
		stands, note := p.stands(in, plan.Terms, price, collateral)
		if note != "" {
			plan.Notes = append(plan.Notes, note)
		}
		if stands {
			if plan.Bid.Consent != "" {
				// Nothing is sent, so this is a warning: the standing request's collateral can buy more seat fee
				// than borrow.max_seat_fee allows.
				plan.Notes = append(plan.Notes, fmt.Sprintf("⚠️  The standing request: %v", plan.Bid.Consent))
			}
			plan.Outcome = seatStands
			return plan
		}
		if RateOf(p.Standing.SeatFee, p.Standing.LoanAmount).Cmp(in.Cfg.MaxRate) > 0 {
			held := plan.held("⛔", plan.KeptRate)
			held.KeptRate = ""
			return held
		}
	}
	if plan.Bid.Consent != "" {
		return plan.held("⛔", plan.Bid.Consent)
	}

	if outcome := p.afterLastSend(in.Loan, price); outcome != seatSend {
		plan.Outcome = outcome
		return plan
	}
	plan.Window = changeWindow(p.Auction, p.Standing, in.Loan, price)
	if _, ok := plan.Window.plan(p.Now); !ok {
		plan.ForTheRound = true
		return plan.held("⏩", p.tooLate(plan.Window))
	}
	return p.checkSizes(plan, asItStands)
}

// stands reports whether the standing request is the bid at this price and its collateral still covers what the
// treasury checks: a higher punishment or more own stake needs a top-up. That collateral is sized on the request's
// own stored pool floor, which the treasury keeps until the request is replaced: a pool floor that rose after a
// settlement is no reason to re-send.
func (p SeatPass) stands(in SeatInputs, t SeatTerms, price, collateral *big.Int) (stands bool, note string) {
	if p.Limits != nil && !p.Standing.UnchangedSeatLimits(in.Loan, price, p.RewardShare, p.ConfiguredCap) ||
		p.Limits == nil && !p.Standing.UnchangedSeat(in.Loan, price, p.RewardShare, in.MaxStake) {
		return false, ""
	}
	if SeatFloorFell(p.Standing, t, p.RequestFee) {
		return false, fmt.Sprintf("📉 The pool floor fell below the standing request's %v GRAM, to %v GRAM; the request "+
			"is to be sent again at the lower floor", grams(p.Standing.MinPayment), grams(t.Pool))
	}
	need, ok := StandingSeatCollateral(in, t, p.Standing, price, collateral)
	return ok && p.Standing.StakeAmount.Cmp(need) >= 0, ""
}

// afterLastSend says whether a request may follow our last send, seatSend when it may. While that send is in
// flight only the same loan and seat fee may be sent again, once the view is late enough to tell that it did not
// land. A different price could follow it into the treasury and be refused as a lower rate, or raise our own bid
// for nothing. Once it has expired anything may be sent, up to maxSends for the round.
func (p SeatPass) afterLastSend(loan, seatFee *big.Int) seatOutcome {
	switch {
	case !p.Unshown.Exists:
		return seatSend
	case p.Unshown.InFlight:
		if p.Unshown.TooSoon || p.Last.exhausted() || !p.Last.carried(loan, seatFee) {
			return seatWaits
		}
		return seatSend
	case p.Unshown.OldView:
		return seatWaits
	case p.Last.exhausted():
		return seatStopped
	}
	return seatSend
}

// tooLate is why a request is not sent any more at this time.
func (p SeatPass) tooLate(window sendWindow) string {
	at := func(t uint32) string { return time.Unix(int64(t), 0).Format(TimeFormat) }
	usual := usualWindow(p.Auction.RequestDeadline())
	if _, ok := usual.plan(p.Now); ok && window != usual {
		return fmt.Sprintf("It is too late to change the standing request, which stays as it is for this round. A change "+
			"that does not raise the rate by at least 1 GRAM per 1,000,000 lent has to land before the last 15 minutes "+
			"before the close at %v, and one that lowers the loan before the last 15 minutes before %v",
			at(p.Auction.RequestDeadline()), at(p.Auction.ParticipateSince))
	}
	return fmt.Sprintf("Bidding for round %v closes at %v, too close to send", p.Round, at(p.Auction.RequestDeadline()))
}

// unanswered is why the standing request cannot be sent again as an answer. Its loan and max_stake are not the
// configured ones, which may differ by now, so no setting is named.
func (p SeatPass) unanswered(collateral *big.Int, problem string, limit *big.Int) string {
	return fmt.Sprintf("The outbid is not answered. The standing request has a loan of %v GRAM and max_stake %v, and "+
		"an answer would bring its collateral to %v GRAM. "+problem+"; the treasury would refuse the answer. The "+
		"request stays as it is", grams(p.Standing.LoanAmount), grams(p.Standing.MaxStake), grams(collateral),
		grams(limit))
}

// checkSizes makes the checks on what is about to be sent and works out its value.
func (p SeatPass) checkSizes(plan SeatPlan, asItStands bool) SeatPlan {
	in, collateral := plan.In, plan.Bid.Collateral
	plan.Value = SendValue(collateral, p.RequestFee, in.Posted)
	// What the treasury will hold as stake_amount after this send: a replacement only tops up.
	plan.Staked = collateral
	if in.Posted.Cmp(plan.Staked) > 0 {
		plan.Staked = in.Posted
	}
	held := new(big.Int).Add(plan.Staked, p.RequestFee)
	// A request whose loan + collateral is below min_request_stake is refused. Staked, not held: the treasury keeps
	// the request fee out of the collateral it checks.
	if why := CheckRequestStakeFloorFor(true, in.Loan, plan.Staked, p.Floors); why != "" {
		if asItStands {
			why = p.unanswered(plan.Staked, "Together they are below the treasury's min_request_stake of %v "+
				"GRAM", p.Floors.MinRequestStake)
		}
		return plan.held("⚠️ ", why)
	}
	// With the loan size limits: the minimum is on the loan alone, the stake ceiling on loan plus what the
	// treasury will hold, and the signed factor may not be under the network's. The ceiling is checked before
	// the cap so that a bid near it is never told to raise borrow.max_stake.
	if why := p.Limits.CheckMinLoan(in.Loan); why != "" {
		if asItStands {
			why = p.unanswered(plan.Staked, "The loan is below the treasury's minimum of %v GRAM", p.Limits.MinLoan)
		}
		return plan.held("⚠️ ", why)
	}
	if why := p.Limits.CheckFactor(p.MaxFactor); why != "" {
		return plan.held("⚠️ ", why)
	}
	var answerRoom *big.Int
	if p.Answering.Respond {
		answerRoom = new(big.Int).Sub(plan.Terms.FCap, plan.Bid.F)
	}
	if why, _ := p.Limits.CheckCeiling(in.Loan, held, answerRoom); why != "" {
		if asItStands {
			why = p.unanswered(held, "Together they are above the treasury's stake ceiling of %v GRAM", p.Limits.Ceiling)
		}
		return plan.held("⚠️ ", why)
	}
	if !CapFits(in.MaxStake, in.Loan, held) {
		why := capTooLow(in.MaxStake, in.Loan, held)
		if asItStands {
			why = p.unanswered(held, "Loan and collateral are above that max_stake of %v GRAM", in.MaxStake)
		}
		return plan.held("⚠️ ", why)
	}
	if why := balanceTooLow(p.Balance(), plan.Value); why != "" {
		return plan.held("⚠️ ", why)
	}
	plan.Outcome = seatSend
	return plan
}

// capTooLow is why a max_stake below the loan and the collateral held is not sent.
func capTooLow(maxStake, loan, held *big.Int) string {
	return fmt.Sprintf("borrow.max_stake of %v GRAM is below the loan, the collateral "+
		"and the request fee, %v GRAM; the treasury could refuse it. Raise it, or set it to 0 for no cap",
		tlb.FromNanoTON(maxStake).String(), tlb.FromNanoTON(new(big.Int).Add(loan, held)).String())
}

// balanceTooLow is why the wallet cannot send a value, "" when it can. The wallet needs its own fees for sending
// on top. It sends with pay-gas-separately and ignore-errors, so a balance that covers the value but not the fees
// drops the message while the wallet's transaction still confirms.
func balanceTooLow(balance, value *big.Int) string {
	need := new(big.Int).Add(value, walletHeadroom)
	if balance.Cmp(need) >= 0 {
		return ""
	}
	return fmt.Sprintf("Low balance, need at least %v GRAM, but your wallet balance is %v GRAM",
		tlb.FromNanoTON(need).String(), tlb.FromNanoTON(balance).String())
}
