package borrower

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/ton"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

func num(t *testing.T, s string) *big.Int {
	t.Helper()
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		t.Fatalf("bad number %q", s)
	}
	return n
}

func bi(n int64) *big.Int { return big.NewInt(n) }

// A get_treasury_state result of n values. Index 7 is nil (no rounds), the seat auction's two values are
// the starting rates, and everything else is 0.
func seatStateOf(n int) *ton.ExecutionResult {
	values := make([]any, n)
	for i := range values {
		values[i] = bi(0)
	}
	values[7] = nil
	if n > poolFloorRateIndex {
		values[minSeatRateIndex] = bi(50000)
		values[poolFloorRateIndex] = bi(585938)
	}
	return ton.NewExecutionResult(values)
}

func with(state *ton.ExecutionResult, set map[int]any) *ton.ExecutionResult {
	values := append([]any(nil), state.AsTuple()...)
	for i, v := range set {
		values[i] = v
	}
	return ton.NewExecutionResult(values)
}

func TestModeOfLength(t *testing.T) {
	for _, c := range []struct {
		n    int
		want Mode
	}{{30, ModeNone}, {31, ModeMinPayment}, {33, ModeMinPayment}, {34, ModeMinPayment}, {35, ModeSeat},
		{36, ModeSeat}} {
		if got := ModeOf(c.n); got != c.want {
			t.Errorf("ModeOf(%d) = %v, want %v", c.n, got, c.want)
		}
		b := ReadBidState(seatStateOf(c.n))
		if b.Mode != c.want {
			t.Errorf("ReadBidState of %d values: mode %v, want %v", c.n, b.Mode, c.want)
		}
		if (c.want == ModeNone) != (b.NoBid != "") {
			t.Errorf("%d values: NoBid = %q", c.n, b.NoBid)
		}
	}
	// A treasury of the seat kind that still means a flat fee or an efficiency floor gets no bid.
	for _, i := range []int{28, 31} {
		for _, n := range []int{35, 36} {
			b := ReadBidState(with(seatStateOf(n), map[int]any{i: bi(1)}))
			if b.Mode != ModeSeat || b.NoBid == "" {
				t.Errorf("%d values with index %d non-zero: mode %v, NoBid %q, want seat mode and no bid", n, i, b.Mode,
					b.NoBid)
			}
		}
	}
	if b := ReadBidState(seatStateOf(35)); b.NoBid != "" || b.MinSeatRate.Cmp(bi(50000)) != 0 ||
		b.PoolFloorRate.Cmp(bi(585938)) != 0 {
		t.Errorf("a clean 35-value state: %+v", b)
	}
}

func TestBidStateValidatesRates(t *testing.T) {
	cases := []struct {
		name string
		set  map[int]any
		bid  bool
	}{
		{"both at the starting rates", nil, true},
		{"r_min at its limit", map[int]any{33: bi(1000000)}, true},
		{"r_min above 1,000,000", map[int]any{33: bi(1000001)}, false},
		{"r_min negative", map[int]any{33: bi(-1)}, false},
		{"r_pool at 2^24 - 1", map[int]any{34: bi(1<<24 - 1)}, true},
		{"r_pool at 2^24", map[int]any{34: bi(1 << 24)}, false},
		{"r_min is a cell", map[int]any{33: cell.BeginCell().EndCell()}, false},
		{"r_min is nil", map[int]any{33: nil}, false},
		{"r_pool is a cell", map[int]any{34: cell.BeginCell().EndCell()}, false},
		{"r_pool is a tuple", map[int]any{34: []any{bi(1)}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := ReadBidState(with(seatStateOf(35), c.set))
			if b.Mode != ModeSeat {
				t.Fatalf("mode %v", b.Mode)
			}
			if c.bid != (b.NoBid == "") {
				t.Errorf("NoBid = %q, want a bid: %v", b.NoBid, c.bid)
			}
		})
	}
	// The same bad values on a treasury of 33 values are not read at all.
	if b := ReadBidState(with(seatStateOf(33), map[int]any{})); b.NoBid != "" {
		t.Errorf("33 values: %q", b.NoBid)
	}
}

// Process reads only the list of rounds. The tuple here holds a cell or nil at every index but 7, so a
// read of any other index as a number fails; and the rule that Process calls loadParticipations and no
// other state reader is checked on the source.
func TestProcessReadsOnlyIndex7(t *testing.T) {
	dict := cell.NewDict(32)
	if err := dict.SetIntKey(bi(1790000000), cell.BeginCell().MustStoreUInt(1, 8).EndCell()); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{33, 35} {
		values := make([]any, n)
		for i := range values {
			if i%2 == 0 {
				values[i] = cell.BeginCell().MustStoreUInt(uint64(i), 8).EndCell()
			}
		}
		values[7] = dict.AsCell()
		state := ton.NewExecutionResult(values)
		got, err := participationsOf(state)
		if err != nil {
			t.Fatalf("%d values: %v", n, err)
		}
		all, err := got.LoadAll()
		if err != nil || len(all) != 1 {
			t.Errorf("%d values: %v rounds, %v", n, len(all), err)
		}
		// The poison works: the bidding reader trips on it.
		func() {
			defer func() {
				if recover() == nil && ReadBidState(state).NoBid == "" {
					t.Errorf("%d values: the bidding reader read the poisoned tuple without noticing", n)
				}
			}()
			ReadBidState(state)
		}()
	}
	// And with no rounds, index 7 is nil.
	if p, err := participationsOf(seatStateOf(35)); p != nil || err != nil {
		t.Errorf("no rounds: %v %v", p, err)
	}

	file, err := parser.ParseFile(token.NewFileSet(), "process.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	called := map[string]bool{}
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == "Process" {
			ast.Inspect(f.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if id, ok := c.Fun.(*ast.Ident); ok {
						called[id.Name] = true
					}
				}
				return true
			})
		}
	}
	if !called["loadParticipations"] {
		t.Error("Process does not call loadParticipations")
	}
	for _, name := range []string{"loadBidState", "ReadBidState", "runTreasuryState", "loadAuctionFloors", "loadSeatFee",
		"loadTreasuryState", "intAt"} {
		if called[name] {
			t.Errorf("Process calls %v, which reads more of get_treasury_state than index 7", name)
		}
	}
}

type fixtureCase struct {
	Name        string  `json:"name"`
	QueryID     string  `json:"query_id"`
	RoundSince  uint32  `json:"round_since"`
	Loan        string  `json:"loan"`
	MinPayment  string  `json:"min_payment"`
	MaxStake    string  `json:"max_stake"`
	SeatFee     *string `json:"seat_fee"`
	NewStakeMsg string  `json:"new_stake_msg_boc_hex"`
	BodyHash    string  `json:"body_hash_hex"`
}

func readFixture(t *testing.T, file string) []fixtureCase {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []fixtureCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("no fixture cases")
	}
	return f.Cases
}

func stakeMsgOf(t *testing.T, bocHex string) *cell.Cell {
	t.Helper()
	boc, err := hex.DecodeString(bocHex)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := cell.FromBOC(boc)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

// A 33-value state goes through the mode dispatch and builds the request_loan bodies of the contract
// wrapper's fixture, hash for hash: the seat fee comes from index 31 as v2.5.0 read it.
func TestMinPaymentModeIsV250(t *testing.T) {
	for _, c := range readFixture(t, "testdata/request_loan_bodies.json") {
		fee := bi(0)
		if c.SeatFee != nil {
			fee = num(t, *c.SeatFee)
		}
		state := with(seatStateOf(33), map[int]any{31: fee})
		bid := ReadBidState(state)
		if bid.Mode != ModeMinPayment || bid.NoBid != "" || bid.SeatFee.Cmp(fee) != 0 {
			t.Fatalf("%v: mode %v, NoBid %q, seat fee %v", c.Name, bid.Mode, bid.NoBid, bid.SeatFee)
		}
		body := RequestBody(num(t, c.QueryID).Uint64(), c.RoundSince, num(t, c.Loan), num(t, c.MinPayment),
			num(t, c.MaxStake), bid.SeatFee, stakeMsgOf(t, c.NewStakeMsg))
		if got := hex.EncodeToString(body.Hash()); got != c.BodyHash {
			t.Errorf("%s: body hash %v, want %v", c.Name, got, c.BodyHash)
		}
		if op := body.MustBeginParse().MustLoadUInt(32); op != OpRequestLoan {
			t.Errorf("%s: op %x, min_payment mode must send request_loan", c.Name, op)
		}
	}
}

func TestRequestBodyV2EqualsTheContractWrapperFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/request_loan_v2_bodies.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []struct {
			Name        string `json:"name"`
			QueryID     string `json:"query_id"`
			RoundSince  uint32 `json:"round_since"`
			Loan        string `json:"loan"`
			SeatFee     string `json:"seat_fee"`
			MaxStake    string `json:"max_stake"`
			NewStakeMsg string `json:"new_stake_msg_boc_hex"`
			BodyHash    string `json:"body_hash_hex"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("no fixture cases")
	}
	for _, c := range f.Cases {
		body := RequestBodyV2(num(t, c.QueryID).Uint64(), c.RoundSince, num(t, c.Loan), num(t, c.SeatFee),
			num(t, c.MaxStake), stakeMsgOf(t, c.NewStakeMsg))
		if got := hex.EncodeToString(body.Hash()); got != c.BodyHash {
			t.Errorf("%s: body hash %v, want %v", c.Name, got, c.BodyHash)
		}
		if op := body.MustBeginParse().MustLoadUInt(32); op != OpRequestLoanV2 {
			t.Errorf("%s: op %x", c.Name, op)
		}
	}
}

func TestSeatFeeAndPoolFloorRoundUp(t *testing.T) {
	rate := bi(585938)
	min := bi(50000)
	for _, loan := range []*big.Int{gram(t, "1000000"), gram(t, "1500000"), num(t, "1234567891011"), num(t, "999999999999999"),
		bi(1), gram(t, "3")} {
		for _, r := range []*big.Int{min, rate, bi(0), bi(1)} {
			for name, f := range map[string]func(r, l *big.Int) *big.Int{"seat fee": SeatFeeFor, "pool floor": PoolFloorFor} {
				got := f(r, loan)
				exact := new(big.Int).Mul(r, loan)
				if new(big.Int).Mul(got, oneGram).Cmp(exact) < 0 {
					t.Errorf("%v of rate %v on %v = %v, below the exact figure", name, r, loan, got)
				}
				if got.Sign() > 0 {
					below := new(big.Int).Mul(new(big.Int).Sub(got, bi(1)), oneGram)
					if below.Cmp(exact) >= 0 {
						t.Errorf("%v of rate %v on %v = %v, one nanoGRAM too many", name, r, loan, got)
					}
				}
			}
		}
	}
	if got := SeatFeeFor(min, gram(t, "1000000")); got.Cmp(gram(t, "50")) != 0 {
		t.Errorf("50 per million on 1,000,000 GRAM = %v, want 50 GRAM", got)
	}
	if got := PoolFloorFor(rate, gram(t, "1000000")); got.Cmp(num(t, "585938000000")) != 0 {
		t.Errorf("pool floor = %v", got)
	}
}

func testSeatInputs(t *testing.T) SeatInputs {
	return SeatInputs{
		Loan: gram(t, "1000000"), Stake: bi(0), MaxStake: bi(0), Posted: bi(0), Slack: num(t, "70000000"),
		RMin: bi(50000), RPool: bi(585938), BorrowerFee: 32767, Flat: gram(t, "101"), Prop: bi(0),
		MaxSeatFee: bi(0),
		Cfg: SeatConfig{Min: true, MaxRate: bi(100000), MaxPoolRate: bi(586000), Step: bi(1000),
			Headroom: bi(0)},
		Punishment: func(*big.Int) *big.Int { return gram(t, "101") },
	}
}

// P(T) exactly as the contract computes it, which the closed form must stay above.
func contractPunishment(flat, prop *big.Int) PunishmentFunc {
	return func(stake *big.Int) *big.Int {
		v := new(big.Int).Mul(stake, prop)
		v.Rsh(v, 32).Add(v, flat)
		if v.Cmp(stake) > 0 {
			return stake
		}
		return v
	}
}

func TestSeatCollateralCoversWhatTheTreasuryChecks(t *testing.T) {
	in := testSeatInputs(t)
	in.Stake, in.Cfg.Headroom = gram(t, "5"), gram(t, "2")
	terms, why := PlanSeatTerms(in)
	if why != "" {
		t.Fatal(why)
	}
	b := SizeSeatBid(in, terms, terms.FBid)
	if !b.OK {
		t.Fatal(b.Refusal)
	}
	// A flat 101 GRAM punishment: the collateral is exactly what the treasury checks plus the own stake and headroom.
	checked := new(big.Int).Add(terms.Pool, terms.Burn)
	checked.Add(checked, terms.FBid).Add(checked, b.Punishment)
	if d := new(big.Int).Sub(b.Collateral, checked); d.Cmp(gram(t, "7")) != 0 {
		t.Errorf("S - (m + b + F + P) = %v, want s + H = 7 GRAM", d)
	}
	if b.Punishment.Cmp(gram(t, "101")) != 0 {
		t.Errorf("P = %v", b.Punishment)
	}

	// A proportional fine: the bid is sent and the collateral covers m + b + F + P(L + S).
	for _, prop := range []int64{42949672, 429496729} { // about 1% and 10% of 2^32
		in := testSeatInputs(t)
		in.Prop = bi(prop)
		in.Punishment = contractPunishment(in.Flat, in.Prop)
		terms, why := PlanSeatTerms(in)
		if why != "" {
			t.Fatal(why)
		}
		b := SizeSeatBid(in, terms, terms.FBid)
		if !b.OK {
			t.Fatalf("f = %v: %v", prop, b.Refusal)
		}
		p := in.Punishment(new(big.Int).Add(in.Loan, b.Collateral))
		need := new(big.Int).Add(terms.Pool, terms.Burn)
		need.Add(need, terms.FBid).Add(need, p)
		if b.Collateral.Cmp(need) < 0 {
			t.Errorf("f = %v: S = %v is below m + b + F + P(L + S) = %v", prop, b.Collateral, need)
		}
		// and it is the smallest such S, give or take the few nanoGRAM the rounding adds
		over := new(big.Int).Sub(b.Collateral, need)
		if over.Cmp(bi(1000)) > 0 {
			t.Errorf("f = %v: S is %v nanoGRAM over what is needed", prop, over)
		}
	}

	// A get_max_punishment read above the closed form gives no bid.
	in = testSeatInputs(t)
	in.Punishment = func(*big.Int) *big.Int { return gram(t, "5000") }
	terms, _ = PlanSeatTerms(in)
	if b := SizeSeatBid(in, terms, terms.FBid); b.OK {
		t.Error("a punishment read above the closed form still gave a bid")
	}
	// The punishment is floored at 1 GRAM, as the borrower always has.
	in.Punishment = func(*big.Int) *big.Int { return bi(0) }
	if b := SizeSeatBid(in, terms, terms.FBid); !b.OK || b.Punishment.Cmp(oneGram) != 0 {
		t.Errorf("a zero read: %+v", b)
	}
}

func TestMaxSeatRateIsTheOperatorsConsent(t *testing.T) {
	// Unset sends nothing, also at a minimum of 0.
	for _, rmin := range []int64{0, 50000} {
		in := testSeatInputs(t)
		in.RMin, in.Cfg.MaxRate = bi(rmin), nil
		if _, why := PlanSeatTerms(in); why == "" || !strings.Contains(why, "max_seat_rate") {
			t.Errorf("r_min %v, max_seat_rate unset: %q", rmin, why)
		}
	}
	in := testSeatInputs(t)
	in.Cfg.MaxRate = bi(50000)
	if terms, why := PlanSeatTerms(in); why != "" || terms.FBid.Cmp(terms.FCap) != 0 {
		t.Errorf("r_max = r_min: %q %+v", why, terms)
	}
	in.RMin = bi(50001)
	if _, why := PlanSeatTerms(in); why == "" || !strings.Contains(why, "max_seat_rate") {
		t.Errorf("r_min one above r_max: %q", why)
	}
	// A fixed rate above the minimum is the bid, while it is within the cap.
	in = testSeatInputs(t)
	in.Cfg.Min, in.Cfg.Rate = false, bi(70000)
	if terms, why := PlanSeatTerms(in); why != "" || terms.FBid.Cmp(gram(t, "70")) != 0 || terms.Lifted {
		t.Errorf("fixed 70: %q %+v", why, terms)
	}
	// A fixed rate below a raised minimum bids the minimum while the cap covers it (decided answer 3).
	in.Cfg.Rate, in.RMin = bi(40000), bi(55000)
	if terms, why := PlanSeatTerms(in); why != "" || terms.FBid.Cmp(gram(t, "55")) != 0 || !terms.Lifted {
		t.Errorf("fixed 40 under a minimum of 55: %q %+v", why, terms)
	}
	in.Cfg.MaxRate = bi(54000)
	if _, why := PlanSeatTerms(in); why == "" {
		t.Error("a minimum above max_seat_rate was bid")
	}

	// An answer above F_cap is not sent: it is clamped to F_cap, and an outranker it cannot beat is left.
	loan := gram(t, "1000000")
	fMin, fCap := gram(t, "50"), gram(t, "60")
	rival := func(fee string) []RankedRequest {
		return []RankedRequest{{Address: bi(1), Key: SeatSortKey(gram(t, fee), loan)}}
	}
	if got := SeatAnswer(fMin, loan, fMin, fCap, bi(1000), 0, rival("59.5")); got == nil || got.Cmp(fCap) != 0 {
		t.Errorf("an answer past the cap = %v, want F_cap", got)
	}
	if got := SeatAnswer(fMin, loan, fMin, fCap, bi(1000), 0, rival("60")); got != nil {
		t.Errorf("an outranker at F_cap was answered with %v", got)
	}
	if got := SeatAnswer(fMin, loan, fMin, fCap, bi(1000), 0, rival("61")); got != nil {
		t.Errorf("an outranker above F_cap was answered with %v", got)
	}
}

func TestMaxPoolFloorRateIsTheOperatorsConsent(t *testing.T) {
	cfg, err := LoadSeatConfig(Borrow{MaxSeatRate: "100"})
	if err != nil {
		t.Fatal(err)
	}
	in := testSeatInputs(t)
	in.Cfg = cfg
	// The governor's 570 on the treasury before the recovery release, the measured 615 after it, and three of
	// the largest rises in a row from there (615 x 1.25^3 = 1,201) all bid with the default.
	for _, rate := range []int64{570000, 585938, 615000, 1201172, 1250000} {
		in.RPool = bi(rate)
		if _, why := PlanSeatTerms(in); why != "" {
			t.Errorf("%v with the default: %q", rate, why)
		}
	}
	in.RPool = bi(1250001)
	_, why := PlanSeatTerms(in)
	if why == "" || !strings.Contains(why, "max_pool_floor_rate") {
		t.Errorf("1,250,001 with the default: %q, want a refusal naming max_pool_floor_rate", why)
	}
	// The log names the treasury's rate, in the config's unit.
	if !strings.Contains(why, "1250.001") {
		t.Errorf("the refusal does not name the treasury's rate: %q", why)
	}
	cfg, _ = LoadSeatConfig(Borrow{MaxSeatRate: "100", MaxPoolFloorRate: "1300"})
	in.Cfg = cfg
	if _, why := PlanSeatTerms(in); why != "" {
		t.Errorf("a raised setting: %q", why)
	}
	// An operator's own setting still binds: 586, the old default written out, stops at the measured 615.
	cfg, _ = LoadSeatConfig(Borrow{MaxSeatRate: "100", MaxPoolFloorRate: "586"})
	in.Cfg, in.RPool = cfg, bi(615000)
	if _, why := PlanSeatTerms(in); why == "" {
		t.Error("615 bid with max_pool_floor_rate 586")
	}
}

// The top-up figures of a 1,000,000 GRAM loan at the starting rates, from the contract's reference
// accrualRoom (tests/SeatAuction.spec.ts) with a request fee slack of 0.07 GRAM.
func TestTopUpConsent(t *testing.T) {
	// s = 1,000 GRAM, no cap, max_seat_fee 50: nothing is sent, and the log shows A_max and F'_max.
	in := testSeatInputs(t)
	in.Stake = gram(t, "1000")
	in.MaxSeatFee = gram(t, "50")
	terms, why := PlanSeatTerms(in)
	if why != "" {
		t.Fatal(why)
	}
	b := SizeSeatBid(in, terms, terms.FBid)
	if !b.OK || b.Collateral.Cmp(num(t, "1737938000000")) != 0 {
		t.Fatalf("collateral %v %v", b.Collateral, b.Refusal)
	}
	if b.TopUp.Cmp(num(t, "1572590409756925")) != 0 || b.FeeWithTopUp.Cmp(num(t, "128629520487")) != 0 {
		t.Errorf("A_max %v, F'_max %v", b.TopUp, b.FeeWithTopUp)
	}
	if b.Consent == "" || !strings.Contains(b.Consent, "1572590.409756925") || !strings.Contains(b.Consent, "128.629520487") {
		t.Errorf("consent refusal %q, want it to show A_max and F'_max", b.Consent)
	}
	lines := strings.Join(describeSeatBid(in, terms, b), "\n")
	if !strings.Contains(lines, "1572590.409756925") || !strings.Contains(lines, "128.629520487") {
		t.Errorf("the dry run does not print A_max and F'_max:\n%v", lines)
	}
	// At or above F'_max it sends; one nanoGRAM below it does not.
	in.MaxSeatFee = num(t, "128629520487")
	if b := SizeSeatBid(in, terms, terms.FBid); b.Consent != "" {
		t.Errorf("max_seat_fee at F'_max: %q", b.Consent)
	}
	in.MaxSeatFee = num(t, "128629520486")
	if b := SizeSeatBid(in, terms, terms.FBid); b.Consent == "" {
		t.Error("max_seat_fee one nanoGRAM below F'_max was accepted")
	}
	// Headroom buys top-up the same way.
	in = testSeatInputs(t)
	in.Cfg.Headroom = gram(t, "1000")
	if b := SizeSeatBid(in, terms, terms.FBid); b.Consent == "" {
		t.Error("topup_headroom with max_seat_fee unset was accepted")
	}

	// A request posted with s = 1,000 GRAM, then stake set to 0, and an answer due: nothing is sent while
	// F'_max on the posted collateral is above max_seat_fee.
	in = testSeatInputs(t)
	in.Posted = num(t, "1737938000000")
	in.MaxSeatFee = gram(t, "50")
	b = SizeSeatBid(in, terms, terms.FBid)
	if !b.OK || b.Collateral.Cmp(num(t, "737938000000")) != 0 {
		t.Fatalf("collateral without stake: %v", b.Collateral)
	}
	if b.Consent == "" || !strings.Contains(b.Consent, "already posted") ||
		b.FeeWithTopUp.Cmp(num(t, "128629520487")) != 0 {
		t.Errorf("posted collateral: F'_max %v, %q", b.FeeWithTopUp, b.Consent)
	}
	in.MaxSeatFee = num(t, "128629520487")
	if b := SizeSeatBid(in, terms, terms.FBid); b.Consent != "" {
		t.Errorf("posted collateral with max_seat_fee at F'_max: %q", b.Consent)
	}

	// With s = H = 0, nothing posted and max_seat_fee unset, the bid is sent; only the fee slack buys top-up.
	in = testSeatInputs(t)
	b = SizeSeatBid(in, terms, terms.FBid)
	if !b.OK || b.Consent != "" {
		t.Errorf("minimum collateral: %+v", b)
	}
	if b.TopUp.Cmp(num(t, "110073623529")) != 0 {
		t.Errorf("the slack's top-up is %v, want 110,073,623,529 from the contract's formula", b.TopUp)
	}
}

type seatVectors struct {
	SortKeys []struct {
		SeatFee string `json:"seat_fee"`
		Loan    string `json:"loan"`
		Key     string `json:"key"`
	} `json:"sortKeys"`
	Rooms []struct {
		Punishment int    `json:"punishment"`
		Loan       string `json:"loan"`
		Stake      string `json:"stake"`
		MaxStake   string `json:"max_stake"`
		M          string `json:"m"`
		SeatFee    string `json:"seat_fee"`
		Burn       string `json:"burn"`
		Room       string `json:"room"`
	} `json:"rooms"`
	Punishments []struct {
		Config map[string]string `json:"config"`
		Flat   string            `json:"flat"`
		Prop   string            `json:"prop"`
	} `json:"punishments"`
}

func readVectors(t *testing.T) seatVectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/seat_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v seatVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// config 40 as a cell, for PunishmentParams.
func punishmentCell(t *testing.T, c map[string]string) *cell.Cell {
	if c == nil {
		return nil
	}
	return cell.BeginCell().MustStoreUInt(1, 8).MustStoreBigCoins(num(t, c["flat"])).
		MustStoreUInt(num(t, c["prop"]).Uint64(), 32).
		MustStoreUInt(num(t, c["sevFlat"]).Uint64(), 16).MustStoreUInt(num(t, c["sevProp"]).Uint64(), 16).
		MustStoreUInt(0, 16).MustStoreUInt(0, 16).
		MustStoreUInt(num(t, c["longFlat"]).Uint64(), 16).MustStoreUInt(num(t, c["longProp"]).Uint64(), 16).
		MustStoreUInt(0, 16).MustStoreUInt(0, 16).MustStoreUInt(0, 16).EndCell()
}

// A_max is the contract's formula 6 (and the cap's room) on every fuzzed input of the reference, and the
// cap room binds when M is smaller.
func TestTopUpRoomEqualsTheContractFormula(t *testing.T) {
	v := readVectors(t)
	flat := make([]*big.Int, len(v.Punishments))
	prop := make([]*big.Int, len(v.Punishments))
	for i, p := range v.Punishments {
		flat[i], prop[i] = PunishmentParams(punishmentCell(t, p.Config))
		if flat[i].Cmp(num(t, p.Flat)) != 0 || prop[i].Cmp(num(t, p.Prop)) != 0 {
			t.Errorf("punishment %d: (%v, %v), want (%v, %v)", i, flat[i], prop[i], p.Flat, p.Prop)
		}
	}
	capBound := 0
	for i, r := range v.Rooms {
		loan, stake, maxStake := num(t, r.Loan), num(t, r.Stake), num(t, r.MaxStake)
		m, fee, burn := num(t, r.M), num(t, r.SeatFee), num(t, r.Burn)
		want := num(t, r.Room)
		got := AccrualRoom(loan, stake, maxStake, m, fee, burn, flat[r.Punishment], prop[r.Punishment])
		if got.Cmp(want) != 0 {
			t.Errorf("vector %d: AccrualRoom = %v, want %v", i, got, want)
		}
		top := TopUpRoom(loan, stake, stake, maxStake, m, fee, burn, flat[r.Punishment], prop[r.Punishment])
		switch {
		case want.Sign() < 0 && top != nil:
			t.Errorf("vector %d: A_max = %v, want no limit", i, top)
		case want.Sign() >= 0 && (top == nil || top.Cmp(want) != 0):
			t.Errorf("vector %d: A_max = %v, want %v", i, top, want)
		}
		if maxStake.Sign() > 0 {
			free := TopUpRoom(loan, stake, stake, bi(0), m, fee, burn, flat[r.Punishment], prop[r.Punishment])
			if free != nil && top != nil && top.Cmp(free) < 0 {
				capBound++
			}
		}
	}
	if capBound == 0 {
		t.Error("no vector had the cap's room bind")
	}
	// With a cap the cap room is measured from the lower bound of the stake, the collateral room from the upper.
	loan := gram(t, "1000000")
	m, fee, burn := num(t, "585938000000"), gram(t, "50"), gram(t, "1")
	upper, lower := gram(t, "2000"), gram(t, "1900")
	got := TopUpRoom(loan, upper, lower, new(big.Int).Add(loan, gram(t, "3000")), m, fee, burn, gram(t, "101"), bi(0))
	if want := new(big.Int).Sub(gram(t, "3000"), lower); got == nil || got.Cmp(want) != 0 {
		t.Errorf("cap room = %v, want M - L - lower stake = %v", got, want)
	}
}

func TestSeatSortKey(t *testing.T) {
	v := readVectors(t)
	if len(v.SortKeys) == 0 {
		t.Fatal("no vectors")
	}
	for _, c := range v.SortKeys {
		fee, loan := num(t, c.SeatFee), num(t, c.Loan)
		if got := SeatSortKey(fee, loan); got.Cmp(num(t, c.Key)) != 0 {
			t.Errorf("key of %v on %v = %v, want %v", fee, loan, got, c.Key)
		}
	}
	// 40 GRAM on 200,000 ties on the rate part with 20 GRAM on 100,000, and the smaller loan ranks first.
	big40, small20 := SeatSortKey(gram(t, "40"), gram(t, "200000")), SeatSortKey(gram(t, "20"), gram(t, "100000"))
	if new(big.Int).Rsh(big40, 80).Cmp(new(big.Int).Rsh(small20, 80)) != 0 {
		t.Error("the rate parts differ")
	}
	if small20.Cmp(big40) <= 0 {
		t.Error("the smaller loan does not rank first at an equal rate")
	}
	if k := SeatRateKey(gram(t, "40"), gram(t, "200000")); new(big.Int).Rsh(SeatSortKey(gram(t, "40"), gram(t, "200000")), 80).Cmp(k) != 0 {
		t.Error("SeatRateKey is not the rate part of the key")
	}
}

func seatRequestCell(fee, loan *big.Int, pool *big.Int) *cell.Cell {
	return cell.BeginCell().
		MustStoreBigCoins(pool).
		MustStoreUInt(100, 16).
		MustStoreBigCoins(loan).
		MustStoreBigCoins(bi(0)).
		MustStoreBigCoins(gram0("1737")).
		MustStoreUInt(32767, 16).
		MustStoreBigCoins(bi(0)).
		MustStoreBigCoins(fee).
		MustStoreRef(newEmptyCell()).
		EndCell()
}

func gram0(s string) *big.Int {
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic(s)
	}
	return v.Mul(v, oneGram)
}

func TestSeatAnswer(t *testing.T) {
	loan := gram(t, "1000000")
	fMin, fCap := gram(t, "50"), gram(t, "100")
	delta := bi(1000)
	ranked := func(addr int64, fee string, l *big.Int) RankedRequest {
		return RankedRequest{Address: bi(addr), Key: SeatSortKey(gram(t, fee), l)}
	}
	// expected: min(F_cap, max(ceil((K_r + 1) L / 2^48) + ceil(delta 2^k L / 1e9), F_min))
	expect := func(fee string, rivalLoan *big.Int, k int) *big.Int {
		kr := SeatRateKey(gram(t, fee), rivalLoan)
		need := new(big.Int).Mul(new(big.Int).Add(kr, bi(1)), loan)
		need.Add(need, new(big.Int).Sub(two48, bi(1))).Quo(need, two48)
		step := new(big.Int).Mul(new(big.Int).Lsh(delta, uint(k)), loan)
		step.Add(step, new(big.Int).Sub(oneGram, bi(1))).Quo(step, oneGram)
		f := need.Add(need, step)
		if f.Cmp(fMin) < 0 {
			f = fMin
		}
		if f.Cmp(fCap) > 0 {
			f = fCap
		}
		return f
	}
	cases := []struct {
		name      string
		current   string
		outranked []RankedRequest
		k         int
		want      *big.Int // nil for no answer
	}{
		{"no outranker", "50", nil, 0, nil},
		{"follows the formula", "50", []RankedRequest{ranked(1, "70", loan)}, 0, expect("70", loan, 0)},
		{"the step doubles with k", "50", []RankedRequest{ranked(1, "70", loan)}, 3, expect("70", loan, 3)},
		{"k past 12 stays on the 12th step", "50", []RankedRequest{ranked(1, "70", loan)}, 40, expect("70", loan, 12)},
		{"clamped to F_cap", "50", []RankedRequest{ranked(1, "99.9999", loan)}, 0, fCap},
		{"an outranker the cap cannot beat", "50", []RankedRequest{ranked(1, "100", loan)}, 0, nil},
		{"the highest beatable of two is answered", "50", []RankedRequest{ranked(1, "60", loan),
			ranked(2, "80", loan), ranked(3, "150", loan)}, 0, expect("80", loan, 0)},
		{"an equal-rate smaller loan", "50", []RankedRequest{ranked(1, "25", gram(t, "500000"))}, 0,
			expect("25", gram(t, "500000"), 0)},
		{"never at or below the standing fee", "95", []RankedRequest{ranked(1, "70", loan)}, 0, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := SeatAnswer(gram(t, c.current), loan, fMin, fCap, delta, c.k, c.outranked)
			switch {
			case c.want == nil && got != nil:
				t.Fatalf("answered with %v, want none", got)
			case c.want != nil && (got == nil || got.Cmp(c.want) != 0):
				t.Fatalf("answered with %v, want %v", got, c.want)
			}
			if got == nil {
				return
			}
			if got.Cmp(fMin) < 0 || got.Cmp(fCap) > 0 || got.Cmp(gram(t, c.current)) <= 0 {
				t.Errorf("F1 = %v outside (current, F_cap] or below F_min", got)
			}
			// the answer outranks the request it answers
			best := new(big.Int)
			for _, r := range c.outranked {
				if kr := new(big.Int).Rsh(r.Key, 80); kr.Cmp(best) > 0 && SeatRateKey(got, loan).Cmp(new(big.Int).Add(kr, bi(1))) >= 0 {
					best = kr
				}
			}
			if SeatRateKey(got, loan).Cmp(new(big.Int).Add(best, bi(1))) < 0 {
				t.Errorf("K(F1, L) = %v does not reach K_r + 1", SeatRateKey(got, loan))
			}
		})
	}

	// An equal-rate smaller loan outranks us (Outranked), and is the one answered.
	ours := SeatSortKey(gram(t, "50"), loan)
	rivals := []RankedRequest{ranked(9, "25", gram(t, "500000")), ranked(10, "10", loan)}
	out := Outranked(ours, bi(500), rivals)
	if len(out) != 1 || out[0].Address.Cmp(bi(9)) != 0 {
		t.Fatalf("outranking = %+v", out)
	}

	// F_min lifts an answer that would fall below it.
	high := gram(t, "60")
	if got := SeatAnswer(gram(t, "50"), loan, high, fCap, delta, 0, []RankedRequest{ranked(1, "20", loan)}); got == nil ||
		got.Cmp(high) != 0 {
		t.Errorf("an answer below F_min = %v, want F_min", got)
	}

	// An ignored wallet is not answered; the rest are, through the round's requests.
	d := cell.NewDict(256)
	key := func(a *big.Int) *cell.Cell { return cell.BeginCell().MustStoreBigUInt(a, 256).EndCell() }
	pool := num(t, "585938000000")
	for addr, fee := range map[int64]string{500: "50", 7: "70"} {
		if err := d.Set(key(bi(addr)), seatRequestCell(gram(t, fee), loan, pool)); err != nil {
			t.Fatal(err)
		}
	}
	standing := LoadRequest(seatRequestCell(gram(t, "50"), loan, pool))
	terms := SeatTerms{FMin: fMin, FBid: fMin, FCap: fCap}
	run := func(a Answering) *big.Int {
		_, ans := considerSeatAnswer(&Participation{Requests: d}, bi(500), &standing, a, &roundState{}, loan, terms,
			delta, "r")
		return ans
	}
	a := Answering{Respond: true, MaxResponses: 10}
	if got := run(a); got == nil || got.Cmp(expect("70", loan, 0)) != 0 {
		t.Errorf("considerSeatAnswer = %v", got)
	}
	a.Ignore = []*big.Int{bi(7)}
	if got := run(a); got != nil {
		t.Errorf("an ignored wallet was answered with %v", got)
	}
	a.Ignore = nil
	a.Respond = false
	if got := run(a); got != nil {
		t.Errorf("answered with respond off: %v", got)
	}
}

// Two simulated borrowers answer each other. Each has max_responses 10 and the default doubling step. The
// one with the higher max_seat_rate ends on top whichever bids first, and no answer passes its own cap.
func TestAnswerWarEndsAtTheHigherCap(t *testing.T) {
	loan := gram(t, "1000000")
	fMin := gram(t, "50")
	delta := bi(1000)
	type borrower struct {
		addr    int64
		cap     *big.Int
		fee     *big.Int
		answers int
	}
	for _, c := range []struct{ lowCap, highCap string }{{"60", "100"}, {"99", "100"}} {
		for _, lowFirst := range []bool{true, false} {
			for _, lowAddrFirst := range []bool{true, false} {
				low := &borrower{addr: 2, cap: gram(t, c.lowCap), fee: new(big.Int).Set(fMin)}
				high := &borrower{addr: 1, cap: gram(t, c.highCap), fee: new(big.Int).Set(fMin)}
				if !lowAddrFirst {
					low.addr, high.addr = 1, 2
				}
				order := []*borrower{high, low}
				if lowFirst {
					order = []*borrower{low, high}
				}
				for round := 0; round < 100; round++ {
					moved := false
					for _, me := range order {
						rival := low
						if me == low {
							rival = high
						}
						mine := SeatSortKey(me.fee, loan)
						out := Outranked(mine, bi(me.addr), []RankedRequest{{Address: bi(rival.addr), Key: SeatSortKey(rival.fee, loan)}})
						if len(out) == 0 || me.answers >= 10 {
							continue
						}
						if f := SeatAnswer(me.fee, loan, fMin, me.cap, delta, me.answers, out); f != nil {
							if f.Cmp(me.cap) > 0 {
								t.Fatalf("answer %v passes the sender's cap %v", f, me.cap)
							}
							me.fee, me.answers, moved = f, me.answers+1, true
						}
					}
					if !moved {
						break
					}
				}
				hk, lk := SeatSortKey(high.fee, loan), SeatSortKey(low.fee, loan)
				if len(Outranked(hk, bi(high.addr), []RankedRequest{{Address: bi(low.addr), Key: lk}})) != 0 {
					t.Errorf("caps %v/%v lowFirst %v lowAddrFirst %v: the higher cap (fee %v, %v answers) is outranked by %v (%v answers)",
						c.lowCap, c.highCap, lowFirst, lowAddrFirst, high.fee, high.answers, low.fee, low.answers)
				}
				if low.answers > 10 || high.answers > 10 {
					t.Errorf("more than max_responses answers: %v %v", low.answers, high.answers)
				}
			}
		}
	}
}

func TestRecountReadsV2Bodies(t *testing.T) {
	round := uint32(1790000000)
	treasury := address.NewAddress(0, 0, make([]byte, 32))
	other := address.NewAddress(0, 0, append(make([]byte, 31), 1))
	loan := gram(t, "1000000")
	msg := cell.BeginCell().MustStoreUInt(7, 8).EndCell()
	v2 := func(fee string, r uint32) *cell.Cell { return RequestBodyV2(1, r, loan, gram(t, fee), bi(0), msg) }
	to := func(a *address.Address, body *cell.Cell) tlb.Message {
		return tlb.Message{MsgType: tlb.MsgTypeInternal, Msg: &tlb.InternalMessage{DstAddr: a, Body: body}}
	}
	msgs := []tlb.Message{
		to(treasury, v2("50", round)),
		to(treasury, v2("52", round)),
		to(treasury, v2("90", round+16384)),                                        // another round
		to(treasury, RequestBody(2, round, loan, gram(t, "651"), bi(0), nil, msg)), // the old op
		to(other, v2("99", round)),                                                 // not the treasury
		to(treasury, v2("52", round)),                                              // a re-send
		to(treasury, v2("57", round)),
		to(treasury, cell.BeginCell().MustStoreUInt(0, 32).EndCell()),
	}
	got := sentInMessages(msgs, treasury, round, requestLoanV2SeatFee)
	want := []string{"50", "52", "52", "57"}
	if len(got) != len(want) {
		t.Fatalf("read %v fees, want %v", got, want)
	}
	for i, w := range want {
		if got[i].Cmp(gram(t, w)) != 0 {
			t.Errorf("fee %d = %v, want %v", i, got[i], w)
		}
	}
	if n := countAnswers(got); n != 2 {
		t.Errorf("answers = %d, want 2 (52 and 57)", n)
	}
	// The old reader still reads the old op only.
	old := sentInMessages(msgs, treasury, round, requestLoanMinPayment)
	if len(old) != 1 || old[0].Cmp(gram(t, "651")) != 0 {
		t.Errorf("the old reader read %v", old)
	}
}

func TestStandingSeatCheck(t *testing.T) {
	loan := gram(t, "1000000")
	pool := num(t, "585938000000")
	std := LoadRequest(seatRequestCell(gram(t, "50"), loan, pool))
	// The stored MinPayment is the treasury's pool floor and is not compared.
	std2 := std
	std2.MinPayment = num(t, "590000000000")
	for _, r := range []Request{std, std2} {
		if !r.UnchangedSeat(loan, gram(t, "50"), 100, bi(0)) {
			t.Errorf("min_payment %v changed the standing check", r.MinPayment)
		}
		if r.UnchangedSeat(loan, gram(t, "51"), 100, bi(0)) || r.UnchangedSeat(loan, gram(t, "50"), 101, bi(0)) ||
			r.UnchangedSeat(gram(t, "999999"), gram(t, "50"), 100, bi(0)) || r.UnchangedSeat(loan, gram(t, "50"), 100, bi(1)) {
			t.Error("a changed fee, share, loan or cap read as unchanged")
		}
	}

	// With respond on, the target is max(F at r_bid, the standing SeatFee), capped at F_cap.
	terms := SeatTerms{FMin: gram(t, "50"), FBid: gram(t, "55"), FCap: gram(t, "60")}
	on := Answering{Respond: true, MaxResponses: 10}
	target := func(standingFee string) *big.Int {
		s := LoadRequest(seatRequestCell(gram(t, standingFee), loan, pool))
		got, ans := considerSeatAnswer(&Participation{}, bi(500), &s, on, &roundState{}, loan, terms, bi(1000), "r")
		if ans != nil {
			t.Errorf("answer %v with no rivals", ans)
		}
		return got
	}
	if got := target("58"); got.Cmp(gram(t, "58")) != 0 {
		t.Errorf("standing above the bid: target %v, want 58", got)
	}
	if got := target("52"); got.Cmp(gram(t, "55")) != 0 {
		t.Errorf("standing below the bid: target %v, want 55", got)
	}
	// A standing bid above a lowered F_cap is re-sent at F_cap.
	if got := target("90"); got.Cmp(gram(t, "60")) != 0 {
		t.Errorf("standing above F_cap: target %v, want F_cap 60", got)
	}

	// settleSeat: standing at no lower fee than the send, or the same with its collateral.
	rec := sendRecord{round: 1, attempts: 1, minPayment: gram(t, "55"), collateral: gram(t, "900")}
	view := func(fee, stake string) *Request {
		r := LoadRequest(seatRequestCell(gram(t, fee), loan, pool))
		r.StakeAmount = gram(t, stake)
		return &r
	}
	if rec.settleSeat(1, view("54", "9000"), loan, 100, bi(0)) {
		t.Error("a lower fee settled the send")
	}
	if rec.settleSeat(1, view("55", "800"), loan, 100, bi(0)) {
		t.Error("the old collateral settled a top-up")
	}
	if !rec.settleSeat(1, view("55", "900"), loan, 100, bi(0)) || !rec.settleSeat(1, view("56", "1"), loan, 100, bi(0)) {
		t.Error("a standing request at the send's fee, or above, did not settle it")
	}
	if rec.settleSeat(2, view("55", "900"), loan, 100, bi(0)) {
		t.Error("another round settled the send")
	}
}

func TestModeSwitchResetsRoundMemory(t *testing.T) {
	savedRounds, savedSent := rounds, sent
	defer func() { rounds, sent = savedRounds, savedSent }()
	rounds = roundState{}
	at := time.Unix(1790000000, 0)

	st := stateFor(7, ModeMinPayment)
	st.answers, st.counted, st.lastAnswer = 3, true, bi(5)
	sent = sendRecord{round: 7, attempts: 2, at: at, lt: 99, minPayment: bi(5), collateral: bi(6)}
	if st = stateFor(7, ModeMinPayment); st.answers != 3 || !st.counted || sent.attempts != 2 || sent.minPayment == nil {
		t.Error("the same mode forgot the round")
	}
	// The upgrade lands while the round is open: the answers are forgotten and the old price is not comparable,
	// but the send guard stays, so the next pass cannot post a second collateral.
	st = stateFor(7, ModeSeat)
	if st.answers != 0 || st.counted || st.lastAnswer != nil || st.mode != ModeSeat {
		t.Errorf("a mode change kept the round's answers: %+v", st)
	}
	if sent.round != 7 || sent.attempts != 2 || !sent.at.Equal(at) || sent.lt != 99 {
		t.Errorf("a mode change cleared the send guard: %+v", sent)
	}
	if sent.minPayment != nil || sent.collateral != nil {
		t.Error("a mode change kept a price that is not comparable")
	}
	st.answers = 1
	if stateFor(7, ModeSeat).answers != 1 {
		t.Error("the new mode forgot its own memory")
	}
	// A send record of another round is left alone by a new round.
	sent = sendRecord{round: 6, attempts: 1}
	stateFor(8, ModeSeat)
	if sent.attempts != 1 {
		t.Error("a new round cleared an old send record")
	}
}

// 35 values, then a lagging liteserver's 33, then 35 again, with our send not yet visible: one send only,
// and never the old op.
func TestALaggingViewNeverFallsBackToTheOldRules(t *testing.T) {
	savedRounds, savedSent := rounds, sent
	defer func() { rounds, sent = savedRounds, savedSent }()
	seatSeen.Store(false)
	defer seatSeen.Store(false)
	rounds = roundState{}

	// Before any seat treasury has been read, 33 values is the old rules, as in v2.5.0.
	if b := rememberSeat(ReadBidState(seatStateOf(33))); b.Mode != ModeMinPayment || b.NoBid != "" {
		t.Fatalf("33 values before the upgrade: %+v", b)
	}
	b := rememberSeat(ReadBidState(seatStateOf(35)))
	if b.Mode != ModeSeat || b.NoBid != "" {
		t.Fatal("35 values")
	}
	stateFor(5, b.Mode)
	at := time.Now()
	sent = sendRecord{round: 5, attempts: 1, at: at, lt: 10, minPayment: gram(t, "50"), collateral: gram(t, "738")}

	lag := rememberSeat(ReadBidState(seatStateOf(33)))
	if lag.Mode == ModeMinPayment || lag.NoBid == "" || !strings.Contains(lag.NoBid, "ALERT") {
		t.Fatalf("a 33-value tuple after the seat treasury: %+v, want a held bid with an alert", lag)
	}
	// The held pass returns before stateFor, and a mode change would anyway keep the guard.
	if sent.round != 5 || sent.attempts != 1 {
		t.Fatalf("the send record changed: %+v", sent)
	}
	back := rememberSeat(ReadBidState(seatStateOf(35)))
	if back.Mode != ModeSeat || back.NoBid != "" {
		t.Fatal("35 values again")
	}
	stateFor(5, back.Mode)
	if !sent.viewPrecedesSend(at.Add(10*time.Minute), 10) || sent.round != 5 || sent.attempts != 1 {
		t.Error("the lagging view guard is gone: the next pass could send a second collateral")
	}
}

type noConfig40 struct{}

// A liteserver that has no parameter 40: only other parameters are in the config.
func (noConfig40) GetBlockchainConfig(ctx context.Context, _ *ton.BlockIDExt, only ...int32) (*tlb.BlockchainConfig, error) {
	if len(only) > 0 {
		return nil, errors.New("config param 40 not found") // what tonutils-go answers for a named absent one
	}
	d := cell.NewDict(32)
	if err := d.SetIntKey(bi(15), cell.BeginCell().MustStoreRef(cell.BeginCell().MustStoreUInt(1, 8).EndCell()).EndCell()); err != nil {
		panic(err)
	}
	return &tlb.BlockchainConfig{Root: d.AsCell()}, nil
}

func TestSeatModeBidsWithoutConfig40(t *testing.T) {
	flat, prop := loadPunishmentParams(noConfig40{}, context.Background(), nil)
	if flat.Cmp(gram(t, "101")) != 0 || prop.Sign() != 0 {
		t.Fatalf("fallback = %v, %v", flat, prop)
	}
	in := testSeatInputs(t)
	in.Flat, in.Prop = flat, prop
	terms, why := PlanSeatTerms(in)
	if why != "" {
		t.Fatal(why)
	}
	b := SizeSeatBid(in, terms, terms.FBid)
	base := new(big.Int).Add(terms.Pool, terms.Burn)
	base.Add(base, terms.FBid)
	if !b.OK || b.Collateral.Cmp(new(big.Int).Add(base, gram(t, "101"))) != 0 {
		t.Errorf("S = %v, want base + 101 GRAM", b.Collateral)
	}
}

// The slack the treasury keeps as stake does not make our own posted collateral look like extra: the next
// pass after a send, and a re-send that raises S by less than the slack, are not blocked.
func TestFeeSlackDoesNotTripTheConsent(t *testing.T) {
	in := testSeatInputs(t)
	terms, _ := PlanSeatTerms(in)
	first := SizeSeatBid(in, terms, terms.FBid)
	in.Posted = new(big.Int).Add(first.Collateral, in.Slack) // what the treasury holds after the send
	if b := SizeSeatBid(in, terms, terms.FBid); b.Consent != "" {
		t.Errorf("the pass after a send: %q", b.Consent)
	}
	// a re-send that raises S by less than the slack
	more := new(big.Int).Add(terms.FBid, bi(1000))
	if b := SizeSeatBid(in, terms, more); b.Consent != "" {
		t.Errorf("a small raise: %q", b.Consent)
	}
	// Every send attaches the fee with its slack, which the treasury keeps: it holds max(S, posted) + slack, so
	// the room with S + slack posted is that of S + 2 slack. This is the accepted residual: each replacement
	// can add one slack of top-up without the consent check.
	none := testSeatInputs(t)
	a, b := SizeSeatBid(none, terms, terms.FBid), SizeSeatBid(in, terms, terms.FBid)
	if b.TopUp.Cmp(a.TopUp) <= 0 {
		t.Errorf("A_max %v with S + slack posted, %v with nothing: a second slack should add room", b.TopUp, a.TopUp)
	}
	upper := new(big.Int).Add(in.Posted, in.Slack)
	want := TopUpRoom(in.Loan, upper, in.Posted, in.MaxStake, terms.Pool, terms.FBid, terms.Burn, in.Flat, in.Prop)
	if b.TopUp.Cmp(want) != 0 {
		t.Errorf("A_max %v, want the room of posted + slack %v", b.TopUp, want)
	}
}

func seatRequestFull(fee, loan, pool, stake, maxStake *big.Int) *cell.Cell {
	return cell.BeginCell().
		MustStoreBigCoins(pool).MustStoreUInt(100, 16).MustStoreBigCoins(loan).MustStoreBigCoins(bi(0)).
		MustStoreBigCoins(stake).MustStoreUInt(32767, 16).MustStoreBigCoins(maxStake).MustStoreBigCoins(fee).
		MustStoreRef(newEmptyCell()).EndCell()
}

// The standing request is measured on its own loan, cap, pool floor and fee, with the collateral posted, and
// absolute fees are compared. Both cases must send nothing.
func TestLoweringIsMeasuredOnTheStandingRequest(t *testing.T) {
	pool := func(loan string) *big.Int { return PoolFloorFor(bi(585938), gram(t, loan)) }
	// A bigger standing loan, a cap, and a new config that raises the stake.
	st := LoadRequest(seatRequestFull(gram(t, "100"), gram(t, "2000000"), pool("2000000"), gram(t, "10000"), gram(t, "2500000")))
	in := testSeatInputs(t)
	in.Stake, in.MaxSeatFee, in.Posted, in.Standing = gram(t, "8000"), gram(t, "130"), st.StakeAmount, &st
	in.Cfg.Min, in.Cfg.Rate, in.Cfg.MaxRate = false, bi(80000), bi(100000)
	terms, why := PlanSeatTerms(in)
	if why != "" {
		t.Fatal(why)
	}
	if b := SizeSeatBid(in, terms, terms.FBid); !b.OK || b.Consent == "" || b.Lowering != "" {
		t.Errorf("example 1: consent %q lowering %q, want a refusal", b.Consent, b.Lowering)
	}
	// A standing cap that bounds its top-up, a new config with no cap.
	st = LoadRequest(seatRequestFull(gram(t, "100"), gram(t, "1000000"), pool("1000000"), gram(t, "5788"), gram(t, "2500000")))
	in = testSeatInputs(t)
	in.MaxSeatFee, in.Posted, in.Standing = gram(t, "50"), st.StakeAmount, &st
	in.Cfg.MaxRate = bi(60000)
	terms, why = PlanSeatTerms(in)
	if why != "" {
		t.Fatal(why)
	}
	if b := SizeSeatBid(in, terms, gram(t, "60")); !b.OK || b.Consent == "" || b.Lowering != "" {
		t.Errorf("example 2: consent %q lowering %q, want a refusal", b.Consent, b.Lowering)
	}
}

// A bid answered up to 100 per million, then max_seat_rate lowered to 60 with s = H = 0 and max_seat_fee
// unset: the re-send at 60 goes out, because it lowers what the standing request can pay.
func TestLoweredMaxSeatRateLowersTheStandingBid(t *testing.T) {
	loan := gram(t, "1000000")
	in := testSeatInputs(t)
	in.Stake = gram(t, "1000")
	in.Cfg.MaxRate = bi(100000)
	in.MaxSeatFee = gram(t, "300")
	terms, _ := PlanSeatTerms(in)
	high := SizeSeatBid(in, terms, gram(t, "100"))
	if !high.OK || high.Consent != "" {
		t.Fatalf("the answered bid: %+v", high)
	}
	pool := num(t, "585938000000")
	standing := LoadRequest(seatRequestCell(gram(t, "100"), loan, pool))
	standing.StakeAmount = new(big.Int).Add(high.Collateral, in.Slack)

	now := testSeatInputs(t) // stake 0, max_seat_fee unset
	now.Cfg.MaxRate = bi(60000)
	now.Posted = standing.StakeAmount
	now.Standing = &standing
	nowTerms, why := PlanSeatTerms(now)
	if why != "" {
		t.Fatal(why)
	}
	target, ans := considerSeatAnswer(&Participation{}, bi(500), &standing, Answering{Respond: true, MaxResponses: 10},
		&roundState{}, loan, nowTerms, bi(1000), "r")
	if ans != nil || target.Cmp(gram(t, "60")) != 0 {
		t.Fatalf("target %v answer %v, want 60 and none", target, ans)
	}
	b := SizeSeatBid(now, nowTerms, target)
	if !b.OK || b.Consent != "" || b.Lowering == "" {
		t.Errorf("the re-send at 60: consent %q lowering %q", b.Consent, b.Lowering)
	}
	// Without the standing request in view the same bid is refused: it is the lowering that allows it.
	now.Standing = nil
	if b := SizeSeatBid(now, nowTerms, target); b.Consent == "" {
		t.Error("the posted collateral did not trip the consent without a standing request")
	}
	// A bid that does not lower the fee is not let through.
	same := LoadRequest(seatRequestCell(gram(t, "60"), loan, pool))
	now.Standing = &same
	if b := SizeSeatBid(now, nowTerms, target); b.Consent == "" {
		t.Error("a bid that does not lower the fee was let through")
	}
}

func TestAnAnswerIsOnlyWhatTheTargetNeeds(t *testing.T) {
	loan := gram(t, "1000000")
	pool := num(t, "585938000000")
	d := cell.NewDict(256)
	key := func(a *big.Int) *cell.Cell { return cell.BeginCell().MustStoreBigUInt(a, 256).EndCell() }
	for addr, fee := range map[int64]string{500: "50", 7: "55"} {
		if err := d.Set(key(bi(addr)), seatRequestCell(gram(t, fee), loan, pool)); err != nil {
			t.Fatal(err)
		}
	}
	standing := LoadRequest(seatRequestCell(gram(t, "50"), loan, pool))
	terms := SeatTerms{FMin: gram(t, "50"), FBid: gram(t, "60"), FCap: gram(t, "100")}
	st := &roundState{}
	target, ans := considerSeatAnswer(&Participation{Requests: d}, bi(500), &standing,
		Answering{Respond: true, MaxResponses: 10}, st, loan, terms, bi(1000), "r")
	if ans != nil || target.Cmp(gram(t, "60")) != 0 {
		t.Errorf("target %v answer %v: the configured 60 already outranks 55, so it is sent and no answer counted", target, ans)
	}
}

func TestTheStandingFeeIsComparedAsARate(t *testing.T) {
	pool := num(t, "585938000000")
	standing := LoadRequest(seatRequestCell(gram(t, "100"), gram(t, "2000000"), pool))
	terms := SeatTerms{FMin: gram(t, "50"), FBid: gram(t, "50"), FCap: gram(t, "100")}
	target, ans := considerSeatAnswer(&Participation{}, bi(500), &standing, Answering{Respond: true, MaxResponses: 10},
		&roundState{}, gram(t, "1000000"), terms, bi(1000), "r")
	if ans != nil || target.Cmp(gram(t, "50")) != 0 {
		t.Errorf("target %v, want 50 (100 GRAM on 2,000,000 is 50 on 1,000,000)", target)
	}
}

func TestSeatModeIgnoresMinPaymentKeys(t *testing.T) {
	b := Borrow{MinPayment: "650", MaxMinPayment: "649"}
	if _, err := LoadAnswering(answeringConfig(b, true), gram(t, "650")); err != nil {
		t.Errorf("seat mode refused stale min_payment keys: %v", err)
	}
	if _, err := LoadAnswering(answeringConfig(b, false), gram(t, "650")); err == nil {
		t.Error("the older mode lost its check")
	}
}

func TestSeatConfig(t *testing.T) {
	c, err := LoadSeatConfig(Borrow{})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Min || c.MaxRate != nil || c.MaxPoolRate.Cmp(bi(1250000)) != 0 || c.Step.Cmp(bi(1000)) != 0 ||
		c.Headroom.Sign() != 0 {
		t.Errorf("defaults: %+v", c)
	}
	if c, err = LoadSeatConfig(Borrow{SeatRate: "min", MaxSeatRate: "75.5", AnswerStep: "0.001", TopupHeadroom: "12.5",
		MaxPoolFloorRate: "590"}); err != nil || !c.Min || c.MaxRate.Cmp(bi(75500)) != 0 || c.Step.Cmp(bi(1)) != 0 ||
		c.Headroom.Cmp(gram(t, "12.5")) != 0 || c.MaxPoolRate.Cmp(bi(590000)) != 0 {
		t.Errorf("set values: %+v %v", c, err)
	}
	if c, err = LoadSeatConfig(Borrow{SeatRate: "50", MaxSeatRate: "50"}); err != nil || c.Min ||
		c.Rate.Cmp(bi(50000)) != 0 {
		t.Errorf("a fixed rate at the cap: %+v %v", c, err)
	}
	// An exact decimal: 0.001 is one nanoGRAM per GRAM, never a float's neighbour.
	if r, err := ParseRate("585.938"); err != nil || r.Cmp(bi(585938)) != 0 {
		t.Errorf("585.938 = %v %v", r, err)
	}
	if r, err := ParseRate("3906.249"); err != nil || r.Cmp(bi(3906249)) != 0 {
		t.Errorf("3906.249 = %v %v", r, err)
	}

	for name, b := range map[string]Borrow{
		"four decimals":                         {MaxSeatRate: "1.0001"},
		"four decimals, seat":                   {SeatRate: "1.0001", MaxSeatRate: "10"},
		"a minus":                               {MaxSeatRate: "-1"},
		"a plus":                                {MaxSeatRate: "+1"},
		"an exponent":                           {MaxSeatRate: "1e2"},
		"a float form":                          {MaxSeatRate: ".5"},
		"a trailing point":                      {MaxSeatRate: "5."},
		"spaces":                                {MaxSeatRate: " 5"},
		"text":                                  {MaxSeatRate: "max"},
		"a rate at the cap":                     {MaxSeatRate: "3906.25"},
		"a rate above the cap":                  {MaxSeatRate: "5000"},
		"a seat_rate at the cap":                {SeatRate: "3906.25"},
		"a negative step":                       {MaxSeatRate: "10", AnswerStep: "-1"},
		"a malformed step":                      {MaxSeatRate: "10", AnswerStep: "one"},
		"a step with 4 decimals":                {MaxSeatRate: "10", AnswerStep: "0.0001"},
		"a malformed pool rate":                 {MaxSeatRate: "10", MaxPoolFloorRate: "586,0"},
		"a negative headroom":                   {MaxSeatRate: "10", TopupHeadroom: "-1"},
		"a malformed headroom":                  {MaxSeatRate: "10", TopupHeadroom: "lots"},
		"a fixed seat_rate above max_seat_rate": {SeatRate: "60", MaxSeatRate: "59.999"},
	} {
		if _, err := LoadSeatConfig(b); err == nil {
			t.Errorf("%v: %+v loaded", name, b)
		}
	}

	// An empty min_payment loads, and then only the ceiling check is skipped.
	if _, err := LoadAnswering(Borrow{MaxMinPayment: "5"}, bi(0)); err != nil {
		t.Errorf("an empty min_payment: %v", err)
	}
	if _, _, min, _, _ := loadBorrowConfig(Borrow{Stake: "0", Loan: "1000"}, gram(t, "300000"), 65536); min == nil || min.Sign() != 0 {
		t.Errorf("an empty min_payment loaded as %v", min)
	}
}
