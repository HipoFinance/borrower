package borrower

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/liteclient"
	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/ton"
	"github.com/xssnick/tonutils-go/ton/wallet"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

func Process() (wait time.Duration) {
	defer func() {
		if err := recover(); err != nil {
			wait = 0
			log.Printf("❌ %s", err)
			resetApi()
		}
	}()

	config := loadConfig()

	api, ctx := loadApi(config)

	treasuryAddress := address.MustParseAddr(config.Treasury)

	mainchainInfo := loadMainchainInfo(api, ctx)

	validatorsElectedFor, _, _, _, currentVsetHash, nextRoundSince, _ := loadBlockchainConfig(api, ctx, mainchainInfo)

	participations := loadParticipations(api, ctx, mainchainInfo, treasuryAddress)

	participateSince := getParticipateSince(api, ctx, mainchainInfo, treasuryAddress)

	participationsList := []cell.DictKV{}
	if participations != nil {
		all, err := participations.LoadAll()
		if err != nil {
			panic(fmt.Sprintf("Error in loading participations: %v", err))
		}
		participationsList = all
	}

	for _, kv := range participationsList {
		roundSince := uint32(kv.Key.MustLoadUInt(32))
		participation := LoadParticipation(kv.Value.MustToCell())
		formattedRoundSince := time.Unix(int64(roundSince), 0).Format(TimeFormat)
		log.Printf("ℹ️  Round: %v, state: %v", formattedRoundSince, participation.State)
		roundParticipateTime := participateSince
		if roundSince < participateSince {
			roundParticipateTime = roundSince
		}
		now := uint32(time.Now().Unix())
		vsetChanged := participation.CurrentVsetHash.Cmp(currentVsetHash) != 0
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()

		switch participation.State {
		case ParticipationOpen:
			if now < roundParticipateTime {
				next := time.Until(time.Unix(int64(roundParticipateTime), 0))
				if wait == 0 || wait > next {
					wait = next
				}
			} else {
				err := api.SendExternalMessage(ctx, &tlb.ExternalMessage{
					DstAddr: treasuryAddress,
					Body: cell.BeginCell().
						MustStoreUInt(ParticipateInElection, 32).
						MustStoreUInt(uint64(now), 64).
						MustStoreUInt(uint64(roundSince), 32).
						EndCell(),
				})
				if err != nil {
					log.Printf("⚠️  Failed to send participate_in_election for round %v", formattedRoundSince)
				} else {
					log.Printf("☑️  Sent participate_in_election for round %v", formattedRoundSince)
				}
				next := 30 * time.Second
				if wait == 0 || wait > next {
					wait = next
				}
			}

		case ParticipationDistributing:
			next := 30 * time.Second
			if wait == 0 || wait > next {
				wait = next
			}

		case ParticipationStaked:
			if !vsetChanged {
				next := time.Until(time.Unix(int64(nextRoundSince), 0))
				if wait == 0 || wait > next {
					wait = next
				}
			} else {
				err := api.SendExternalMessage(ctx, &tlb.ExternalMessage{
					DstAddr: treasuryAddress,
					Body: cell.BeginCell().
						MustStoreUInt(VsetChanged, 32).
						MustStoreUInt(uint64(now), 64).
						MustStoreUInt(uint64(roundSince), 32).
						EndCell(),
				})
				if err != nil {
					log.Printf("⚠️  Failed to send validating vset_changed for round %v", formattedRoundSince)
				} else {
					log.Printf("☑️  Sent validating vset_changed for round %v", formattedRoundSince)
				}
				next := 30 * time.Second
				if wait == 0 || wait > next {
					wait = next
				}
			}

		case ParticipationValidating:
			if !vsetChanged {
				next := time.Until(time.Unix(int64(roundSince+validatorsElectedFor), 0))
				if wait == 0 || wait > next {
					wait = next
				}
			} else {
				err := api.SendExternalMessage(ctx, &tlb.ExternalMessage{
					DstAddr: treasuryAddress,
					Body: cell.BeginCell().
						MustStoreUInt(VsetChanged, 32).
						MustStoreUInt(uint64(now), 64).
						MustStoreUInt(uint64(roundSince), 32).
						EndCell(),
				})
				if err != nil {
					log.Printf("⚠️  Failed to send held vset_changed for round %v", formattedRoundSince)
				} else {
					log.Printf("☑️  Sent held vset_changed for round %v", formattedRoundSince)
				}
				next := 30 * time.Second
				if wait == 0 || wait > next {
					wait = next
				}
			}

		case ParticipationHeld:
			if now < participation.StakeHeldUntil {
				next := time.Until(time.Unix(int64(participation.StakeHeldUntil), 0))
				if wait == 0 || wait > next {
					wait = next
				}

			} else {
				err := api.SendExternalMessage(ctx, &tlb.ExternalMessage{
					DstAddr: treasuryAddress,
					Body: cell.BeginCell().
						MustStoreUInt(FinishParticipation, 32).
						MustStoreUInt(uint64(now), 64).
						MustStoreUInt(uint64(roundSince), 32).
						EndCell(),
				})
				if err != nil {
					log.Printf("⚠️  Failed to send finish_participation for round %v", formattedRoundSince)
				} else {
					log.Printf("☑️  Sent finish_participation for round %v", formattedRoundSince)
				}
				next := 30 * time.Second
				if wait == 0 || wait > next {
					wait = next
				}
			}
		}
	}

	t := participateSince + 60
	if uint32(time.Now().Unix()) > t {
		t = nextRoundSince
	}
	next := time.Until(time.Unix(int64(t), 0))
	if wait == 0 || wait > next {
		wait = next
	}

	return
}

// DryRun makes RequestLoan stop before it touches the validator engine or the wallet: it reads the
// chain, works out the request it would send, logs it, and returns. See the -dry-run flag in main.go.
var DryRun bool

// lastRequestError is the error the most recent RequestLoan recovered from, for a dry run to report.
var lastRequestError error

// LastRequestError returns the error the most recent RequestLoan pass failed with, or nil.
func LastRequestError() error { return lastRequestError }

func RequestLoan() (wait time.Duration) {
	lastRequestError = nil
	defer func() {
		if err := recover(); err != nil {
			wait = knownAuction.retry(time.Now(), sent)
			lastRequestError = fmt.Errorf("%v", err)
			log.Printf("   ❌ %s", err)
			resetApi()
		}
	}()

	config := loadConfig()

	api, ctx := loadApi(config)

	engine := NewValidatorEngine(config.ValidatorEngine)

	treasuryAddress := address.MustParseAddr(config.Treasury)

	checkLiteserverIsSync(engine)

	mainchainInfo := loadMainchainInfo(api, ctx)

	validatorsElectedFor, minStake, configMaxStake, maxStakeFactor, _, nextRoundSince, stakeHeldFor :=
		loadBlockchainConfig(api, ctx, mainchainInfo)

	bid := rememberSeat(loadBidState(api, ctx, mainchainInfo, treasuryAddress))
	seat := bid.Mode == ModeSeat
	var limits *SizeLimits
	if bid.MinLoan != nil {
		limits = NewSizeLimits(bid.MinLoan, bid.MaxStakeLimit, configMaxStake, maxStakeFactor)
	}
	participations, stopped, borrowerFee, floors, seatFee := bid.Participations, bid.Stopped, bid.BorrowerFee,
		bid.Floors, bid.SeatFee
	var rewardShare uint16
	if bid.Mode != ModeNone {
		if bid.RewardShare == nil {
			panic("Error, the treasury has no protocol-set reward share (index 26 of get_treasury_state); " +
				"this borrower needs a treasury from 2026-09-21 or later")
		}
		rewardShare = *bid.RewardShare
	}

	forgetOtherRounds(nextRoundSince)

	formattedNextRoundSince := time.Unix(int64(nextRoundSince), 0).Format(TimeFormat)

	wait = time.Until(time.Unix(int64(nextRoundSince+stakeHeldFor+60), 0))

	if !config.Borrow.Active {
		return notSending(0, "↩️", "Borrow config is inactive")
	}
	if bid.NoBid != "" {
		// Often a failed read, so it is tried again as soon as a failed pass is.
		return notSending(knownAuction.retry(time.Now(), sent), "⚠️ ", bid.NoBid)
	}

	adnlAddressBigInt := loadAdnlAddress(config.ValidatorEngine.AdnlAddress)

	w := loadWallet(config.Wallet, api, loadGlobalID(api, ctx, mainchainInfo))

	validatorAddress := w.Address()
	validatorAddress.SetTestnetOnly(treasuryAddress.IsTestnetOnly())
	validatorKey := cell.BeginCell().MustStoreBigUInt(new(big.Int).SetBytes(validatorAddress.Data()), 256).EndCell()

	loanAddress := loadLoanAddress(validatorAddress, treasuryAddress, nextRoundSince, api, ctx, mainchainInfo)

	stake, loan, minPayment, maxStake, maxFactor := loadBorrowConfig(config.Borrow, minStake, maxStakeFactor)
	if !seat && config.Borrow.MinPayment == "" {
		// Optional only against a treasury in seat mode; before it, min_payment is what is bid.
		panic("Error, invalid min payment")
	}
	var seatCfg SeatConfig
	if seat {
		var err error
		if seatCfg, err = LoadSeatConfig(config.Borrow); err != nil {
			panic(fmt.Sprintf("Error in reading borrower.yaml: %v", err))
		}
	}

	answering, err := LoadAnswering(answeringConfig(config.Borrow, seat), minPayment)
	if err != nil {
		panic(fmt.Sprintf("Error in reading borrower.yaml: %v", err))
	}

	// The treasury raises a non-zero max_stake below its stake_cap_floor to the floor and stores it
	// raised. Sending the raised value, and comparing a standing request against it, keeps the request
	// from reading as changed on every check and being replaced, for a request fee each time.
	// With the loan size limits the same holds for the stake ceiling, which replaces the floor. configuredCap
	// is what the operator wrote, kept for comparing a standing request: a cap the treasury stored at the
	// ceiling of its day is still the same request when the ceiling moves.
	configuredCap := maxStake
	if raised, ok := limits.SendCap(maxStake); ok {
		log.Printf("   🧢 borrow.max_stake of %v GRAM is below the treasury's stake ceiling of %v GRAM, which "+
			"the treasury stores it as; sending the ceiling", tlb.FromNanoTON(maxStake).String(),
			tlb.FromNanoTON(raised).String())
		maxStake = raised
	} else if raised, ok := FloorCap(maxStake, floors); ok {
		log.Printf("   🧢 borrow.max_stake of %v GRAM is below the treasury's stake_cap_floor of %v GRAM, which "+
			"the treasury raises it to; sending the floor", tlb.FromNanoTON(maxStake).String(),
			tlb.FromNanoTON(raised).String())
		maxStake = raised
	}

	requestLoanFee, feeSlack := getRequestLoanFee(api, ctx, mainchainInfo, treasuryAddress)

	if stopped {
		return notSending(0, "🔲", "Treasury is stopped")
	}

	participation := loadParticipation(participations, nextRoundSince)
	if participation.State != ParticipationOpen {
		// Includes a round that closed after our last send: decide_loan_requests has moved every
		// request out of `requests`, so its absence says nothing about whether ours landed.
		return notSending(wait, "⏩", fmt.Sprintf("Loan requests are not accepted at the moment for round %v",
			formattedNextRoundSince))
	}

	// Old or new rules, per round. Only a missing getter (exit code 11) means old rules; any other
	// failure retries the pass, and a round that has seen the getter answer never goes back.
	state := stateFor(nextRoundSince, bid.Mode)
	auction, auctionErr := getAuctionClose(api, ctx, mainchainInfo, treasuryAddress, nextRoundSince)
	newRules, failed := resolveRules(auctionErr)
	if failed != nil {
		panic(fmt.Sprintf("Error in getting auction close: %v", failed))
	}
	now := uint32(time.Now().Unix())
	// recheck is how soon to look again: while answering, on the poll schedule, otherwise as asked.
	recheck := func(base time.Duration) time.Duration {
		if seat {
			return seatRecheck(base, time.Now(), nextRoundSince, auction, newRules && answering.Respond, sent)
		}
		if newRules && answering.Respond {
			if p := PollInterval(uint32(time.Now().Unix()), auction.RequestDeadline(), auction.ParticipateSince); p > 0 && p < base {
				return p
			}
		}
		return base
	}
	if seat && newRules {
		knownAuction = auctionTimes{round: nextRoundSince, auction: auction, answering: answering.Respond}
	}
	if newRules && auction.Status == 2 {
		return notSending(wait, "⏩", fmt.Sprintf("The treasury accepts no loan requests for round %v now",
			formattedNextRoundSince))
	}
	if seat && !newRules {
		return notSending(0, "⚠️ ", "The treasury bids by seat fee but has no get_auction_close; this is not a "+
			"treasury the borrower knows")
	}

	// passAnswering is this pass's policy: the configured one, but with answering off until the answers already
	// sent this round are counted. A copy, so that recheck keeps polling on the answer schedule and the retry comes
	// on the next poll, not after the round. A failed recount is retried on the next pass; until one succeeds
	// no answer is sent, and the first send and the standing check still work.
	passAnswering := answering
	recount := func(extract func(*cell.Cell, uint32) (*big.Int, bool)) {
		if !newRules || !answering.Respond {
			return
		}
		if !state.counted {
			if n, ok := recountAnswers(func() ([]*big.Int, error) {
				return loadSentPrices(api, ctx, mainchainInfo, w.Address(), treasuryAddress, nextRoundSince,
					int64(nextRoundSince)-2*int64(validatorsElectedFor), extract)
			}); ok {
				state.answers, state.counted = n, true
				log.Printf("   🔢 Answers counted for round %v: %v", formattedNextRoundSince, state.answers)
			}
		}
		// The standing bid is still never lowered with answering off: considerAnswer keeps max(configured, standing).
		passAnswering.Respond = state.counted
	}

	// What this pass sends besides its loan and cap: the price (min_payment, or in seat mode the seat fee), the
	// value of the message, the answer it is, if it is one, and when it may be signed. staked is the collateral the
	// treasury holds once it lands, of a min_payment request, and plan is the whole of a seat request.
	var (
		price, value, staked, answer *big.Int
		window                       sendWindow
		plan                         SeatPlan
	)

	if seat {
		standing := loadStandingRequest(participation, validatorKey)
		posted := big.NewInt(0)
		if standing != nil {
			posted = standing.StakeAmount
		}
		flat, prop := loadPunishmentParams(api, ctx, mainchainInfo)
		recount(requestLoanV2SeatFee)

		pass := SeatPass{
			In: SeatInputs{Loan: loan, Stake: stake, MaxStake: maxStake, Posted: posted, Slack: feeSlack,
				RMin: bid.MinSeatRate, RPool: bid.PoolFloorRate, BorrowerFee: borrowerFee, Flat: flat, Prop: prop,
				MaxSeatFee: maxSeatFeeOf(config.Borrow), Cfg: seatCfg, Limits: limits != nil,
				Punishment: func(s *big.Int) *big.Int {
					return getMaxPunishment(api, ctx, mainchainInfo, treasuryAddress, s)
				}},
			Standing: standing, RewardShare: rewardShare, ConfiguredCap: configuredCap, Limits: limits, Floors: floors,
			MinStake: minStake, RequestFee: requestLoanFee, MaxFactor: maxFactor, Auction: auction,
			Now:   uint32(time.Now().Unix()),
			Round: formattedNextRoundSince, Participation: participation,
			OurAddress: new(big.Int).SetBytes(validatorAddress.Data()), Answering: passAnswering, State: state,
			Balance: func() *big.Int { return loadBalance(w, mainchainInfo) },
		}
		if pass.lookForLastSend(&sent, nextRoundSince, time.Now(), func() uint64 {
			return treasuryLastLT(api, ctx, mainchainInfo, treasuryAddress)
		}, func() walletView {
			return loadWalletView(api, ctx, mainchainInfo, w.WalletAddress())
		}) {
			log.Printf("   ✔️  The request sent for round %v is standing", formattedNextRoundSince)
		}
		plan = PlanSeatPass(pass)
		if plan.KeptRate != "" && plan.KeptRate != state.keptRate {
			log.Printf("   🔒 %v", plan.KeptRate)
			state.keptRate = plan.KeptRate
		}
		for _, note := range plan.Notes {
			log.Printf("   %v", note)
		}

		switch plan.Outcome {
		case seatStands:
			log.Printf("   ⏩ Already participated in round %v", formattedNextRoundSince)
			if pass.Unshown.InFlight || pass.Unshown.OldView {
				return recheck(standingCheck)
			}
			sent = sendRecord{}
			return recheck(wait)
		case seatWaits:
			next := recheck(standingCheck)
			log.Printf("   🕐 Round %v does not show the request sent at %v yet; looking again in %v",
				formattedNextRoundSince, sent.at.Format(TimeFormat), next)
			return next
		case seatStopped:
			return notSending(wait, "❌", refusedSends(formattedNextRoundSince, seatFee))
		case seatHeld:
			if plan.ForTheRound {
				return notSending(recheck(wait), plan.Icon, plan.Why)
			}
			return notSending(recheck(0), plan.Icon, plan.Why)
		}

		loan, maxStake, price, answer = plan.In.Loan, plan.In.MaxStake, plan.Bid.F, plan.Answer
		value, window = plan.Value, plan.Window
		if pass.Unshown.Exists {
			logSendingAgain(formattedNextRoundSince, seatFee)
		} else if standing != nil {
			log.Printf("   ✏️  Updating last request to seat fee: %v GRAM, reward_share: %v, loan: %v, max_stake: %v",
				tlb.FromNanoTON(price).String(), rewardShare, loan, maxStake)
		}
	} else {
		// The operator's consent to the seat fee: above borrow.max_seat_fee (0 unless set) nothing is sent, so
		// a fee raised by the treasury's governor is never paid without the operator having agreed to it.
		if why := SeatFeeRefusal(seatFee, maxSeatFeeOf(config.Borrow)); why != "" {
			return notSending(0, "⛔", why)
		}

		collateral, _ := SizeRequest(loan, minPayment, stake, seatFee, borrowerFee, func(s *big.Int) *big.Int {
			return getMaxPunishment(api, ctx, mainchainInfo, treasuryAddress, s)
		})
		if !CoversMinStake(collateral, loan, minStake) {
			return notSending(0, "⚠️ ", fmt.Sprintf("A loan of %v GRAM with %v GRAM of collateral is under the "+
				"network's min_stake of %v GRAM plus 1; the treasury would refuse it. Raise borrow.loan or borrow.stake",
				tlb.FromNanoTON(loan).String(), tlb.FromNanoTON(collateral).String(), tlb.FromNanoTON(minStake).String()))
		}

		// The treasury refuses a bid below its min_efficiency and bounces the collateral. Sending it anyway
		// would only be refused again on every retry, and the validator would sit the round out without
		// saying why.
		if why := CheckEfficiencyFloor(minPayment, loan, floors); why != "" {
			return notSending(0, "⚠️ ", why)
		}

		standing := loadStandingRequest(participation, validatorKey)

		// Answering: under new rules with respond on, a standing request that another request outranks is
		// replaced by one above the best request the ceiling can beat. Otherwise minPayment is untouched.
		recount(requestLoanMinPayment)
		if newRules && answering.Respond && standing != nil {
			// Our last send is in the view, outranked or not: it is not a refused request to send again.
			if sent.settle(nextRoundSince, standing, loan, rewardShare, maxStake) {
				log.Printf("   ✔️  The request sent for round %v is standing", formattedNextRoundSince)
				sent = sendRecord{}
			}
			var target *big.Int
			target, answer = considerAnswer(participation, new(big.Int).SetBytes(validatorAddress.Data()),
				standing, passAnswering, state, loan, minPayment, formattedNextRoundSince)
			if target.Cmp(minPayment) != 0 {
				// What is sent differs from the configured bid, so the collateral is sized for what is sent.
				minPayment = target
				collateral, _ = SizeRequest(loan, minPayment, stake, seatFee, borrowerFee, func(s *big.Int) *big.Int {
					return getMaxPunishment(api, ctx, mainchainInfo, treasuryAddress, s)
				})
			}
		}
		price = minPayment
		// A standing request is kept only while it is the bid this config makes AND its collateral still
		// covers what the treasury checks: a higher punishment or more own stake needs a top-up.
		if standing != nil && standing.Unchanged(loan, minPayment, rewardShare, maxStake) &&
			standing.StakeAmount.Cmp(collateral) >= 0 {
			if sent.round == nextRoundSince {
				log.Printf("   ✔️  The request sent for round %v is standing", formattedNextRoundSince)
				sent = sendRecord{}
			}
			log.Printf("   ⏩ Already participated in round %v", formattedNextRoundSince)
			return recheck(wait)
		}
		if sent.round == nextRoundSince {
			// Our last send has not produced the bid it carried. Before calling it refused, make sure this
			// view of the chain is later than the send: a lagging liteserver shows the round as it was
			// before our message arrived, and re-sending on that would post a whole second collateral.
			if sent.viewPrecedesSend(time.Now(), treasuryLastLT(api, ctx, mainchainInfo, treasuryAddress)) {
				log.Printf("   🕐 Round %v does not show the request sent at %v yet; looking again in %v",
					formattedNextRoundSince, sent.at.Format(TimeFormat), standingCheck)
				return recheck(standingCheck)
			}
			if sent.exhausted() {
				return notSending(wait, "❌", refusedSends(formattedNextRoundSince, seatFee))
			}
			logSendingAgain(formattedNextRoundSince, seatFee)
		} else if standing != nil {
			log.Printf("   ✏️  Updating last request to min_payment: %v, reward_share: %v, loan: %v, max_stake: %v",
				minPayment, rewardShare, loan, maxStake)
		}

		// The close is min(E, D), or D while the round has no request.
		window = usualWindow(auction.RequestDeadline())
		if newRules {
			// Nothing is sent in the last 60 s before the deadline.
			if _, ok := window.plan(now); !ok {
				return notSending(recheck(wait), "⏩", fmt.Sprintf("Bidding for round %v closes at %v, too close to send",
					formattedNextRoundSince, time.Unix(int64(auction.RequestDeadline()), 0).Format(TimeFormat)))
			}
		}
		participateSince := getParticipateSince(api, ctx, mainchainInfo, treasuryAddress)
		if left := time.Until(time.Unix(int64(participateSince), 0)); !newRules && left < sendMargin {
			// request_loan refuses from participate_since on, even while the round is still open, and the
			// refusal would look like a successful send from here. A send takes up to a couple of minutes
			// between the engine, the wallet and delivery, and the host clock may be behind, so bidding stops
			// short of the close.
			return notSending(wait, "⏩", fmt.Sprintf("Bidding for round %v closes at %v, too close to send",
				formattedNextRoundSince, time.Unix(int64(participateSince), 0).Format(TimeFormat)))
		}
		posted := big.NewInt(0)
		if standing != nil {
			posted = standing.StakeAmount
		}
		value = SendValue(collateral, requestLoanFee, posted)

		// What the treasury will hold as stake_amount after this send: a replacement only tops up.
		staked = collateral
		if posted.Cmp(staked) > 0 {
			staked = posted
		}
		held := new(big.Int).Add(staked, requestLoanFee)
		// And one whose loan + collateral is below min_request_stake, the same way. staked, not held: the
		// treasury keeps the request fee out of the collateral it checks.
		if why := CheckRequestStakeFloor(loan, staked, floors); why != "" {
			return notSending(0, "⚠️ ", why)
		}
		if !CapFits(maxStake, loan, held) {
			return notSending(0, "⚠️ ", capTooLow(maxStake, loan, held))
		}
		if why := balanceTooLow(loadBalance(w, mainchainInfo), value); why != "" {
			return notSending(0, "⚠️ ", why)
		}
	}

	if DryRun && seat {
		log.Printf("   🧪 Dry run: would request a loan of %v GRAM at seat fee %v GRAM, sending %v GRAM, "+
			"for validation round %v", tlb.FromNanoTON(loan).String(), tlb.FromNanoTON(price).String(),
			tlb.FromNanoTON(value).String(), formattedNextRoundSince)
		for _, line := range describeSeatBid(plan.In, plan.Terms, plan.Bid) {
			log.Printf("   🧪 %v", line)
		}
		log.Printf("   🧪 %v", describeCap(maxStake))
		log.Printf("   🧪 Stopping before the validator engine is configured or the wallet sends anything")
		return
	}
	if DryRun {
		log.Printf("   🧪 Dry run: would request a loan of %v GRAM at min_payment %v, sending %v GRAM, "+
			"for validation round %v", tlb.FromNanoTON(loan).String(), tlb.FromNanoTON(minPayment).String(),
			tlb.FromNanoTON(value).String(), formattedNextRoundSince)
		log.Printf("   🧪 Bid: %v", BidRate(minPayment, loan))
		log.Printf("   🧪 %v", describeCap(maxStake))
		if seatFee.Sign() > 0 {
			log.Printf("   🧪 Seat fee: %v GRAM, stated in the request and counted in the collateral",
				tlb.FromNanoTON(seatFee).String())
		}
		log.Printf("   🧪 Stopping before the validator engine is configured or the wallet sends anything")
		return
	}

	log.Printf("   🛠  Configuring validator engine for round %v", formattedNextRoundSince)

	keyHash, publicKey :=
		createValidationKey(engine, nextRoundSince, validatorsElectedFor, config.ValidatorEngine.AdnlAddress)

	log.Printf("   💎 Requesting a loan of %v GRAM, sending %v GRAM, for validation round %v",
		tlb.FromNanoTON(loan).String(), tlb.FromNanoTON(value), formattedNextRoundSince)
	// From the accrual-pricing treasury release on, min_payment is scaled to everything the treasury
	// lends the loan, leftover included, so the rate is what this bid promises -- see "Pricing a bid"
	// in the README.
	if seat {
		for _, line := range describeSeatBid(plan.In, plan.Terms, plan.Bid) {
			log.Printf("   🏷  %v", line)
		}
	} else {
		log.Printf("   🏷  Bid: %v", BidRate(minPayment, loan))
	}
	log.Printf("   🧢 %v", describeCap(maxStake))
	if seatFee.Sign() > 0 {
		log.Printf("   💺 Seat fee: %v GRAM, stated in the request and counted in the collateral",
			tlb.FromNanoTON(seatFee).String())
	}

	confirmation := buildStakeConfirmation(nextRoundSince, maxFactor, loanAddress, adnlAddressBigInt)

	signature := engine.Sign(keyHash, confirmation)

	newStakeMsg := buildNewStakeMsg(publicKey, nextRoundSince, maxFactor, adnlAddressBigInt, signature)

	var payload *cell.Cell
	if seat {
		payload = RequestBodyV2(uint64(time.Now().Unix()), nextRoundSince, loan, price, maxStake, newStakeMsg)
	} else {
		payload = RequestBody(uint64(time.Now().Unix()), nextRoundSince, loan, minPayment, maxStake, seatFee,
			newStakeMsg)
	}

	message := BuildRequestMessage(treasuryAddress, value, payload)

	// recordSend notes the send in `sent`, and counts an answer. Under new rules it runs before the
	// external message goes on the wire, so a wait that fails or times out cannot let a lagging view send
	// the same answer again, or let max_responses be exceeded. A re-send of the same answer is not a
	// further one.
	recordSend := func(validUntil, seqno uint32) {
		if answer != nil {
			state.recordAnswer(answer)
			log.Printf("   📣 Answer %v of at most %v sent for round %v", state.answers, answering.MaxResponses,
				formattedNextRoundSince)
		}
		// Sent is not standing: the treasury may still refuse it. Look again shortly, while there is time
		// to send again before bidding closes.
		if seat {
			sent.recordSeat(nextRoundSince, plan, validUntil, seqno, time.Now())
		} else {
			sent.record(nextRoundSince, price, staked, time.Now())
		}
	}

	var tx *tlb.Transaction
	if newRules {
		tx = sendExpiringRequestLoan(api, w, message, window, seat, recordSend)
		if tx == nil {
			return notSending(recheck(wait), "⏩", fmt.Sprintf("Bidding for round %v closed while the request was "+
				"prepared; not sending", formattedNextRoundSince))
		}
	} else {
		tx = sendRequestLoan(w, message)
		recordSend(0, 0)
	}
	sent.lt = tx.LT
	log.Printf("   ✅ Sent a loan request for round %v; checking that it stands in %v", formattedNextRoundSince,
		standingCheck)

	return recheck(standingCheck)
}

// auctionTimes are the times of a round's seat auction as last read.
type auctionTimes struct {
	round     uint32
	auction   AuctionClose
	answering bool
}

// knownAuction is kept between passes, because a pass can fail before it has read any time, and must still be
// tried again early enough for the last moments a request can be sent.
var knownAuction auctionTimes

// forgetOtherRounds drops the known times unless they are this round's.
func forgetOtherRounds(round uint32) {
	if knownAuction.round != round {
		knownAuction = auctionTimes{}
	}
}

// retry is how soon to try again after a pass that failed. The times are those of the round the pass is about:
// until its participate_since no other round is bid on. From then on, and with nothing known, it is a minute.
func (k auctionTimes) retry(now time.Time, last sendRecord) time.Duration {
	if now.Unix() >= int64(k.auction.ParticipateSince) {
		return time.Minute
	}
	return seatRecheck(0, now, k.round, k.auction, k.answering, last)
}

// seatRecheck is how soon to look again in a seat auction: base (0 for a minute), or sooner on the answer
// schedule while answering, and sooner to see whether a send that has not shown expired.
func seatRecheck(base time.Duration, now time.Time, round uint32, auction AuctionClose, answering bool,
	last sendRecord) time.Duration {
	if base == 0 {
		base = time.Minute
	}
	unix := uint32(now.Unix())
	if answering {
		if p := SeatPollInterval(unix, auction.RequestDeadline(), auction.ParticipateSince); p > 0 {
			base = min(base, p)
		}
	}
	if last.round == round {
		if p := last.nextLook(unix); p > 0 {
			base = min(base, p)
		}
	}
	return base
}

// refusedSends is why a round that has had all its sends gets no more.
func refusedSends(formattedRound string, seatFee *big.Int) string {
	return fmt.Sprintf("The treasury has not taken any of the %v requests sent "+
		"for round %v; not sending again this round. Check the wallet's and the treasury's "+
		"transactions%v", sent.attempts, formattedRound, seatFeeNote(seatFee))
}

func logSendingAgain(formattedRound string, seatFee *big.Int) {
	log.Printf("   ❌ The request sent for round %v is not standing: the treasury refused it or it never "+
		"left the wallet%v. Sending again (%v of %v)", formattedRound, seatFeeNote(seatFee),
		sent.attempts+1, maxSends)
}

// standingCheck is how soon after a send the round's requests are read to confirm the request landed.
const standingCheck = 2 * time.Minute

// sendMargin is how long before participate_since this borrower stops sending.
const sendMargin = 3 * time.Minute

// maxSends is how many requests one round may be sent before the borrower stops and says so. A
// refusal that repeats -- a round over max_validators that evicts ours at once, say, which keeps the
// whole fee -- must not be paid for every two minutes until bidding closes.
const maxSends = 3

// sendRecord is the last send for a round, until a later pass finds it standing. In memory only: a
// restart forgets it, and the next pass treats the round afresh.
type sendRecord struct {
	round    uint32
	attempts int
	at       time.Time
	// minPayment is the price the last send carried: its min_payment, or in seat mode its seat fee.
	minPayment *big.Int
	// collateral is the stake amount the treasury holds for our request once that send lands.
	collateral *big.Int
	// loan and maxStake are the loan and the cap that send carried. The configured ones may differ: an answer keeps
	// those of the standing request while a change waits.
	loan, maxStake *big.Int
	// validUntil and seqno are what its wallet message was signed with, 0 when that is not known.
	validUntil, seqno uint32
	// poolFloor is the pool floor (min_payment) the treasury stores for a seat mode send, nil in old mode. A
	// view that still shows a higher stored floor has not seen a resend made because the floor fell.
	poolFloor *big.Int
	// newTerms is true for a seat mode send whose loan or seat fee is not that of the request it replaced, or that
	// replaced none, unless it repeats our last send.
	newTerms bool
	// lt is the wallet transaction that sent it. The treasury processes the message after it, so a
	// view in which the treasury's last transaction is no later than this has not seen it yet.
	lt uint64
}

var sent sendRecord

// viewPrecedesSend reports whether a view of the chain may predate the send, so that the request's
// absence from it proves nothing: too soon after the send, or the treasury's last transaction in the
// view is no later than the wallet transaction that sent it.
func (s sendRecord) viewPrecedesSend(now time.Time, treasuryLT uint64) bool {
	return now.Sub(s.at) < standingCheck || treasuryLT <= s.lt
}

// record notes a send, made or about to be made, before its transaction is known (lt 0): a view
// guard then holds even if the wait for the transaction fails.
func (s *sendRecord) record(round uint32, minPayment, collateral *big.Int, at time.Time) {
	if s.round != round {
		*s = sendRecord{round: round}
	}
	s.attempts++
	s.minPayment = new(big.Int).Set(minPayment)
	s.collateral = new(big.Int).Set(collateral)
	s.at = at
	s.lt = 0
}

// recordSeat is record for a seat request, with what it carried and what its wallet message was signed with.
func (s *sendRecord) recordSeat(round uint32, plan SeatPlan, validUntil, seqno uint32, at time.Time) {
	// Asked before record overwrites the last send. A repeat of one that has not shown carries no new terms: the
	// first copy may land without it, and only the pool floor tells the two apart.
	repeat := s.round == round && s.carried(plan.In.Loan, plan.Bid.F)
	s.record(round, plan.Bid.F, plan.Staked, at)
	s.loan, s.maxStake, s.poolFloor = plan.In.Loan, plan.In.MaxStake, plan.Terms.Pool
	s.newTerms = !repeat && (plan.Replaces == nil || plan.Replaces.LoanAmount.Cmp(plan.In.Loan) != 0 ||
		plan.Replaces.SeatFee.Cmp(plan.Bid.F) != 0)
	s.validUntil, s.seqno = validUntil, seqno
}

// settle reports whether the view shows our last send standing: a request of ours at no lower
// price than that send, or at the same price with at least its collateral, for the loan and the other
// terms we send. It is standing even when another request outranks it, and then it is not a refused
// send to be sent again. A view that still shows the old collateral at the same price has not seen a
// top-up yet, and settles nothing.
func (s sendRecord) settle(round uint32, standing *Request, loan *big.Int, rewardShare uint16,
	maxStake *big.Int) bool {
	if s.round != round || s.minPayment == nil || s.collateral == nil || standing == nil ||
		!standing.Unchanged(loan, standing.MinPayment, rewardShare, maxStake) {
		return false
	}
	switch standing.MinPayment.Cmp(s.minPayment) {
	case 1:
		return true
	case 0:
		return standing.StakeAmount.Cmp(s.collateral) >= 0
	}
	return false
}

// landed reports whether the view shows our last send in the seat fee auction: a request of ours with the loan
// and the cap that send carried, never the configured ones, at its seat fee with at least its collateral. With the
// loan size limits the cap is compared as CapStands does, because the treasury may store a raised one. Without
// them it must be the same: a cap that was lowered is a change that has to be seen. A request at a higher seat fee
// for the same loan counts too: the treasury does not take a lower rate after it, so there is nothing to wait
// for.
func (s sendRecord) landed(round uint32, standing *Request, rewardShare uint16, limits bool) bool {
	if standing == nil || s.loan == nil || s.maxStake == nil {
		return false
	}
	unchanged := standing.UnchangedSeat(s.loan, standing.SeatFee, rewardShare, s.maxStake)
	if limits {
		unchanged = standing.UnchangedSeatLimits(s.loan, standing.SeatFee, rewardShare, s.maxStake)
	}
	return s.settleSeatWith(round, standing, unchanged)
}

// carried reports whether our last send had this loan and seat fee.
func (s sendRecord) carried(loan, seatFee *big.Int) bool {
	return s.loan != nil && s.minPayment != nil && s.loan.Cmp(loan) == 0 && s.minPayment.Cmp(seatFee) == 0
}

// expiry is the valid_until of our last send. When it is not known it is the latest one a message sent then
// could have.
func (s sendRecord) expiry() uint32 {
	if s.validUntil != 0 {
		return s.validUntil
	}
	return uint32(s.at.Add(messageTTL).Unix())
}

// walletView is what the block of a pass says about our wallet: the block's own time, 0 when it could not be
// read, and the wallet's seqno, when seqnoRead.
type walletView struct {
	blockTime uint32
	seqno     uint32
	seqnoRead bool
}

// neverAccepted reports whether a block shows that the wallet never took our last send, and can no longer take
// it: the block's own time is past the message's expiry, with room for the wallet's shard to lag the masterchain,
// and the wallet's seqno in it is still the one the message was signed with.
func (s sendRecord) neverAccepted(v walletView) bool {
	return s.validUntil != 0 && v.seqnoRead && v.seqno <= s.seqno &&
		v.blockTime >= s.validUntil+uint32(blockPastExpiry/time.Second)
}

// nextLook is how soon a pass must look for our last send: 8 s after its expiry, then every few seconds until it
// is given up, because the block of a pass may still be too old to tell. A send is given up on the block's time,
// which is behind our clock, so the looks go on for blockLag more. 0 when it needs no look of its own.
func (s sendRecord) nextLook(now uint32) time.Duration {
	expiry := s.expiry()
	if look := expiry + uint32(unshownPoll/time.Second); now < look {
		return time.Duration(look-now) * time.Second
	}
	if end := expiry + uint32((unshownGrace+blockLag)/time.Second); now < end {
		return min(time.Duration(end-now)*time.Second, unshownRepeat)
	}
	return 0
}

// unshownSend is what is known about a send of this round that the view does not show.
type unshownSend struct {
	Exists bool
	// InFlight is true while it may still land.
	InFlight bool
	// TooSoon is true while its absence proves nothing, so that not even the same request is sent again.
	TooSoon bool
	// OldView is true when the view is older than the wallet transaction that sent it.
	OldView bool
}

// unshown says what is known at now about our last send, which the view does not show. wallet reads the chain,
// so it is asked only once the send has expired by our own clock.
func (s sendRecord) unshown(now time.Time, treasuryLT uint64, wallet func() walletView) unshownSend {
	u := unshownSend{Exists: true, InFlight: true, TooSoon: s.viewPrecedesSend(now, treasuryLT),
		OldView: treasuryLT <= s.lt}
	unix, expiry := uint32(now.Unix()), s.expiry()
	if unix < expiry+uint32(blockPastExpiry/time.Second) {
		return u
	}
	givenUp := expiry + uint32(unshownGrace/time.Second)
	if v := wallet(); v.blockTime != 0 {
		// The time of the block, not ours: a view that lags may not show a request that did land.
		u.InFlight = v.blockTime < givenUp && !s.neverAccepted(v)
	} else {
		u.InFlight = unix < givenUp || now.Sub(s.at) < standingCheck
	}
	return u
}

// loadWalletView reads a walletView. A failed read proves nothing, so the send is then waited for until its
// time is up.
func loadWalletView(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	walletAddress *address.Address) (v walletView) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	header, err := api.GetBlockHeader(ctx, mainchainInfo)
	if err != nil {
		log.Printf("   ⚠️  Could not read the block's time (%v); waiting for the last request to expire", err)
		return v
	}
	v.blockTime = header.GenUtime
	res, err := api.RunGetMethod(ctx, mainchainInfo, walletAddress, "seqno")
	var exit ton.ContractExecError
	switch {
	case errors.As(err, &exit) && exit.Code == ton.ErrCodeContractNotInitialized:
		// A wallet that has never sent anything is at seqno 0.
		v.seqnoRead = true
	case err != nil:
		log.Printf("   ⚠️  Could not read the wallet's seqno (%v); waiting for the last request to expire", err)
	default:
		n, err := res.Int(0)
		if err != nil || !n.IsUint64() {
			log.Printf("   ⚠️  Could not read the wallet's seqno (%v); waiting for the last request to expire", err)
			return v
		}
		v.seqno, v.seqnoRead = uint32(n.Uint64()), true
	}
	return v
}

func (s sendRecord) settleSeatWith(round uint32, standing *Request, unchanged bool) bool {
	if s.round != round || s.minPayment == nil || s.collateral == nil || !unchanged {
		return false
	}
	// A resend made because the floor fell carries the same fee and no more collateral, so the old request
	// would pass the checks below. Its higher stored floor shows the view has not seen the resend yet. A send with
	// a new loan or seat fee shows by those, and may have landed after the floor rose.
	if s.poolFloor != nil && !s.newTerms && standing.MinPayment.Cmp(s.poolFloor) > 0 {
		return false
	}
	switch standing.SeatFee.Cmp(s.minPayment) {
	case 1:
		return true
	case 0:
		return standing.StakeAmount.Cmp(s.collateral) >= 0
	}
	return false
}

// exhausted reports whether the round has had all the sends it may have.
func (s sendRecord) exhausted() bool {
	return s.attempts >= maxSends
}

// treasuryLastLT is the logical time of the treasury's last transaction in this view of the chain.
func treasuryLastLT(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	treasuryAddress *address.Address) uint64 {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	account, err := api.GetAccount(ctx, mainchainInfo, treasuryAddress)
	if err != nil {
		panic(fmt.Sprintf("Error in getting treasury account: %v", err))
	}
	return account.LastTxLT
}

// describeCap says what the request carries for max_stake.
func describeCap(sendCap *big.Int) string {
	switch {
	case sendCap.Sign() == 0:
		return "max_stake: 0 (no cap: the treasury may lend this loan any share of its leftover)"
	default:
		return fmt.Sprintf("max_stake: %v GRAM (loan + accrue + collateral, own stake included)",
			tlb.FromNanoTON(sendCap).String())
	}
}

// walletHeadroom is what the wallet must hold beyond the value it attaches, for its own fees.
var walletHeadroom = big.NewInt(1000000000) // 1 GRAM

// ErrWouldNotSend is what a dry run reports when a real pass would have sent nothing.
var ErrWouldNotSend = errors.New("a real run would not send a request")

// notSending logs why this pass sends nothing, and in a dry run records it, so that -dry-run exits
// non-zero for a configuration that would never bid.
func notSending(wait time.Duration, icon, why string) time.Duration {
	log.Printf("   %v %v", icon, why)
	if DryRun {
		lastRequestError = fmt.Errorf("%w: %v", ErrWouldNotSend, why)
	}
	return wait
}

// loadStandingRequest is this borrower's request in the round, or nil when there is none. A
// dictionary that fails to parse is an error, not an absent request: read as absent, it would send a
// full second collateral.
func loadStandingRequest(participation *Participation, validatorKey *cell.Cell) *Request {
	if participation.Requests == nil {
		return nil
	}
	s, err := participation.Requests.LoadValue(validatorKey)
	if errors.Is(err, cell.ErrNoSuchKeyInDict) {
		return nil
	}
	if err != nil {
		panic(fmt.Sprintf("Error in reading the round's requests: %v", err))
	}
	r := LoadRequest(s.MustToCell())
	return &r
}

func loadConfig() *Config {
	config, err := ReadConfig()
	if err != nil {
		panic(fmt.Sprintf("Error in reading borrower.yaml: %v", err))
	}
	return config
}

// One connection pool for the life of the process. Every pool connects to each liteserver in the
// global config and starts its own ping and listener goroutines, which keep it alive until Stop; this
// used to build a fresh pool on every pass, about twice a minute, and never stop any of them. The pool
// is dropped only after a failed pass, so that the next pass connects afresh -- which is all that
// building a new one each time was buying.
var (
	apiMu     sync.Mutex
	apiPool   *liteclient.ConnectionPool
	apiClient ton.APIClientWrapped
	apiSource string
)

func loadApi(config *Config) (ton.APIClientWrapped, context.Context) {
	apiMu.Lock()
	defer apiMu.Unlock()
	if apiPool == nil || apiSource != config.GlobalConfig {
		if apiPool != nil {
			apiPool.Stop()
		}
		apiPool, apiClient = nil, nil
		pool := liteclient.NewConnectionPool()
		if err := pool.AddConnectionsFromConfigFile(config.GlobalConfig); err != nil {
			pool.Stop()
			panic(fmt.Sprintf("Error in loading global config: %v", err))
		}
		apiPool, apiClient, apiSource = pool, ton.NewAPIClient(pool).WithRetry(10), config.GlobalConfig
	}
	return apiClient, apiPool.StickyContext(context.Background())
}

// resetApi stops the shared pool, so the next pass connects afresh.
func resetApi() {
	apiMu.Lock()
	defer apiMu.Unlock()
	if apiPool != nil {
		apiPool.Stop()
	}
	apiPool, apiClient = nil, nil
}

func checkLiteserverIsSync(engine *Engine) {
	isSync := engine.IsSync()
	if !isSync {
		panic("Error, liteserver is out of sync")
	}
}

func loadMainchainInfo(api ton.APIClientWrapped, ctx context.Context) *ton.BlockIDExt {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	mainchainInfo, err := api.CurrentMasterchainInfo(ctx)
	if err != nil {
		panic(fmt.Sprintf("Error in getting current masterchain info: %v", err))
	}
	return mainchainInfo
}

func loadBlockchainConfig(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt) (
	uint32, *big.Int, *big.Int, uint32, *big.Int, uint32, uint32) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	blockchainConfig, err :=
		api.GetBlockchainConfig(ctx, mainchainInfo, ConfigElection, ConfigCurrentValidators, ConfigStake)
	if err != nil {
		panic(fmt.Sprintf("Error in getting blockchain config: %v", err))
	}

	validatorsElectedFor, _, _, stakeHeldFor := GetElectionConfig(blockchainConfig.Get(ConfigElection))
	stakeConfig := blockchainConfig.Get(ConfigStake)
	minStake := GetMinStake(stakeConfig)
	configMaxStake := GetMaxStake(stakeConfig)
	maxStakeFactor := GetMaxStakeFactor(stakeConfig)
	currentValidators := blockchainConfig.Get(ConfigCurrentValidators)
	currentVsetHash := new(big.Int).SetBytes(currentValidators.Hash())
	_, nextRoundSince := GetVsetTimes(currentValidators)

	return validatorsElectedFor, minStake, configMaxStake, maxStakeFactor, currentVsetHash, nextRoundSince, stakeHeldFor
}

// runTreasuryState runs get_treasury_state on an active treasury.
func runTreasuryState(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	treasuryAddress *address.Address) *ton.ExecutionResult {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	treasuryAccount, err := api.GetAccount(ctx, mainchainInfo, treasuryAddress)
	if err != nil {
		panic(fmt.Sprintf("Error in getting treasury account: %v", err))
	}

	if !treasuryAccount.IsActive {
		panic("Error, treasury account is not active")
	}

	treasuryState, err := api.RunGetMethod(ctx, mainchainInfo, treasuryAddress, "get_treasury_state")
	if err != nil {
		panic(fmt.Sprintf("Error in getting treasury state: %v", err))
	}
	return treasuryState
}

// loadParticipations is all that Process reads of get_treasury_state: the list of rounds, index 7. The
// round messages need nothing else, so nothing in any other value can stop them. A strict read of a new
// index added here once stopped them for every round (September 2026); see TestProcessReadsOnlyIndex7.
func loadParticipations(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	treasuryAddress *address.Address) *cell.Dictionary {
	participations, err := participationsOf(runTreasuryState(api, ctx, mainchainInfo, treasuryAddress))
	if err != nil {
		panic(fmt.Sprintf("Error in loading participations dictionary: %v", err))
	}
	return participations
}

// participationsOf reads index 7 of get_treasury_state, nil when there are no rounds. A value at index 7
// that is not a cell or nil shows up as tonutils-go's "incorrect result type": check the tuple against
// contract/contracts/treasury.fc's get_treasury_state before assuming the node is at fault.
func participationsOf(state *ton.ExecutionResult) (participations *cell.Dictionary, err error) {
	if !state.MustIsNil(7) {
		participations, err = state.MustCell(7).MustBeginParse().ToDict(32)
	}
	return
}

// BidState is what a bidding pass reads of get_treasury_state, with the mode it implies.
type BidState struct {
	Mode           Mode
	Participations *cell.Dictionary
	Stopped        bool
	BorrowerFee    uint16
	// RewardShare is nil on a treasury without index 26, which RequestLoan refuses to bid on.
	RewardShare *uint16
	Floors      *AuctionFloors
	// Limits is true from 39 values on (the loan size limits), and MinLoan is then index 29 and MaxStakeLimit
	// index 30, both in nanoGRAM, nil when they could not be read. MaxStakeLimit is 0 for no stored maximum.
	// Floors is nil then: indices 29 and 30 do not mean the floors any more.
	Limits                 bool
	MinLoan, MaxStakeLimit *big.Int
	// SeatFee is the flat seat fee of a min_payment mode treasury, 0 in seat mode.
	SeatFee *big.Int
	// MinSeatRate and PoolFloorRate are indices 33 and 34, set in seat mode only.
	MinSeatRate, PoolFloorRate *big.Int
	// NoBid is why nothing is bid this pass, "" when something may be.
	NoBid string
}

// intAt reads an integer at an index without panicking.
func intAt(state *ton.ExecutionResult, i uint) (*big.Int, error) {
	if int(i) >= len(state.AsTuple()) {
		return nil, fmt.Errorf("index %d is missing", i)
	}
	return state.Int(i)
}

// ReadBidState reads what bidding needs from get_treasury_state. The tuple has been append-only since the
// 2026-09-07 release (it no longer mirrors storage order). Its 39 values are (a treasury before the seat
// fee release has 31, one before the seat fee auction 33, one before the loan size limits 35):
//
//	 0 total_coins             8 rounds_imbalance    16 halter             24 mid_rate
//	 1 total_tokens            9 stopped?            17 governor           25 mid_round
//	 2 total_staking          10 instant_mint?       18 proposed_governor  26 reward_share
//	 3 total_unstaking        11 loan_codes          19 governance_fee     27 total_request_fees
//	 4 total_borrowers_stake  12 previous_rate       20 borrower_fee       28 min_efficiency
//	 5 deficit                13 current_rate        21 collection_codes   29 min_request_stake
//	 6 parent                 14 window_duration     22 bill_codes         30 stake_cap_floor
//	 7 participations         15 last_settled_round  23 old_parents
//	31 seat_fee            32 seat_fee_recipient   33 min_seat_rate    34 pool_floor_rate
//	35 last_measured_rate  36 previous_measured_rate  37 margin  38 assumed_fine
//
// From 39 values on, 29 is the minimum loan and 30 the stored maximum stake (0 for none, and 0 on the
// treasury before the stored maximum, which reads the same), both in whole GRAM. Index 34 is the pool floor
// rate in nanoGRAM per GRAM lent, and a request's min_payment is ceil(index 34 x loan / 10^9) in every seat
// mode treasury. What sets it differs: a governor order until the treasury's recovery release, and from it
// the pool's take of the higher of indices 35 and 36, ceil(max(35, 36) x (65535 - reward_share) / 65535),
// which moves when a round settles (at most 25% up or 10% down) while bids are open. A standing request
// keeps the min_payment it was placed with.
//
// In min_payment mode (31 to 34 values) this reads 7, 9, 20, 26 and 28-31 exactly as v2.5.0 did. In seat
// mode (35 or more) it also reads 33 and 34, with a type and range check on each, and refuses while 28
// or 31 is non-zero: such a treasury still means an efficiency floor or a flat fee, and is never sent
// the new message. In limits mode (39 or more) it reads 29 and 30 as the limits and never as the floors.
// Fewer than 31 values is a treasury this version does not know.
func ReadBidState(state *ton.ExecutionResult) BidState {
	n := len(state.AsTuple())
	b := BidState{Mode: ModeOf(n), SeatFee: new(big.Int)}
	if b.Mode == ModeNone {
		b.NoBid = fmt.Sprintf("The treasury's get_treasury_state has %d values, fewer than the 31 this version "+
			"of the borrower knows. Check borrow's treasury address, or update the borrower", n)
		return b
	}

	if b.Mode == ModeSeat {
		for _, i := range []uint{auctionFloorsIndex, seatFeeIndex} {
			v, err := intAt(state, i)
			if err != nil {
				b.NoBid = fmt.Sprintf("Cannot read get_treasury_state index %d: %v", i, err)
				return b
			}
			if v.Sign() != 0 {
				b.NoBid = fmt.Sprintf("get_treasury_state index %d is %v, so this treasury still means a "+
					"min_efficiency or a flat seat fee, which the seat fee auction bid does not carry. Nothing "+
					"is sent", i, v)
				return b
			}
		}
		for _, i := range []struct {
			index uint
			name  string
			limit *big.Int // the largest value allowed
			dst   **big.Int
		}{
			{minSeatRateIndex, "min_seat_rate", big.NewInt(1_000_000), &b.MinSeatRate},
			{poolFloorRateIndex, "pool_floor_rate", big.NewInt(1<<24 - 1), &b.PoolFloorRate},
		} {
			v, err := intAt(state, i.index)
			if err != nil {
				b.NoBid = fmt.Sprintf("Cannot read %v (get_treasury_state index %d): %v", i.name, i.index, err)
				return b
			}
			if v.Sign() < 0 || v.Cmp(i.limit) > 0 {
				b.NoBid = fmt.Sprintf("%v (get_treasury_state index %d) is %v, out of range", i.name, i.index, v)
				return b
			}
			*i.dst = v
		}

		if LimitsModeOf(n) {
			b.Limits = true
			v, err := intAt(state, minLoanIndex)
			if err != nil {
				b.NoBid = fmt.Sprintf("Cannot read the minimum loan (get_treasury_state index %d): %v", minLoanIndex, err)
				return b
			}
			if v.Sign() < 0 || v.BitLen() > 32 {
				b.NoBid = fmt.Sprintf("The minimum loan (get_treasury_state index %d) is %v, out of range", minLoanIndex, v)
				return b
			}
			minLoan := new(big.Int).Mul(v, oneGram)
			// The stored maximum stake, 0 for none: the third term of the stake ceiling. Never the retired
			// stake cap floor here, which would raise a cap instead of lowering the ceiling.
			v, err = intAt(state, maxStakeLimitIndex)
			if err != nil {
				b.NoBid = fmt.Sprintf("Cannot read the maximum stake (get_treasury_state index %d): %v",
					maxStakeLimitIndex, err)
				return b
			}
			if v.Sign() < 0 || v.BitLen() > 32 {
				b.NoBid = fmt.Sprintf("The maximum stake (get_treasury_state index %d) is %v, out of range",
					maxStakeLimitIndex, v)
				return b
			}
			// Both are set together, after both reads, so a failed read of either leaves both nil: RequestLoan
			// builds the size limits before it looks at NoBid.
			b.MinLoan, b.MaxStakeLimit = minLoan, new(big.Int).Mul(v, oneGram)
		}
	}

	var err error
	b.Participations, err = participationsOf(state)
	if err != nil {
		panic(fmt.Sprintf("Error in loading participations dictionary: %v", err))
	}

	b.Stopped = state.MustInt(9).Cmp(big.NewInt(0)) != 0

	// Index 20, right after governance_fee. Out of 65535 of a borrower's contractual share of the
	// round reward, charged on top of what the pool takes and paid out of the borrower's own funds.
	// Zero disables it entirely, floor included.
	b.BorrowerFee = uint16(state.MustInt(20).Uint64())

	// Index 26: the reward share every loan carries, set by the protocol since the 2026-09-21
	// release. Nil on a treasury without it, which RequestLoan refuses to bid on: such a treasury still
	// expects the share in the request, and this borrower no longer sends one.
	if n > rewardShareIndex {
		share := uint16(state.MustInt(rewardShareIndex).Uint64())
		b.RewardShare = &share
	}

	// Indices 28-30: the auction floors, since the auction-floors release. Nil on a treasury without
	// them, which enforces none of them, and nil in limits mode, where 29 and 30 are the limits: read as
	// stake_cap_floor, a stored maximum stake would raise borrow.max_stake up to it (FloorCap).
	// Index 31: the seat fee, since the seat fee release. 0 on a treasury without it, which charges none.
	if !b.Limits {
		b.Floors = loadAuctionFloors(state)
	}
	b.SeatFee = loadSeatFee(state)
	return b
}

// seatSeen is set once a treasury of the seat kind (35 values or more) has been read in this process. From
// then on a shorter tuple is a failed read, never a return to the old rules: a lagging liteserver that
// still shows the treasury before its upgrade would otherwise send the old message to the upgraded
// treasury, or make the pass forget the send it is waiting to see. A restart forgets it.
var seatSeen atomic.Bool

// limitsSeen is the same for the loan size limits (39 values or more): once read in this process, a shorter
// seat tuple is a failed read, never a return to the rules without them. A lagging liteserver that still shows
// 35 values after the upgrade would otherwise bid with the cap raised to a retired index and the minimum
// checked on loan plus collateral, and the treasury could refuse it. A treasury rollback needs a restart.
var limitsSeen atomic.Bool

// rememberSeat applies seatSeen and limitsSeen to a bid state: seat mode and limits mode are noted, and any
// shorter tuple after them holds the bid with a line that says why.
func rememberSeat(b BidState) BidState {
	if b.Mode == ModeSeat {
		seatSeen.Store(true)
		if b.Limits {
			limitsSeen.Store(true)
		} else if limitsSeen.Load() {
			b.NoBid = fmt.Sprintf("ALERT: get_treasury_state returned fewer than the %d values it returned after "+
				"the loan size limits release, after this process had read those. Treating it as a failed read (a "+
				"lagging liteserver, or a treasury rollback: restart the borrower to bid under the old rules). "+
				"Nothing is sent", limitsLength)
		}
		return b
	}
	if seatSeen.Load() {
		b.Mode = ModeNone
		b.NoBid = fmt.Sprintf("ALERT: get_treasury_state returned a tuple that is not the seat auction treasury's, " +
			"after this process had read one. Treating it as a failed read (a lagging liteserver, or a " +
			"treasury rollback: restart the borrower to bid under the old rules). Nothing is sent")
	}
	return b
}

func loadBidState(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	treasuryAddress *address.Address) BidState {
	return ReadBidState(runTreasuryState(api, ctx, mainchainInfo, treasuryAddress))
}

const rewardShareIndex = 26

func getParticipateSince(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	treasuryAddress *address.Address) uint32 {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	treasuryAccount, err := api.GetAccount(ctx, mainchainInfo, treasuryAddress)
	if err != nil {
		panic(fmt.Sprintf("Error in getting treasury account: %v", err))
	}

	if !treasuryAccount.IsActive {
		panic("Error, treasury account is not active")
	}

	times, err := api.RunGetMethod(ctx, mainchainInfo, treasuryAddress, "get_times")
	if err != nil {
		panic(fmt.Sprintf("Error in getting times: %v", err))
	}

	return uint32(times.MustInt(1).Int64())
}

func getMaxPunishment(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	treasuryAddress *address.Address, loan *big.Int) *big.Int {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	treasuryAccount, err := api.GetAccount(ctx, mainchainInfo, treasuryAddress)
	if err != nil {
		panic(fmt.Sprintf("Error in getting treasury account: %v", err))
	}

	if !treasuryAccount.IsActive {
		panic("Error, treasury account is not active")
	}

	maxPunishment, err := api.RunGetMethod(ctx, mainchainInfo, treasuryAddress, "get_max_punishment", loan)
	if err != nil {
		panic(fmt.Sprintf("Error in getting max punishment: %v", err))
	}

	return maxPunishment.MustInt(0)
}

// configReader is the part of the API loadPunishmentParams needs.
type configReader interface {
	GetBlockchainConfig(ctx context.Context, block *ton.BlockIDExt, onlyParams ...int32) (*tlb.BlockchainConfig, error)
}

// loadPunishmentParams reads config 40 for the seat bid's collateral: the flat and proportional fines, as
// the contract's punishment_params reads them. Config 40 is absent on mainnet, and asking a liteserver for
// an absent parameter by number is an error in tonutils-go, so the whole config is read and 40 looked up
// in it: absent means the fallback of 101 GRAM and 0.
func loadPunishmentParams(api configReader, ctx context.Context, mainchainInfo *ton.BlockIDExt) (
	flat, prop *big.Int) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	blockchainConfig, err := api.GetBlockchainConfig(ctx, mainchainInfo)
	if err != nil {
		panic(fmt.Sprintf("Error in getting the punishment config: %v", err))
	}
	return PunishmentParams(blockchainConfig.Get(ConfigPunishment))
}

func getRequestLoanFee(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	treasuryAddress *address.Address) (attached, slack *big.Int) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	treasuryAccount, err := api.GetAccount(ctx, mainchainInfo, treasuryAddress)
	if err != nil {
		panic(fmt.Sprintf("Error in getting treasury account: %v", err))
	}

	if !treasuryAccount.IsActive {
		panic("Error, treasury account is not active")
	}

	// Read, not assumed. request_loan takes the fee out of the incoming value and keeps the rest as
	// collateral, so a fee larger than what this borrower attached makes the treasury's collateral
	// check fail and the request bounce -- while the send itself still looks successful here. The
	// value used to be hard-coded at 1 GRAM, which was above the live fee (0.724 GRAM in September
	// 2026) only by luck; gas prices are the network's, not ours.
	treasuryFees, err := api.RunGetMethod(ctx, mainchainInfo, treasuryAddress, "get_treasury_fees", 0)
	if err != nil {
		panic(fmt.Sprintf("Error in getting treasury fees: %v", err))
	}

	// Ten percent of slack, so that a fee that rises between this read and the send does not bounce
	// the request. Nothing is lost to it: whatever the fee does not take becomes collateral and comes
	// back with loan_result.
	fee := treasuryFees.MustInt(0)
	slack = new(big.Int).Div(fee, big.NewInt(10))
	return new(big.Int).Add(fee, slack), slack
}

func loadAdnlAddress(adnlAddress string) *big.Int {
	adnlAddressBytes, err := hex.DecodeString(adnlAddress)
	if err != nil {
		panic(fmt.Sprintf("Error in decoding adnl address: %v", err))
	}

	adnlAddressBigInt := new(big.Int).SetBytes(adnlAddressBytes)
	return adnlAddressBigInt
}

// loadGlobalID reads the network's global_id (config 19): -239 on mainnet, -3 on testnet. A v5 wallet's
// address depends on it, and the way the treasury address was written says nothing reliable about it.
func loadGlobalID(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt) int32 {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cfg, err := api.GetBlockchainConfig(ctx, mainchainInfo, 19)
	if err != nil {
		panic(fmt.Sprintf("Error in getting the network's global_id: %v", err))
	}
	return int32(cfg.Get(19).MustBeginParse().MustLoadInt(32))
}

func loadWallet(config Wallet, api ton.APIClientWrapped, globalID int32) *wallet.Wallet {
	var version wallet.VersionConfig
	switch config.Version {
	case "v5r1final":
		// A v5 wallet's address depends on the network it is on.
		version = wallet.ConfigV5R1Final{NetworkGlobalID: globalID}
	case "v4r2":
		version = wallet.V4R2
	case "v3r2":
		version = wallet.V3R2
	default:
		panic(fmt.Sprintf("Error, invalid wallet version, expected v5r1final, v4r2, or v3r2 but got: %v", config.Version))
	}

	secret, err := os.ReadFile(config.Path)
	if err != nil {
		panic(fmt.Sprintf("Error in reading wallet secret: %v", err))
	}

	var w *wallet.Wallet
	switch config.Type {
	case "mnemonic":
		seed := strings.Split(strings.Trim(string(secret), " \n\t"), " ")
		w, err = wallet.FromSeed(api, seed, version)
	case "binary":
		// A 32-byte file is a seed (what mytonctrl writes); a 64-byte one is a full ed25519 private
		// key. Read as a private key, a seed yields a garbage public key and a wallet at the wrong
		// address.
		var key ed25519.PrivateKey
		switch len(secret) {
		case ed25519.SeedSize:
			key = ed25519.NewKeyFromSeed(secret)
		case ed25519.PrivateKeySize:
			key = ed25519.PrivateKey(secret)
		default:
			panic(fmt.Sprintf("Error, a binary wallet secret is %v bytes; expected a %v-byte seed or a %v-byte key",
				len(secret), ed25519.SeedSize, ed25519.PrivateKeySize))
		}
		w, err = wallet.FromPrivateKey(api, key, version)
	default:
		panic(fmt.Sprintf("Error, invalid wallet type, expected mnemonic or binary but got: %v", config.Type))
	}
	if err != nil {
		panic(fmt.Sprintf("Error in loading wallet: %v", err))
	}

	return w
}

func loadLoanAddress(validatorAddress *address.Address, treasuryAddress *address.Address, nextRoundSince uint32,
	api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt) *address.Address {

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	slice := cell.BeginCell().MustStoreAddr(validatorAddress).EndCell().MustBeginParse()

	res, err := api.RunGetMethod(ctx, mainchainInfo, treasuryAddress, "get_loan_address", slice, nextRoundSince)
	if err != nil {
		panic(fmt.Sprintf("Error in getting loan address: %v", err))
	}
	loanAddress := res.MustSlice(0).MustLoadAddr()
	return loanAddress
}

func loadParticipation(participations *cell.Dictionary, nextRoundSince uint32) *Participation {
	participation := Participation{}
	if participations != nil {
		p, err := participations.LoadValueByUintKey(uint64(nextRoundSince))
		switch {
		case err == nil:
			participation = LoadParticipation(p.MustToCell())
		case !errors.Is(err, cell.ErrNoSuchKeyInDict):
			panic(fmt.Sprintf("Error in loading the participation for round %v: %v", nextRoundSince, err))
		}
	}
	return &participation
}

func loadBorrowConfig(config Borrow, minStake *big.Int, maxStakeFactor uint32) (
	*big.Int, *big.Int, *big.Int, *big.Int, uint32) {
	stake, err := tlb.FromTON(config.Stake)
	if err != nil {
		panic("Error, invalid stake amount")
	}

	loan, err := tlb.FromTON(config.Loan)
	if err != nil {
		panic("Error, invalid loan amount")
	}
	if loan.Nano().Cmp(big.NewInt(0)) == 0 {
		loan = tlb.FromNanoTON(minStake)
	}

	// Empty is allowed here since the seat fee auction, where min_payment is not used; RequestLoan
	// refuses it in the older mode, where it still is.
	minPayment := tlb.FromNanoTON(big.NewInt(0))
	if config.MinPayment != "" {
		var err error
		if minPayment, err = tlb.FromTON(config.MinPayment); err != nil {
			panic("Error, invalid min payment")
		}
	}

	// Absent from a config written before the stake cap: no cap, which is what 0 means on the wire.
	maxStake := big.NewInt(0)
	if config.MaxStake != "" {
		c, err := tlb.FromTON(config.MaxStake)
		if err != nil {
			panic("Error, invalid max stake")
		}
		maxStake = c.Nano()
	}

	// Resolved here, and here only: maxFactor goes into both the confirmation cell the validator
	// engine signs and the new_stake_msg the elector reads, and the elector checks the signature
	// over the first against the second. Anything that adjusts the value downstream of the signing
	// makes the two disagree, which costs the whole round.
	maxFactor, maxFactorNote := resolveMaxFactor(config.MaxFactorRatio, maxStakeFactor)
	if maxFactorNote != "" {
		log.Printf("   %v", maxFactorNote)
	}

	return stake.Nano(), loan.Nano(), minPayment.Nano(), maxStake, maxFactor
}

// buildStakeConfirmation and buildNewStakeMsg both carry max_factor, and the elector verifies the
// signature over the first against the fields of the second. They take it as one argument from one
// caller for that reason: a value adjusted between the two -- clamped on its way into only one of
// them, say -- is a rejected stake and a missed round, and nothing before the elector would say so.

func buildStakeConfirmation(roundSince uint32, maxFactor uint32, loanAddress *address.Address,
	adnlAddress *big.Int) *cell.Cell {
	return cell.BeginCell().
		MustStoreUInt(0x654c5074, 32).
		MustStoreUInt(uint64(roundSince), 32).
		MustStoreUInt(uint64(maxFactor), 32).
		MustStoreBigUInt(new(big.Int).SetBytes(loanAddress.Data()), 256).
		MustStoreBigUInt(adnlAddress, 256).
		EndCell()
}

func buildNewStakeMsg(publicKey []byte, roundSince uint32, maxFactor uint32, adnlAddress *big.Int,
	signature []byte) *cell.Cell {
	return cell.BeginCell().
		MustStoreBigUInt(new(big.Int).SetBytes(publicKey), 256).
		MustStoreUInt(uint64(roundSince), 32).
		MustStoreUInt(uint64(maxFactor), 32).
		MustStoreBigUInt(adnlAddress, 256).
		MustStoreRef(cell.BeginCell().MustStoreSlice(signature, 512).EndCell()).
		EndCell()
}

func loadBalance(w *wallet.Wallet, mainchainInfo *ton.BlockIDExt) *big.Int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	balance, err := w.GetBalance(ctx, mainchainInfo)
	if err != nil {
		panic(fmt.Sprintf("Error in getting wallet balance: %v", err))
	}

	return balance.Nano()
}

func createValidationKey(engine *Engine, nextRoundSince, validatorsElectedFor uint32,
	adnlAddress string) (string, []byte) {
	keyHash := engine.FindPermKeyIfExists(nextRoundSince)

	if keyHash == "" {
		expireAt := nextRoundSince + validatorsElectedFor

		keyHash = engine.NewKey()

		engine.AddPermKey(keyHash, nextRoundSince, expireAt)

		engine.AddTempKey(keyHash, expireAt)

		engine.AddValidatorAddr(keyHash, adnlAddress, expireAt)
	}

	publicKey := engine.ExportPub(keyHash)

	return keyHash, publicKey
}

func sendRequestLoan(w *wallet.Wallet, message *wallet.Message) *tlb.Transaction {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	tx, _, err := w.SendWaitTransaction(ctx, message)
	if err != nil {
		panic(fmt.Sprintf("Error in sending loan request: %v", err))
	}
	return tx
}

// getAuctionClose reads the treasury's get_auction_close for a round. The error is returned as it came,
// for resolveRules to classify.
func getAuctionClose(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	treasuryAddress *address.Address, roundSince uint32) (AuctionClose, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	res, err := api.RunGetMethod(ctx, mainchainInfo, treasuryAddress, "get_auction_close", roundSince)
	if err != nil {
		return AuctionClose{}, err
	}
	return AuctionClose{
		Status:           int(res.MustInt(0).Int64()),
		Close:            uint32(res.MustInt(1).Int64()),
		BaseClose:        uint32(res.MustInt(2).Int64()),
		ParticipateSince: uint32(res.MustInt(3).Int64()),
	}, nil
}

// considerAnswer decides the min_payment to send for a standing request. It is the standing one (an
// answer never lowers it) unless another request outranks ours and the ceiling can beat one, in which
// case it is the answer, which is also returned.
func considerAnswer(participation *Participation, ourAddress *big.Int, standing *Request, answering Answering,
	state *roundState, loan, minPayment *big.Int, formattedRound string) (*big.Int, *big.Int) {
	target := minPayment
	if standing.MinPayment.Cmp(target) > 0 {
		target = standing.MinPayment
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
		rivals = append(rivals, RankOf(addr, LoadRequest(kv.Value.MustToCell())))
	}
	ourKey := SortKey(standing.MinPayment, standing.LoanAmount, standing.RewardShare)
	outranking := Outranked(ourKey, ourAddress, rivals)
	if len(outranking) == 0 {
		return target, nil
	}
	ceiling := Efficiency(answering.MaxMinPayment, loan)
	p := Answer(standing.MinPayment, loan, ceiling, outranking)
	if p != nil && p.Cmp(target) <= 0 {
		// The answer would not rise above what is sent anyway (a raised config bid): not an answer.
		p = nil
	}
	if p == nil {
		log.Printf("   🏁 Outranked in round %v by %v request(s), none the ceiling of %v GRAM can beat",
			formattedRound, len(outranking), tlb.FromNanoTON(answering.MaxMinPayment).String())
		return target, nil
	}
	if state.answers >= answering.MaxResponses && (state.lastAnswer == nil || state.lastAnswer.Cmp(p) != 0) {
		log.Printf("   🛑 Outranked in round %v, but the %v answers allowed are used; not answering",
			formattedRound, answering.MaxResponses)
		return target, nil
	}
	log.Printf("   📣 Outranked in round %v; answering with min_payment %v GRAM (ceiling %v GRAM)",
		formattedRound, tlb.FromNanoTON(p).String(), tlb.FromNanoTON(answering.MaxMinPayment).String())
	return p, p
}

func isIgnored(addr *big.Int, ignore []*big.Int) bool {
	for _, i := range ignore {
		if i.Cmp(addr) == 0 {
			return true
		}
	}
	return false
}

// loadSentPrices reads, oldest first, the price (min_payment, or the seat fee) of every request this wallet
// sent to the treasury for the round, from the wallet's transactions back to since (unix seconds), so that
// a restart does not reset the count of answers. extract reads the price of one message body.
func loadSentPrices(api ton.APIClientWrapped, ctx context.Context, mainchainInfo *ton.BlockIDExt,
	walletAddress, treasuryAddress *address.Address, roundSince uint32, since int64,
	extract func(*cell.Cell, uint32) (*big.Int, bool)) (sends []*big.Int, err error) {
	// A liteserver that has pruned the old block, or any read failing, is a failed recount to retry.
	defer func() {
		if r := recover(); r != nil {
			sends, err = nil, fmt.Errorf("%v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	account, err := api.GetAccount(ctx, mainchainInfo, walletAddress)
	if err != nil {
		return nil, fmt.Errorf("getting wallet account: %w", err)
	}
	return scanSent(func(lt uint64, hash []byte, limit uint32) ([]*tlb.Transaction, error) {
		return api.ListTransactions(ctx, walletAddress, limit, lt, hash)
	}, account.LastTxLT, account.LastTxHash, since, func(tx *tlb.Transaction) ([]*big.Int, error) {
		return sentInTransaction(tx, treasuryAddress, roundSince, extract)
	})
}

// maxScanPages bounds how far back a recount reads, in pages of 20 transactions.
const maxScanPages = 10

// scanSent pages back through a wallet's transactions, stopping at the first page that reaches one
// older than since, and returns what extract finds in them, oldest first.
func scanSent(list func(lt uint64, hash []byte, limit uint32) ([]*tlb.Transaction, error), lt uint64, hash []byte, since int64,
	extract func(*tlb.Transaction) ([]*big.Int, error)) ([]*big.Int, error) {
	var pages [][]*big.Int
	reached := false
	for page := 0; page < maxScanPages && lt != 0; page++ {
		// The first page is small: a wallet that sends a few requests a round has few recent transactions.
		limit := uint32(20)
		if page == 0 {
			limit = 5
		}
		txs, err := list(lt, hash, limit)
		if err != nil {
			return nil, fmt.Errorf("listing wallet transactions: %w", err)
		}
		if len(txs) == 0 {
			reached = true
			break
		}
		var found []*big.Int
		for _, tx := range txs {
			if int64(tx.Now) < since {
				continue
			}
			f, err := extract(tx)
			if err != nil {
				return nil, err
			}
			found = append(found, f...)
		}
		pages = append([][]*big.Int{found}, pages...)
		first := txs[0]
		if int64(first.Now) < since {
			reached = true
			break
		}
		lt, hash = first.PrevTxLT, first.PrevTxHash
	}
	if !reached && lt != 0 {
		// The page limit came before the start of bidding: a partial count could exceed max_responses.
		return nil, fmt.Errorf("the wallet has more than %v pages of transactions since the round's bidding began",
			maxScanPages)
	}
	var all []*big.Int
	for _, p := range pages {
		all = append(all, p...)
	}
	return all, nil
}

// sentInTransaction is the price of each request for the round that a wallet transaction sent to the
// treasury, as extract reads it from the body.
func sentInTransaction(tx *tlb.Transaction, treasuryAddress *address.Address, roundSince uint32,
	extract func(*cell.Cell, uint32) (*big.Int, bool)) ([]*big.Int, error) {
	if tx.IO.Out == nil {
		return nil, nil
	}
	msgs, err := tx.IO.Out.ToSlice()
	if err != nil {
		return nil, fmt.Errorf("reading wallet transaction messages: %w", err)
	}
	return sentInMessages(msgs, treasuryAddress, roundSince, extract), nil
}

func sentInMessages(msgs []tlb.Message, treasuryAddress *address.Address, roundSince uint32,
	extract func(*cell.Cell, uint32) (*big.Int, bool)) []*big.Int {
	var out []*big.Int
	for _, m := range msgs {
		if m.MsgType != tlb.MsgTypeInternal {
			continue
		}
		im := m.AsInternal()
		if im.DstAddr.Workchain() != treasuryAddress.Workchain() ||
			string(im.DstAddr.Data()) != string(treasuryAddress.Data()) {
			continue
		}
		if p, ok := extract(im.Body, roundSince); ok {
			out = append(out, p)
		}
	}
	return out
}

// recountAnswers is the number of answers already sent this round, and false when the recount failed.
func recountAnswers(load func() ([]*big.Int, error)) (int, bool) {
	sends, err := load()
	if err != nil {
		log.Printf("   ⚠️  Could not recount the answers sent this round (%v); not answering until it works", err)
		return 0, false
	}
	return countAnswers(sends), true
}

// sendExpiringRequestLoan sends a request with a valid_until no later than the window's, measured on
// the message as signed: the wallet stamps now + TTL after its own liteserver reads, so the signed value
// is read back and the message rebuilt with a smaller TTL if it is too late. It returns nil when the
// close has come too near to send. beforeSend gets the valid_until and the seqno the message was signed with.
// With untilExpiry the wait for the transaction ends 5 s after the message expires, since it cannot come any
// more, in time for the pass that looks what became of it.
func sendExpiringRequestLoan(api ton.APIClientWrapped, w *wallet.Wallet, message *wallet.Message,
	window sendWindow, untilExpiry bool, beforeSend func(validUntil, seqno uint32)) *tlb.Transaction {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	ext, err := buildExpiring(window, func() uint32 { return uint32(time.Now().Unix()) },
		func(ttl uint32) error { return SetMessageTTL(w, ttl) },
		func() (*tlb.ExternalMessage, error) { return w.BuildExternalMessage(ctx, message) },
		func(body *cell.Cell) (uint32, error) { return MessageValidUntil(w.GetSpec(), body) })
	if errors.Is(err, errTooLate) {
		return nil
	}
	if err != nil {
		panic(fmt.Sprintf("Error in building loan request: %v", err))
	}
	validUntil, seqno, err := signedExpiry(w.GetSpec(), ext.Body)
	if err != nil {
		panic(fmt.Sprintf("Error in reading the signed loan request: %v", err))
	}
	beforeSend(validUntil, seqno)
	if untilExpiry {
		var cancelWait context.CancelFunc
		ctx, cancelWait = context.WithDeadline(ctx, time.Unix(int64(validUntil), 0).Add(blockPastExpiry))
		defer cancelWait()
	}
	tx, _, _, err := api.SendExternalMessageWaitTransaction(ctx, ext)
	if err != nil {
		panic(fmt.Sprintf("Error in sending loan request: %v", err))
	}
	return tx
}
