package borrower

import (
	"errors"
	"fmt"
	"math/big"
	"os"
	"regexp"

	"github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/tvm/cell"
	"gopkg.in/yaml.v3"
)

var ConfigFile = "borrower.yaml"

type Config struct {
	Treasury        string
	GlobalConfig    string `yaml:"global_config"`
	Borrow          Borrow
	Wallet          Wallet
	ValidatorEngine ValidatorEngine `yaml:"validator_engine"`
}

type Borrow struct {
	Active         bool
	Stake          string
	Loan           string
	MinPayment     string  `yaml:"min_payment"`
	MaxStake       string  `yaml:"max_stake"`
	MaxFactorRatio float32 `yaml:"max_factor_ratio"`
	// MaxSeatFee is the most seat fee, in GRAM, this borrower agrees to pay per loan. Above it, nothing is
	// sent. Empty or "0" means no seat fee is accepted, so the operator opts in before paying one.
	MaxSeatFee string `yaml:"max_seat_fee"`

	// The seat fee auction (treasury code with 35 get_treasury_state values). Rates are GRAM per 1,000,000
	// GRAM lent, written as decimal text with at most three decimals. All are text so that a rate is
	// parsed exactly and never passes through a float.
	SeatRate         string `yaml:"seat_rate"`
	MaxSeatRate      string `yaml:"max_seat_rate"`
	MaxPoolFloorRate string `yaml:"max_pool_floor_rate"`
	AnswerStep       string `yaml:"answer_step"`
	TopupHeadroom    string `yaml:"topup_headroom"`

	// Answering outbids under the treasury's soft close. All off by default.
	Respond       bool
	MaxMinPayment string `yaml:"max_min_payment"`
	MaxResponses  *int   `yaml:"max_responses"`
	// Ignore holds the operator's other borrower wallets; their requests are never answered.
	Ignore []string

	// There is no reward share here. The treasury sets one for every loan and refuses a request that
	// names its own, so it is read from get_treasury_state. A config that still carries the old
	// reward_share or validator_reward_share key loads fine: unknown keys are ignored.
}

type Wallet struct {
	Type    string
	Path    string
	Version string
}

type ValidatorEngine struct {
	Executable     string
	ClientKey      string `yaml:"client_key"`
	ServerKey      string `yaml:"server_key"`
	LiteserverKey  string `yaml:"liteserver_key"`
	Ip             string `yaml:"ip"`
	ControlPort    uint16 `yaml:"control_port"`
	LiteserverPort uint16 `yaml:"liteserver_port"`
	AdnlAddress    string `yaml:"adnl_address"`
}

func ReadConfig() (config *Config, err error) {
	contents, err := os.ReadFile(ConfigFile)
	if err != nil {
		return
	}

	err = yaml.Unmarshal(contents, &config)
	return
}

// defaultMaxResponses is how many answers a round may get when max_responses is not set.
const defaultMaxResponses = 10

// Answering is the answering policy of a config, resolved.
type Answering struct {
	Respond       bool
	MaxMinPayment *big.Int
	MaxResponses  int
	// Ignore holds the address data of the wallets whose requests are never answered.
	Ignore []*big.Int
}

// LoadAnswering resolves the answering keys against the starting min_payment. It returns an error
// for max_min_payment below min_payment, a negative max_responses, or an address that does not parse.
func LoadAnswering(config Borrow, minPayment *big.Int) (Answering, error) {
	a := Answering{Respond: config.Respond, MaxMinPayment: new(big.Int).Set(minPayment),
		MaxResponses: defaultMaxResponses}
	// An empty min_payment is allowed since the seat fee auction, where it is not used; the ceiling is
	// then checked against nothing.
	if config.MaxMinPayment != "" {
		c, err := tlb.FromTON(config.MaxMinPayment)
		if err != nil {
			return a, fmt.Errorf("invalid max_min_payment: %w", err)
		}
		a.MaxMinPayment = c.Nano()
	}
	if config.MinPayment != "" && a.MaxMinPayment.Cmp(minPayment) < 0 {
		return a, fmt.Errorf("max_min_payment %v is below min_payment %v", a.MaxMinPayment, minPayment)
	}
	if config.MaxResponses != nil {
		if *config.MaxResponses < 0 {
			return a, fmt.Errorf("max_responses must be 0 or more, got %v", *config.MaxResponses)
		}
		a.MaxResponses = *config.MaxResponses
	}
	for _, text := range config.Ignore {
		addr, err := address.ParseAddr(text)
		if err != nil {
			return a, fmt.Errorf("invalid ignore address %q: %w", text, err)
		}
		a.Ignore = append(a.Ignore, new(big.Int).SetBytes(addr.Data()))
	}
	return a, nil
}

// defaultMaxPoolFloorRate is the pool floor rate above which a config that does not set max_pool_floor_rate
// stops bidding. From the treasury's recovery release the pool floor follows the measured rates (about 617 per
// million lent at the release) and moves at each settlement, at most 25% up and 10% down. The default is a
// little over twice 617, above three of the largest rises in a row by settlement (617 to about 1,205), so it
// stops a config only on a governor reset of the measured rates or the reward share, or on a broken reading.
// The earlier default, 586, was the governor's starting rate and would stop every such config at the release.
const defaultMaxPoolFloorRate = "1250"

// rateText is the only shape a rate may have: digits, and at most three decimals after a point. No sign,
// no exponent, no bare point.
var rateText = regexp.MustCompile(`^[0-9]+(\.[0-9]{1,3})?$`)

// ParseRate reads a rate written in GRAM per 1,000,000 GRAM lent and returns it in nanoGRAM per GRAM
// lent, which is the rate times 1000, exactly. It is parsed from the text, never as a float and never
// with tonutils' FromDecimal, which truncates and accepts a minus.
func ParseRate(text string) (*big.Int, error) {
	if !rateText.MatchString(text) {
		return nil, fmt.Errorf("%q is not a rate: digits with at most three decimals, no sign", text)
	}
	r, ok := new(big.Rat).SetString(text)
	if !ok {
		return nil, fmt.Errorf("%q is not a rate", text)
	}
	r.Mul(r, big.NewRat(1000, 1))
	if !r.IsInt() {
		return nil, fmt.Errorf("%q is not a rate", text)
	}
	return new(big.Int).Set(r.Num()), nil
}

// SeatConfig is the seat fee auction part of a config, resolved. Rates are nanoGRAM per GRAM lent.
type SeatConfig struct {
	// Min is seat_rate: min, the default: bid the treasury's minimum rate.
	Min bool
	// Rate is a fixed seat_rate, used when Min is false; the treasury's minimum lifts it when higher.
	Rate *big.Int
	// MaxRate is max_seat_rate, nil while it is not set. Nothing is sent until it is.
	MaxRate *big.Int
	// MaxPoolRate is max_pool_floor_rate.
	MaxPoolRate *big.Int
	// Step is answer_step, the first step of an answer; each later answer in a round doubles it.
	Step *big.Int
	// Headroom is topup_headroom, extra collateral that buys top-up, in nanoGRAM.
	Headroom *big.Int
}

func loadRate(key, text string) (*big.Int, error) {
	r, err := ParseRate(text)
	if err != nil {
		return nil, fmt.Errorf("invalid %v: %w", key, err)
	}
	return r, nil
}

// LoadSeatConfig resolves and validates the seat fee auction keys. It is used only against a treasury
// in seat mode: a config of the old kind loads and behaves as before without it.
func LoadSeatConfig(config Borrow) (SeatConfig, error) {
	c := SeatConfig{Min: true, Headroom: new(big.Int)}
	var err error
	if config.SeatRate != "" && config.SeatRate != "min" {
		c.Min = false
		if c.Rate, err = loadRate("seat_rate", config.SeatRate); err != nil {
			return c, err
		}
		if c.Rate.Cmp(rateCapPerGram) >= 0 {
			return c, errors.New("seat_rate must be below 3906.25 GRAM per 1,000,000 lent, the treasury's rate cap")
		}
	}
	if config.MaxSeatRate != "" {
		if c.MaxRate, err = loadRate("max_seat_rate", config.MaxSeatRate); err != nil {
			return c, err
		}
		if c.MaxRate.Cmp(rateCapPerGram) >= 0 {
			return c, errors.New("max_seat_rate must be below 3906.25 GRAM per 1,000,000 lent, the treasury's rate cap")
		}
		if !c.Min && c.Rate.Cmp(c.MaxRate) > 0 {
			return c, fmt.Errorf("seat_rate %v is above max_seat_rate %v", config.SeatRate, config.MaxSeatRate)
		}
	}
	pool := config.MaxPoolFloorRate
	if pool == "" {
		pool = defaultMaxPoolFloorRate
	}
	if c.MaxPoolRate, err = loadRate("max_pool_floor_rate", pool); err != nil {
		return c, err
	}
	step := config.AnswerStep
	if step == "" {
		step = "1"
	}
	if c.Step, err = loadRate("answer_step", step); err != nil {
		return c, err
	}
	if config.TopupHeadroom != "" {
		h, err := tlb.FromTON(config.TopupHeadroom)
		if err != nil || h.Nano().Sign() < 0 {
			return c, fmt.Errorf("invalid topup_headroom %q", config.TopupHeadroom)
		}
		c.Headroom = h.Nano()
	}
	return c, nil
}

// answeringConfig is the config LoadAnswering reads. In seat mode min_payment and max_min_payment are
// ignored, so a stale pair that disagrees must not stop the borrower.
func answeringConfig(b Borrow, seat bool) Borrow {
	if seat {
		b.MinPayment, b.MaxMinPayment = "", ""
	}
	return b
}

// fee::min_burn in contracts/imports/constants.fc: the smallest burn a borrower fee can produce, so
// that every accepted loan burns something even when the borrower contracted for no reward. The
// treasury requires collateral to cover it, and it is not exposed by any getter, so it is mirrored
// here. Collateral, not a fee -- whatever the burn does not take is returned with loan_result.
var minBurn = big.NewInt(1000000000) // 1 GRAM

var ConfigElection int32 = 15
var ConfigStake int32 = 17
var ConfigCurrentValidators int32 = 34
var ConfigPunishment int32 = 40

func GetElectionConfig(c *cell.Cell) (uint32, uint32, uint32, uint32) {
	// _ validators_elected_for:uint32 elections_start_before:uint32
	//   elections_end_before:uint32 stake_held_for:uint32
	//   = ConfigParam 15;
	s := c.MustBeginParse()
	return uint32(s.MustLoadUInt(32)), uint32(s.MustLoadUInt(32)),
		uint32(s.MustLoadUInt(32)), uint32(s.MustLoadUInt(32))
}

func GetMinStake(c *cell.Cell) *big.Int {
	// _ min_stake:Grams max_stake:Grams min_total_stake:Grams max_stake_factor:uint32 = ConfigParam 17;
	s := c.MustBeginParse()
	return s.MustLoadBigCoins()
}

// GetMaxStakeFactor reads the last field of the same cell GetMinStake reads: the largest max_factor
// the network will honour, out of 65536.
func GetMaxStakeFactor(c *cell.Cell) uint32 {
	// _ min_stake:Grams max_stake:Grams min_total_stake:Grams max_stake_factor:uint32 = ConfigParam 17;
	s := c.MustBeginParse()
	s.MustLoadBigCoins() // min_stake
	s.MustLoadBigCoins() // max_stake
	s.MustLoadBigCoins() // min_total_stake
	return uint32(s.MustLoadUInt(32))
}

// GetMaxStake reads the second field of the same cell: config 17's max_stake, the most the network lets one
// validator stake, in nanoGRAM. It is the M of the treasury's stake ceiling.
func GetMaxStake(c *cell.Cell) *big.Int {
	// _ min_stake:Grams max_stake:Grams min_total_stake:Grams max_stake_factor:uint32 = ConfigParam 17;
	s := c.MustBeginParse()
	s.MustLoadBigCoins() // min_stake
	return s.MustLoadBigCoins()
}

// FactorRatio renders a max_factor as the ratio an operator writes in the config.
func FactorRatio(factor uint32) float32 {
	return float32(factor) / 65536
}

// resolveMaxFactor turns the configured ratio into the max_factor that goes into new_stake, along
// with the line to log about it, if there is one.
//
// Zero means "whatever the network allows", the same convention `loan` uses for min_stake. It is
// the default because this value mirrors a network parameter, and a copy of a network parameter is
// a stale value waiting to happen: the config shipped 3.0, the network moved to 4.5, and nothing
// read the difference for months while a third of every capped loan sat idle at the elector.
//
// A configured value below the network maximum is still honoured, because the factor is how an
// operator bounds their share of block production -- the cap is relative to the smallest elected
// validator, so it limits weight, and weight is what decides shard duty. Above the maximum it is
// clamped rather than sent: whether the elector clamps an over-range factor or rejects the
// new_stake outright was never established, and a rejected stake costs a whole round.
//
// The comparison is done on the 65536 scale rather than on the ratios, because max_factor_ratio is
// a float32 and a ratio that is not exactly representable would otherwise decide the clamp on
// rounding noise.
func resolveMaxFactor(ratio float32, networkMax uint32) (uint32, string) {
	if ratio == 0 {
		return networkMax, ""
	}
	if ratio < 1 {
		panic("Error, max_factor_ratio must be 0 or >= 1.0")
	}

	configured := uint32(ratio * 65536)
	switch {
	case configured > networkMax:
		return networkMax, fmt.Sprintf(
			"ℹ️  max_factor_ratio %v exceeds the network maximum of %v, bidding with %v",
			ratio, FactorRatio(networkMax), FactorRatio(networkMax))
	case configured < networkMax:
		return configured, fmt.Sprintf(
			"⚠️  max_factor_ratio %v is below the network maximum of %v, capping your effective "+
				"stake at %v times the smallest elected stake",
			ratio, FactorRatio(networkMax), ratio)
	default:
		return configured, ""
	}
}

func GetVsetTimes(c *cell.Cell) (since uint32, until uint32) {
	// validators_ext#12 utime_since:uint32 utime_until:uint32
	//   total:(## 16) main:(## 16) { main <= total } { main >= 1 }
	//   total_weight:uint64 list:(HashmapE 16 ValidatorDescr) = ValidatorSet;
	s := c.MustBeginParse()
	if s.MustLoadUInt(8) != 0x12 {
		panic("Unexpected validators_ext")
	}
	since = uint32(s.MustLoadUInt(32))
	until = uint32(s.MustLoadUInt(32))
	return
}
