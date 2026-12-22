package borrower

import (
	"fmt"
	"math/big"

	"github.com/xssnick/tonutils-go/tlb"
)

// The treasury's loan size limits (contract e216cc1, and the stored maximum stake since contract d99b494): a
// loan under the minimum loan is refused, and so is a stake, loan plus collateral, over the stake ceiling.
// Everything here is pure, and a nil *SizeLimits is a treasury without the limits, for which every check passes.

// limitsLength is the number of get_treasury_state values from which the limits apply, minLoanIndex where the
// minimum loan sits in them, and maxStakeLimitIndex where the stored maximum stake does. Index 30 held the
// retired stake cap floor; it reads 0 on the treasury of contract e216cc1, and from contract d99b494 on it is
// the stored maximum stake in whole GRAM, 0 for none. Read as a maximum stake, the 0 of the older treasury
// adds nothing, so one reading serves both.
const (
	limitsLength       = 39
	minLoanIndex       = 29
	maxStakeLimitIndex = 30
)

// lastWindow is how long before participate_since a request that lowers the loan or the seat fee per GRAM
// is refused by the treasury.
const lastWindow = 900

// LimitsModeOf is true from 39 values on. Below that the borrower behaves as v3.0.0.
func LimitsModeOf(n int) bool { return n >= limitsLength }

// SizeLimits are the limits one pass checks a bid against, in nanoGRAM.
type SizeLimits struct {
	// MinLoan is index 29, the least a loan may be on its own.
	MinLoan *big.Int
	// MaxStakeLimit is index 30 in nanoGRAM, the stored maximum stake, 0 for none.
	MaxStakeLimit *big.Int
	// Ceiling is the stake ceiling.
	Ceiling *big.Int
	// Factor is config 17's max_stake_factor, out of 65536: the least max_factor a new_stake may sign.
	Factor uint32
}

// StakeCeiling is the contract's stake_ceiling: min(floor(min_loan x factor / 65536), config max_stake), and
// also the stored maximum stake when that is above 0, all in nanoGRAM. The product is far above 2^64, so it is
// big integer.
func StakeCeiling(minLoan, maxStakeLimit, configMaxStake *big.Int, factor uint32) *big.Int {
	ceiling := new(big.Int).Mul(minLoan, new(big.Int).SetUint64(uint64(factor)))
	ceiling.Rsh(ceiling, 16)
	if configMaxStake.Cmp(ceiling) < 0 {
		ceiling.Set(configMaxStake)
	}
	if maxStakeLimit.Sign() > 0 && maxStakeLimit.Cmp(ceiling) < 0 {
		ceiling.Set(maxStakeLimit)
	}
	return ceiling
}

// NewSizeLimits computes the limits from indices 29 and 30 (nanoGRAM) and config 17 of the same block.
func NewSizeLimits(minLoan, maxStakeLimit, configMaxStake *big.Int, factor uint32) *SizeLimits {
	return &SizeLimits{MinLoan: minLoan, MaxStakeLimit: maxStakeLimit,
		Ceiling: StakeCeiling(minLoan, maxStakeLimit, configMaxStake, factor), Factor: factor}
}

// SendCap is the max_stake to send for a configured one c: a non-zero cap below the ceiling is raised to it,
// as the treasury stores it, and 0 (no cap) stays 0.
func (l *SizeLimits) SendCap(c *big.Int) (*big.Int, bool) {
	if l == nil || c.Sign() == 0 || c.Cmp(l.Ceiling) >= 0 {
		return c, false
	}
	return new(big.Int).Set(l.Ceiling), true
}

// CapStands reports whether a standing request's stored cap is the one this config would send. The treasury
// decides on min(stored cap, current ceiling), so a re-send would buy nothing: for a cap c above 0 it is
// when c is no more than the stored cap (a cap sent is never stored below the ceiling of its time), for no
// cap when the stored cap is 0. It takes c, never the cap already raised to the ceiling.
func CapStands(stored, c *big.Int) bool {
	if c.Sign() == 0 {
		return stored.Sign() == 0
	}
	return c.Cmp(stored) <= 0
}

// CheckMinLoan is why the treasury would refuse a loan under the minimum, or "". The minimum is for the loan
// alone: collateral does not make up a shortfall.
func (l *SizeLimits) CheckMinLoan(loan *big.Int) string {
	if l == nil || loan.Cmp(l.MinLoan) >= 0 {
		return ""
	}
	return fmt.Sprintf("borrow.loan of %v GRAM is below the treasury's minimum loan of %v GRAM, which counts the "+
		"loan alone, not the collateral; the treasury would refuse it. Raise borrow.loan by %v GRAM",
		tlb.FromNanoTON(loan).String(), tlb.FromNanoTON(l.MinLoan).String(),
		tlb.FromNanoTON(new(big.Int).Sub(l.MinLoan, loan)).String())
}

// CheckCeiling is why the treasury would refuse a stake over the ceiling, or "", and the loan that would
// pass with the same collateral (nil when none does). held is the upper bound on what the treasury holds as
// stake_amount, the request fee and its slack included. answerRoom, when not nil, is how much more
// collateral the answers of respond: yes may need, (max_seat_rate - rate) x loan.
func (l *SizeLimits) CheckCeiling(loan, held, answerRoom *big.Int) (string, *big.Int) {
	if l == nil {
		return "", nil
	}
	total := new(big.Int).Add(loan, held)
	if total.Cmp(l.Ceiling) <= 0 {
		return "", nil
	}
	over := new(big.Int).Sub(total, l.Ceiling)
	suggested := new(big.Int).Sub(l.Ceiling, held)
	why := fmt.Sprintf("a loan of %v GRAM with up to %v GRAM of collateral (own stake and the request fee included) "+
		"is %v GRAM, above the treasury's stake ceiling of %v GRAM; the treasury would refuse it. ",
		tlb.FromNanoTON(loan).String(), tlb.FromNanoTON(held).String(), tlb.FromNanoTON(total).String(),
		tlb.FromNanoTON(l.Ceiling).String())
	if suggested.Sign() <= 0 || suggested.Cmp(l.MinLoan) < 0 {
		why += "No loan above the minimum fits under it with this collateral. Lower borrow.stake and " +
			"borrow.topup_headroom"
		suggested = nil
	} else {
		why += fmt.Sprintf("Lower borrow.loan by %v GRAM, to %v GRAM, or lower borrow.stake",
			tlb.FromNanoTON(over).String(), tlb.FromNanoTON(suggested).String())
	}
	if answerRoom != nil && answerRoom.Sign() > 0 {
		why += fmt.Sprintf(". With respond: yes, also leave room for answers: a seat fee raised up to "+
			"borrow.max_seat_rate adds up to %v GRAM of collateral", tlb.FromNanoTON(answerRoom).String())
	}
	return why, suggested
}

// CheckFactor is why the treasury would refuse the signed max_factor, below config 17's, or "".
func (l *SizeLimits) CheckFactor(maxFactor uint32) string {
	if l == nil || maxFactor >= l.Factor {
		return ""
	}
	return fmt.Sprintf("borrow.max_factor_ratio of %v is below the network's max_stake_factor of %v; the "+
		"treasury refuses a stake signed with a lower factor. Set borrow.max_factor_ratio to 0",
		FactorRatio(maxFactor), FactorRatio(l.Factor))
}

// LowersBid reports whether a send lowers the loan, or the exact rate (the contract's own test, never the
// rounded rate: newFee x oldLoan < oldFee x newLoan), against one earlier request. A nil earlier fee or loan
// is nothing to lower.
func LowersBid(newLoan, newFee, oldLoan, oldFee *big.Int) bool {
	if oldLoan == nil {
		return false
	}
	if newLoan.Cmp(oldLoan) < 0 {
		return true
	}
	if oldFee == nil {
		return false
	}
	return new(big.Int).Mul(newFee, oldLoan).Cmp(new(big.Int).Mul(oldFee, newLoan)) < 0
}

// SendDeadline is the deadline a send is planned against: the close, and for a send that lowers the bid in
// limits mode also participate_since - 900 s, the start of the window in which the treasury refuses it. It
// goes through PlanSend, so the message expires by that deadline - 5 s and none is sent in its last 60 s.
func SendDeadline(close, participateSince uint32, limits, lowers bool) uint32 {
	if limits && lowers && participateSince > lastWindow && participateSince-lastWindow < close {
		return participateSince - lastWindow
	}
	return close
}
