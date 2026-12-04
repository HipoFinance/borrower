package borrower

import (
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"testing"

	"github.com/xssnick/tonutils-go/ton"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

func TestSeatFeeIsReadFromIndex31AndZeroBefore(t *testing.T) {
	if f := loadSeatFee(treasuryStateOf(31)); f.Sign() != 0 {
		t.Errorf("a 31-value tuple has no seat fee, got %v", f)
	}
	values := make([]any, 32)
	for i := range values {
		values[i] = big.NewInt(0)
	}
	values[seatFeeIndex] = big.NewInt(20_000_000_000)
	if f := loadSeatFee(ton.NewExecutionResult(values)); f.Cmp(gram(t, "20")) != 0 {
		t.Errorf("seat fee = %v, want 20 GRAM", f)
	}
}

// Expected values captured from v2.4.0 (62d14eb) before the seat fee change, for the fixture's
// neutral figures (a 1,500,000 GRAM loan at a min_payment of 900) with an empty new_stake_msg, sized and
// valued at a flat punishment of 101 GRAM.
func TestWithNoSeatFeeTheRequestIsWhatV240Builds(t *testing.T) {
	body := RequestBody(42, 1790000000, gram(t, "1500000"), gram(t, "900"), gram(t, "3000000"),
		nil, newEmptyCell())
	if got := hex.EncodeToString(body.Hash()); got != "cf13b9bb6c1037b6d68b1a772023790f653fb4cb94e30d8c782dfaf7c2fe07a2" {
		t.Errorf("body hash = %v", got)
	}
	flat := func(*big.Int) *big.Int { return gram(t, "101") }
	for _, c := range []struct {
		borrowerFee uint16
		collateral  string
		value       string
	}{{0, "1001000000000", "1006724347680"}, {32767, "1002000000000", "1007724347680"}} {
		collateral, _ := SizeRequest(gram(t, "1500000"), gram(t, "900"), big.NewInt(0), big.NewInt(0),
			c.borrowerFee, flat)
		if collateral.String() != c.collateral {
			t.Errorf("fee %v: collateral = %v, want %v", c.borrowerFee, collateral, c.collateral)
		}
		value := RequestValue(gram(t, "101"), gram(t, "0.724347680"), gram(t, "900"), gram(t, "5"),
			big.NewInt(0), c.borrowerFee)
		if value.String() != c.value {
			t.Errorf("fee %v: value = %v, want %v", c.borrowerFee, value, c.value)
		}
	}
}

func TestSeatFeeAddsExactlyItselfToCollateralAndValue(t *testing.T) {
	flat := func(*big.Int) *big.Int { return gram(t, "101") }
	loan, minPayment, fee := gram(t, "1500000"), gram(t, "900"), gram(t, "20")
	without, _ := SizeRequest(loan, minPayment, big.NewInt(0), big.NewInt(0), 32767, flat)
	with, _ := SizeRequest(loan, minPayment, big.NewInt(0), fee, 32767, flat)
	if d := new(big.Int).Sub(with, without); d.Cmp(fee) != 0 {
		t.Errorf("collateral grew by %v, want %v", d, fee)
	}
	v0 := RequestValue(gram(t, "101"), gram(t, "1"), minPayment, gram(t, "5"), big.NewInt(0), 0)
	v1 := RequestValue(gram(t, "101"), gram(t, "1"), minPayment, gram(t, "5"), fee, 0)
	if d := new(big.Int).Sub(v1, v0); d.Cmp(fee) != 0 {
		t.Errorf("value grew by %v, want %v", d, fee)
	}
}

// The fixture is the contract wrapper's own request_loan builder: bodies must be equal bit for bit.
func TestRequestBodyEqualsTheContractWrapperFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/request_loan_bodies.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name        string  `json:"name"`
			QueryID     string  `json:"query_id"`
			RoundSince  uint32  `json:"round_since"`
			Loan        string  `json:"loan"`
			MinPayment  string  `json:"min_payment"`
			MaxStake    string  `json:"max_stake"`
			SeatFee     *string `json:"seat_fee"`
			NewStakeMsg string  `json:"new_stake_msg_boc_hex"`
			BodyHash    string  `json:"body_hash_hex"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("no fixture cases")
	}
	num := func(s string) *big.Int {
		n, ok := new(big.Int).SetString(s, 10)
		if !ok {
			t.Fatalf("bad number %q", s)
		}
		return n
	}
	for _, c := range fixture.Cases {
		boc, err := hex.DecodeString(c.NewStakeMsg)
		if err != nil {
			t.Fatal(err)
		}
		msg, err := cell.FromBOC(boc)
		if err != nil {
			t.Fatal(err)
		}
		var fee *big.Int
		if c.SeatFee != nil {
			fee = num(*c.SeatFee)
		}
		body := RequestBody(num(c.QueryID).Uint64(), c.RoundSince, num(c.Loan), num(c.MinPayment),
			num(c.MaxStake), fee, msg)
		if got := hex.EncodeToString(body.Hash()); got != c.BodyHash {
			t.Errorf("%s: body hash %v, want %v", c.Name, got, c.BodyHash)
		}
	}
}

func TestLoadRequestReadsWithAndWithoutTheStoredSeatFee(t *testing.T) {
	build := func(fee *big.Int) *cell.Cell {
		b := cell.BeginCell().MustStoreBigCoins(gram(t, "651")).MustStoreUInt(1799, 16).
			MustStoreBigCoins(gram(t, "1000000")).MustStoreBigCoins(gram(t, "5")).
			MustStoreBigCoins(gram(t, "753")).MustStoreUInt(32767, 16).MustStoreBigCoins(gram(t, "3000000"))
		if fee != nil {
			b.MustStoreBigCoins(fee)
		}
		return b.MustStoreRef(cell.BeginCell().EndCell()).EndCell()
	}
	if r := LoadRequest(build(nil)); r.SeatFee.Sign() != 0 || r.MaxStake.Cmp(gram(t, "3000000")) != 0 {
		t.Errorf("a request without the fee misread: %+v", r)
	}
	r := LoadRequest(build(gram(t, "20")))
	if r.SeatFee.Cmp(gram(t, "20")) != 0 || r.MaxStake.Cmp(gram(t, "3000000")) != 0 || r.NewStakeMsg == nil {
		t.Errorf("a request with the fee misread: %+v", r)
	}
}

// The operator opts in: with no borrow.max_seat_fee no seat fee is accepted, and a fee above the setting
// stops the send; at or under it, it goes.
func TestMaxSeatFeeIsTheOperatorsConsent(t *testing.T) {
	if got := maxSeatFeeOf(Borrow{}); got.Sign() != 0 {
		t.Fatalf("unset max_seat_fee = %v, want 0", got)
	}
	if got := maxSeatFeeOf(Borrow{MaxSeatFee: "25"}); got.Cmp(gram(t, "25")) != 0 {
		t.Fatalf("max_seat_fee 25 = %v", got)
	}
	if why := SeatFeeRefusal(big.NewInt(0), big.NewInt(0)); why != "" {
		t.Errorf("a fee of 0 with nothing set is sent: %v", why)
	}
	if why := SeatFeeRefusal(gram(t, "20"), big.NewInt(0)); why == "" {
		t.Error("a fee of 20 with nothing set must not be sent")
	}
	if why := SeatFeeRefusal(gram(t, "20"), gram(t, "20")); why != "" {
		t.Errorf("a fee equal to the setting is sent: %v", why)
	}
	if why := SeatFeeRefusal(gram(t, "20"), gram(t, "19.999999999")); why == "" {
		t.Error("a fee 1 nanoGRAM above the setting must not be sent")
	}
}
