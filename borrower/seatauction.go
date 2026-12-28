package borrower

import (
	"math/big"
	"strings"

	"github.com/xssnick/tonutils-go/tvm/cell"
)

// Everything in this file is pure. It is the borrower's side of the treasury's seat fee auction
// (request_loan_v2 in the contract's contracts/treasury.fc): what a bid costs, how it ranks, how much
// collateral it needs, and what top-up that collateral lets the loan take.

// Mode is how a pass bids, chosen on every pass from the length of get_treasury_state.
type Mode int

const (
	// ModeNone: the treasury is not one this version knows, so nothing is sent.
	ModeNone Mode = iota
	// ModeMinPayment: a treasury with 31 to 34 values, bid with request_loan as v2.5.0 does.
	ModeMinPayment
	// ModeSeat: a treasury with 35 values or more, bid with request_loan_v2.
	ModeSeat
)

func (m Mode) String() string {
	switch m {
	case ModeMinPayment:
		return "min_payment"
	case ModeSeat:
		return "seat"
	}
	return "unknown"
}

// ModeOf picks the mode from the number of values get_treasury_state returned.
func ModeOf(n int) Mode {
	switch {
	case n > poolFloorRateIndex:
		return ModeSeat
	case n >= seatFeeIndex:
		return ModeMinPayment
	}
	return ModeNone
}

// Indices of get_treasury_state added by the seat fee auction release: the smallest seat rate and the
// pool floor rate, both in nanoGRAM per GRAM lent. The governor set the pool floor rate until the treasury's
// recovery release; from it the rate follows the measured rates (see ReadBidState).
const (
	minSeatRateIndex   = 33
	poolFloorRateIndex = 34
	minPoolFloorIndex  = poolFloorRateIndex
)

// OpRequestLoanV2 is op::request_loan_v2 in the contract's contracts/imports/constants.fc.
const OpRequestLoanV2 = 0x77d54089

var (
	two32 = new(big.Int).Lsh(big.NewInt(1), 32)
	two48 = new(big.Int).Lsh(big.NewInt(1), 48)
	two80 = new(big.Int).Lsh(big.NewInt(1), 80)
	// the room of a loan is capped below what a Coins value holds, as accrual_room does
	roomCap = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 120), big.NewInt(1))
	// a seat fee rate of 1/256 per GRAM or more is refused with exit 109, in nanoGRAM per GRAM
	rateCapPerGram = big.NewInt(3_906_250)
	// the most doublings of the answer step: it bounds the step times 2^k inside int64 and limits the doubling
	maxAnswerExponent = 12
)

func ceilMulDiv(a, b, d *big.Int) *big.Int {
	n := new(big.Int).Mul(a, b)
	n.Add(n, new(big.Int).Sub(d, big.NewInt(1)))
	return n.Quo(n, d)
}

// SeatFeeFor is ceil(rate x loan / 10^9), the seat fee of a loan at a rate in nanoGRAM per GRAM. It is
// rounded up, so the fee is never below the rate it is meant to pay.
func SeatFeeFor(rate, loan *big.Int) *big.Int { return ceilMulDiv(rate, loan, oneGram) }

// lastMinutesRaise is auction::min_raise in the contract: the least a change made in the last 15 minutes before
// the close must add to the seat fee rate, in nanoGRAM per GRAM lent. It is 1 GRAM per 1,000,000 lent.
var lastMinutesRaise = big.NewInt(1000)

// KeptSeatFee is the least seat fee on a loan that does not lower the exact rate of a request with oldSeatFee on
// oldLoan: the request a change replaces. The treasury compares the exact rates, so it is rounded up.
func KeptSeatFee(oldSeatFee, oldLoan, loan *big.Int) *big.Int {
	return ceilMulDiv(oldSeatFee, loan, oldLoan)
}

// RaisedSeatFee is the least seat fee on a loan that raises the exact rate of that request by lastMinutesRaise. It
// is the treasury's own test solved for the seat fee: one fraction, rounded up once, so one nanoGRAM less fails.
func RaisedSeatFee(oldSeatFee, oldLoan, loan *big.Int) *big.Int {
	n := new(big.Int).Mul(oldSeatFee, oneGram)
	n.Add(n, new(big.Int).Mul(lastMinutesRaise, oldLoan))
	return ceilMulDiv(n, loan, new(big.Int).Mul(oldLoan, oneGram))
}

// PoolFloorFor is the pool floor of a loan, ceil(rate x loan / 10^9), as request_loan_v2 rounds it.
func PoolFloorFor(rate, loan *big.Int) *big.Int { return ceilMulDiv(rate, loan, oneGram) }

// SeatBidRate is the rate to bid: the treasury's minimum, or the configured rate when that is higher.
// lifted is true when the minimum raised a configured rate.
func SeatBidRate(rMin *big.Int, cfg SeatConfig) (rate *big.Int, lifted bool) {
	if cfg.Min {
		return new(big.Int).Set(rMin), false
	}
	if cfg.Rate.Cmp(rMin) >= 0 {
		return new(big.Int).Set(cfg.Rate), false
	}
	return new(big.Int).Set(rMin), true
}

// RateCapOK is the contract's rate cap on a bid: seat_fee x 2^48 < 2^40 x loan_amount.
func RateCapOK(seatFee, loan *big.Int) bool {
	if loan.Sign() <= 0 {
		return false
	}
	return new(big.Int).Lsh(seatFee, 48).Cmp(new(big.Int).Lsh(loan, 40)) < 0
}

// SeatRateKey is K, the rate part of request_sort_key: floor(seat_fee x 2^48 / loan).
func SeatRateKey(seatFee, loan *big.Int) *big.Int {
	k := new(big.Int).Lsh(seatFee, 48)
	return k.Quo(k, loan)
}

// SeatSortKey reproduces request_sort_key as the seat fee auction defines it. Higher sorts first;
// on an equal key the lower address goes first.
func SeatSortKey(seatFee, loan *big.Int) *big.Int {
	key := new(big.Int).Lsh(SeatRateKey(seatFee, loan), 80)
	key.Add(key, two80)
	units := new(big.Int).Rsh(loan, 40)
	if units.Sign() == 0 {
		units.SetInt64(1)
	}
	return key.Sub(key, units)
}

// PunishmentParams reads config 40 as the contract's punishment_params does: the flat fine and the
// proportional fine (out of 2^32). Without the config it is 101 GRAM and 0.
func PunishmentParams(c *cell.Cell) (flat, prop *big.Int) {
	if c == nil {
		return new(big.Int).Mul(big.NewInt(101), oneGram), new(big.Int)
	}
	s := c.MustBeginParse()
	s.MustLoadUInt(8) // misbehaviour_punishment_config_v1#01
	flat = s.MustLoadBigCoins()
	prop = new(big.Int).SetUint64(s.MustLoadUInt(32))
	severityFlat := new(big.Int).SetUint64(s.MustLoadUInt(16))
	severityProp := new(big.Int).SetUint64(s.MustLoadUInt(16))
	s.MustLoadUInt(16) // unpunishable_interval
	s.MustLoadUInt(16) // long_interval
	longFlat := new(big.Int).SetUint64(s.MustLoadUInt(16))
	longProp := new(big.Int).SetUint64(s.MustLoadUInt(16))
	flat.Mul(flat, severityFlat).Rsh(flat, 8)
	prop.Mul(prop, severityProp).Rsh(prop, 8)
	flat.Mul(flat, longFlat).Rsh(flat, 8)
	prop.Mul(prop, longProp).Rsh(prop, 8)
	return flat, prop
}

// SizeSeatRequest is the collateral S a seat bid needs and the punishment P the treasury's own figure
// says it must cover. base = m + b + F + s + H, and S is the smallest collateral with
// S >= base + flat + (L + S) x prop / 2^32 (and at least base + 1 GRAM, the punishment's floor), which
// bounds the contract's min(T, flat + floor(T x prop / 2^32)) from above, so one calculation covers
// any config 40 with prop < 2^32. The single get_max_punishment read then checks it: ok is false when
// S is short of base + P, and there is no bid.
func SizeSeatRequest(loan, pool, burn, seatFee, stake, headroom, flat, prop *big.Int,
	punishment PunishmentFunc) (collateral, maxPunishment *big.Int, ok bool) {
	if prop.Cmp(two32) >= 0 {
		return nil, nil, false
	}
	base := new(big.Int).Add(pool, burn)
	base.Add(base, seatFee).Add(base, stake).Add(base, headroom)

	// ceil(((base + flat) x 2^32 + L x prop) / (2^32 - prop))
	n := new(big.Int).Add(base, flat)
	n.Mul(n, two32)
	n.Add(n, new(big.Int).Mul(loan, prop))
	collateral = ceilMulDiv(n, big.NewInt(1), new(big.Int).Sub(two32, prop))
	if least := new(big.Int).Add(base, oneGram); collateral.Cmp(least) < 0 {
		collateral = least
	}

	maxPunishment = punishment(new(big.Int).Add(loan, collateral))
	if maxPunishment.Cmp(oneGram) < 0 {
		maxPunishment = new(big.Int).Set(oneGram)
	}
	need := new(big.Int).Add(base, maxPunishment)
	return collateral, maxPunishment, collateral.Cmp(need) >= 0
}

// AccrualRoom is accrual_room in the contract's contracts/treasury.fc (formulas 6 and 7): the most a
// loan's top-up may grow to while its collateral still covers the pool floor, the burn floor, the seat
// fee and the largest punishment on everything lent. -1 means no limit.
func AccrualRoom(loan, stake, maxStake, minPayment, seatFee, minBurn, flat, prop *big.Int) *big.Int {
	room := big.NewInt(-1)
	n := new(big.Int).Sub(stake, minBurn)
	n.Sub(n, flat).Mul(n, two32)
	n.Sub(n, new(big.Int).Mul(stake, prop))
	if n.Sign() <= 0 {
		room.SetInt64(0)
	} else {
		d := new(big.Int).Add(minPayment, seatFee)
		d.Mul(d, two32).Add(d, new(big.Int).Mul(prop, loan))
		if d.Sign() != 0 {
			q := new(big.Int).Mul(n, loan)
			q.Quo(q, d).Sub(q, loan)
			if q.Sign() < 0 {
				q.SetInt64(0)
			}
			if q.Cmp(roomCap) > 0 {
				q.Set(roomCap)
			}
			room = q
		}
	}
	if maxStake.Sign() != 0 {
		capRoom := new(big.Int).Sub(maxStake, loan)
		capRoom.Sub(capRoom, stake)
		if capRoom.Sign() < 0 {
			capRoom.SetInt64(0)
		}
		if room.Sign() < 0 || capRoom.Cmp(room) < 0 {
			room = capRoom
		}
	}
	return room
}

// TopUpRoom is A_max, the most top-up the loan can take, or nil for no limit. heldUpper is an upper
// bound on the collateral the treasury will hold (the room by collateral falls as that falls, so the
// bound makes the room larger: it is the figure that must be consented to). stakeLower is a lower bound
// on the stake, which the cap's room is measured from, because that room falls as the stake rises.
func TopUpRoom(loan, heldUpper, stakeLower, maxStake, pool, seatFee, minBurn, flat, prop *big.Int) *big.Int {
	room := AccrualRoom(loan, heldUpper, big.NewInt(0), pool, seatFee, minBurn, flat, prop)
	if maxStake.Sign() != 0 {
		capRoom := new(big.Int).Sub(maxStake, loan)
		capRoom.Sub(capRoom, stakeLower)
		if capRoom.Sign() < 0 {
			capRoom.SetInt64(0)
		}
		if room.Sign() < 0 || capRoom.Cmp(room) < 0 {
			room = capRoom
		}
	}
	if room.Sign() < 0 {
		return nil
	}
	return room
}

// SeatFeeWithTopUp is F'_max, floor(F x (L + A) / L): the seat fee the treasury charges once the loan
// takes a top-up A. 0 when F is 0, and nil (no bound) when the top-up has no limit.
func SeatFeeWithTopUp(seatFee, loan, topUp *big.Int) *big.Int {
	return SeatFeeWithTopUpFor(false, seatFee, loan, topUp)
}

// SeatFeeWithTopUpFor is SeatFeeWithTopUp for a mode. With the loan size limits the treasury charges no seat
// fee on the top-up, so a loan pays F whatever the top-up is, also when the top-up is unknown.
func SeatFeeWithTopUpFor(limits bool, seatFee, loan, topUp *big.Int) *big.Int {
	if limits {
		return new(big.Int).Set(seatFee)
	}
	if seatFee.Sign() == 0 {
		return new(big.Int)
	}
	if topUp == nil {
		return nil
	}
	f := new(big.Int).Add(loan, topUp)
	f.Mul(f, seatFee)
	return f.Quo(f, loan)
}

// SeatRankOf ranks a request as the treasury stores it: by its seat fee per GRAM of loan.
func SeatRankOf(address *big.Int, r Request) RankedRequest {
	return RankedRequest{Address: address, Key: SeatSortKey(r.SeatFee, r.LoanAmount)}
}

// SeatAnswer is the seat fee that outranks the highest outranking request the cap can beat, or nil when
// there is none. current is our standing seat fee, which an answer never lowers. k is the number of
// answers already sent this round: the step is delta x 2^k, so two borrowers cannot spend their answers
// on small steps and the one willing to pay more ends on top. least is the least fee the treasury takes: the
// fee at its minimum rate, or in the last 15 minutes before the close the standing rate raised by the step.
// There is no answer when it is above fCap, the fee at max_seat_rate.
func SeatAnswer(current, loan, least, fCap, delta *big.Int, k int, outranking []RankedRequest) *big.Int {
	var bestK *big.Int
	var bestNeed *big.Int
	for _, r := range outranking {
		kr := new(big.Int).Rsh(r.Key, 80)
		need := ceilMulDiv(new(big.Int).Add(kr, big.NewInt(1)), loan, two48)
		if need.Cmp(fCap) > 0 || !RateCapOK(need, loan) {
			continue
		}
		if bestK == nil || kr.Cmp(bestK) > 0 {
			bestK, bestNeed = kr, need
		}
	}
	if bestK == nil {
		return nil
	}
	if k > maxAnswerExponent {
		k = maxAnswerExponent
	}
	step := new(big.Int).Lsh(delta, uint(k))
	f1 := new(big.Int).Add(bestNeed, ceilMulDiv(step, loan, oneGram))
	if f1.Cmp(least) < 0 {
		f1.Set(least)
	}
	if f1.Cmp(fCap) > 0 {
		f1.Set(fCap)
	}
	if f1.Cmp(least) < 0 || f1.Cmp(current) <= 0 || !RateCapOK(f1, loan) {
		return nil
	}
	return f1
}

// requestLoanV2SeatFee reads the seat fee of a request_loan_v2 body to the treasury for this round, and
// reports false for any other body, including the old request_loan.
func requestLoanV2SeatFee(body *cell.Cell, round uint32) (*big.Int, bool) {
	if body == nil {
		return nil, false
	}
	s, err := body.BeginParse()
	if err != nil {
		return nil, false
	}
	op, err := s.LoadUInt(32)
	if err != nil || op != OpRequestLoanV2 {
		return nil, false
	}
	if _, err = s.LoadUInt(64); err != nil {
		return nil, false
	}
	since, err := s.LoadUInt(32)
	if err != nil || uint32(since) != round {
		return nil, false
	}
	if _, err = s.LoadBigCoins(); err != nil { // loan
		return nil, false
	}
	fee, err := s.LoadBigCoins()
	if err != nil {
		return nil, false
	}
	return fee, true
}

// RateString renders a rate in nanoGRAM per GRAM lent as GRAM per 1,000,000 lent, the unit of the config
// and the logs: 586000 is "586", 50000 is "50", 585938 is "585.938".
func RateString(perGram *big.Int) string {
	s := new(big.Rat).SetFrac(perGram, big.NewInt(1000)).FloatString(3)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

// RateOf is the seat fee rate of a fee on a loan in the unit of the config, whole nanoGRAM per GRAM lent,
// rounded down. It is for the logs and for the comparison with max_seat_rate, where the nanoGRAM that rounding a
// fee up adds must not count. The treasury's own rules are always tested on the exact fee.
func RateOf(seatFee, loan *big.Int) *big.Int {
	r := new(big.Int).Mul(seatFee, oneGram)
	return r.Quo(r, loan)
}
