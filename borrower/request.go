package borrower

import (
	"errors"
	"math/big"

	"github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/ton/wallet"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

type Request struct {
	MinPayment *big.Int
	// Out of 65535. A bid made on the old 0-255 scale is exactly this value divided by 257.
	RewardShare  uint16
	LoanAmount   *big.Int
	AccrueAmount *big.Int
	StakeAmount  *big.Int
	// The borrower fee in force when the request was made, out of 65535 of the contractual share of
	// the round reward. The treasury snapshots it here rather than reading it at recovery, so a
	// governance change cannot reprice a loan that is already committed.
	BorrowerFee uint16
	// The borrower's cap on loan + accrue + collateral, 0 for none.
	MaxStake *big.Int
	// The seat fee stated in the request, 0 when the request was stored before the seat fee release.
	SeatFee     *big.Int
	NewStakeMsg *cell.Cell
}

func LoadRequest(c *cell.Cell) Request {
	s := c.MustBeginParse()
	r := Request{
		MinPayment:   s.MustLoadBigCoins(),
		RewardShare:  uint16(s.MustLoadUInt(16)),
		LoanAmount:   s.MustLoadBigCoins(),
		AccrueAmount: s.MustLoadBigCoins(),
		StakeAmount:  s.MustLoadBigCoins(),
		BorrowerFee:  uint16(s.MustLoadUInt(16)),
		MaxStake:     s.MustLoadBigCoins(),
	}
	r.SeatFee = new(big.Int)
	// Present only in requests stored since the seat fee release, and then it is the last field.
	if s.BitsLeft() > 0 {
		r.SeatFee = s.MustLoadBigCoins()
	}
	r.NewStakeMsg = s.MustLoadRef().MustToCell()
	return r
}

// OpRequestLoan is op::request_loan in the contract's contracts/imports/constants.fc.
const OpRequestLoan = 0x36335da9

// RequestBodyV2 builds the request_loan_v2 body of the seat fee auction: the seat fee the borrower offers
// for the loan replaces min_payment, and max_stake is required, 0 for no cap. The pool floor is not in
// the body: the treasury sets it for every loan.
func RequestBodyV2(queryID uint64, roundSince uint32, loan, seatFee, maxStake *big.Int,
	newStakeMsg *cell.Cell) *cell.Cell {
	return cell.BeginCell().
		MustStoreUInt(OpRequestLoanV2, 32).
		MustStoreUInt(queryID, 64).
		MustStoreUInt(uint64(roundSince), 32).
		MustStoreBigCoins(loan).
		MustStoreBigCoins(seatFee).
		MustStoreBigCoins(maxStake).
		MustStoreRef(newStakeMsg).
		EndCell()
}

// RequestValue is what a request_loan message must carry. The treasury keeps
// value - request fee as collateral and refuses the request unless that covers
// min_payment + max_punishment + seat_fee, plus fee::min_burn while a borrower fee is in force; any own
// stake rides on top. The punishment is floored at 1 GRAM, as this borrower always has.
func RequestValue(maxPunishment, requestLoanFee, minPayment, stake, seatFee *big.Int, borrowerFee uint16) *big.Int {
	value := big.NewInt(1000000000)
	if maxPunishment.Cmp(value) == 1 {
		value.Set(maxPunishment)
	}
	value.Add(value, requestLoanFee)
	value.Add(value, minPayment)
	value.Add(value, stake)
	value.Add(value, seatFee)
	if borrowerFee != 0 {
		// Collateral, not a fee: whatever the burn does not take comes back with loan_result.
		value.Add(value, minBurn)
	}
	return value
}

// RequestBody builds the request_loan body. It carries no reward share: the treasury sets one for
// every loan, and its end_parse refuses a body that still has 16 bits of share before the ref.
//
// maxStake is required after min_payment since the treasury's stake-cap release, 0 for no cap.
//
// seatFee follows max_stake and is written only when above 0 (nil counts as 0), so a request to a
// treasury before the seat fee release, or at fee 0, is the same as it always was.
func RequestBody(queryID uint64, roundSince uint32, loan, minPayment, maxStake, seatFee *big.Int,
	newStakeMsg *cell.Cell) *cell.Cell {
	b := cell.BeginCell().
		MustStoreUInt(OpRequestLoan, 32).
		MustStoreUInt(queryID, 64).
		MustStoreUInt(uint64(roundSince), 32).
		MustStoreBigCoins(loan).
		MustStoreBigCoins(minPayment).
		MustStoreBigCoins(maxStake)
	if seatFee != nil && seatFee.Sign() > 0 {
		b.MustStoreBigCoins(seatFee)
	}
	return b.MustStoreRef(newStakeMsg).EndCell()
}

// CapFits reports whether a max_stake is one the treasury accepts for this request: 0 for no cap, or
// at least loan + stake_amount, which it refuses below. held must be an upper bound on that
// stake_amount -- the collateral the request leaves posted plus the fee attached, because the fee is
// attached with slack and what the treasury does not charge of it stays as stake too.
func CapFits(maxStake, loan, held *big.Int) bool {
	return maxStake.Sign() == 0 || maxStake.Cmp(new(big.Int).Add(loan, held)) >= 0
}

// Unchanged reports whether a request already standing in the treasury is the one this borrower
// would send, so that it is not replaced -- each replacement costs another request fee. The share is
// compared too: a request keeps the share it was made under, so one made before the governor changed
// it is re-sent to carry the current value. So is the cap.
func (r Request) Unchanged(loan, minPayment *big.Int, rewardShare uint16, maxStake *big.Int) bool {
	return r.MinPayment.Cmp(minPayment) == 0 && r.RewardShare == rewardShare && r.LoanAmount.Cmp(loan) == 0 &&
		r.MaxStake.Cmp(maxStake) == 0
}

// UnchangedSeat is Unchanged for the seat fee auction: the stored MinPayment is the pool floor the
// treasury set, not something this borrower bids, so it is not compared; the seat fee is.
func (r Request) UnchangedSeat(loan, seatFee *big.Int, rewardShare uint16, maxStake *big.Int) bool {
	return r.SeatFee.Cmp(seatFee) == 0 && r.RewardShare == rewardShare && r.LoanAmount.Cmp(loan) == 0 &&
		r.MaxStake.Cmp(maxStake) == 0
}

// UnchangedSeatLimits is UnchangedSeat against a treasury with the loan size limits: the cap is compared as
// CapStands does, on the configured cap c and never the one raised to the ceiling, so a request stored with
// the ceiling of its day stays when the ceiling moves.
func (r Request) UnchangedSeatLimits(loan, seatFee *big.Int, rewardShare uint16, c *big.Int) bool {
	return r.SeatFee.Cmp(seatFee) == 0 && r.RewardShare == rewardShare && r.LoanAmount.Cmp(loan) == 0 &&
		CapStands(r.MaxStake, c)
}

// newStakeConfirmation is fee::new_stake_confirmation in the contract: request_loan refuses unless
// the collateral plus the loan reaches min_stake plus this.
var newStakeConfirmation = big.NewInt(1000000000) // 1 GRAM

// CollateralFor is what the request must leave the treasury holding as stake_amount: RequestValue
// without the fee.
func CollateralFor(maxPunishment, minPayment, stake, seatFee *big.Int, borrowerFee uint16) *big.Int {
	return RequestValue(maxPunishment, big.NewInt(0), minPayment, stake, seatFee, borrowerFee)
}

// PunishmentFunc reads the maximum punishment for a stake: get_max_punishment on the treasury.
type PunishmentFunc func(stake *big.Int) *big.Int

// SizeRequest works out the collateral a request needs. request_loan checks the punishment on
// loan + collateral, not on the loan alone, and the collateral itself includes the punishment, so a
// punishment that grows with the stake is read a second time on the stake it would actually check.
// Punishment is a flat fine today, which makes the second read a no-op.
func SizeRequest(loan, minPayment, stake, seatFee *big.Int, borrowerFee uint16, punishment PunishmentFunc) (
	collateral, maxPunishment *big.Int) {
	maxPunishment = punishment(loan)
	collateral = CollateralFor(maxPunishment, minPayment, stake, seatFee, borrowerFee)
	if p := punishment(new(big.Int).Add(loan, collateral)); p.Cmp(maxPunishment) > 0 {
		maxPunishment = p
		collateral = CollateralFor(maxPunishment, minPayment, stake, seatFee, borrowerFee)
	}
	return collateral, maxPunishment
}

// CoversMinStake reports whether request_loan's stake_amount + loan_amount >= min_stake +
// fee::new_stake_confirmation holds for this collateral.
func CoversMinStake(collateral, loan, minStake *big.Int) bool {
	have := new(big.Int).Add(collateral, loan)
	return have.Cmp(new(big.Int).Add(minStake, newStakeConfirmation)) >= 0
}

// SendValue is what to attach to request_loan. The treasury keeps incoming - fee + the collateral
// already posted by a request it replaces, so a replacement only sends the fee and whatever the
// posted collateral falls short of; a new request sends the whole collateral.
func SendValue(collateral, requestLoanFee, posted *big.Int) *big.Int {
	value := new(big.Int).Set(requestLoanFee)
	short := new(big.Int).Sub(collateral, posted)
	if short.Sign() > 0 {
		value.Add(value, short)
	}
	return value
}

// BuildRequestMessage is the wallet message that carries a request_loan. It is bounceable, so a request
// the treasury refuses returns its value.
func BuildRequestMessage(treasury *address.Address, value *big.Int, body *cell.Cell) *wallet.Message {
	return wallet.SimpleMessage(treasury, tlb.FromNanoTON(value), body)
}

// SetMessageTTL sets how long the wallet's next message stays valid, which is its valid_until minus
// now. The v3r2, v4r2 and v5r1final specs all take it; any other wallet is refused, because a
// message that cannot be made to expire could land after the close.
func SetMessageTTL(w *wallet.Wallet, ttl uint32) error {
	spec, ok := w.GetSpec().(interface{ SetMessagesTTL(uint32) })
	if !ok {
		return errors.New("this wallet version cannot set a message expiry")
	}
	spec.SetMessagesTTL(ttl)
	return nil
}
