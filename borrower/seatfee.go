package borrower

import (
	"fmt"
	"math/big"

	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/ton"
)

// seatFeeIndex is where get_treasury_state returns the seat fee, in nanoGRAM, appended after
// stake_cap_floor. A treasury before the seat fee release returns 31 values and has no such index.
const seatFeeIndex = 31

// loadSeatFee reads the seat fee from get_treasury_state's result: 0 on a treasury that predates it,
// which charges none and expects none in the request.
func loadSeatFee(state *ton.ExecutionResult) *big.Int {
	if len(state.AsTuple()) <= seatFeeIndex {
		return new(big.Int)
	}
	return new(big.Int).Set(state.MustInt(seatFeeIndex))
}

// maxSeatFeeOf is borrow.max_seat_fee in nanoGRAM: 0 when it is empty, which accepts no seat fee.
func maxSeatFeeOf(config Borrow) *big.Int {
	if config.MaxSeatFee == "" {
		return big.NewInt(0)
	}
	c, err := tlb.FromTON(config.MaxSeatFee)
	if err != nil || c.Nano().Sign() < 0 {
		panic("Error, invalid max seat fee")
	}
	return c.Nano()
}

// SeatFeeRefusal is why nothing is sent when the treasury's seat fee is above what the operator accepts,
// or "" when it is not.
func SeatFeeRefusal(seatFee, maxSeatFee *big.Int) string {
	if seatFee == nil || seatFee.Cmp(maxSeatFee) <= 0 {
		return ""
	}
	return fmt.Sprintf("The treasury charges a seat fee of %v GRAM per loan, above borrow.max_seat_fee (%v GRAM). "+
		"Nothing is sent. Set borrow.max_seat_fee to the most you agree to pay per loan to bid again",
		tlb.FromNanoTON(seatFee).String(), tlb.FromNanoTON(maxSeatFee).String())
}

// seatFeeNote names the seat fee as a possible cause of a refusal, or "" at fee 0. Refusals are not
// decoded, and the fee is re-read every pass, so a fee raised between two passes shows up here.
func seatFeeNote(seatFee *big.Int) string {
	if seatFee.Sign() == 0 {
		return ""
	}
	return "; the treasury's seat fee (" + tlb.FromNanoTON(seatFee).String() + " GRAM, read on every pass) may have changed " +
		"since the request was sent"
}
