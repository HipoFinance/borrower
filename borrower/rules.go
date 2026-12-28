package borrower

import (
	"errors"
	"math/big"
	"sync/atomic"
	"time"

	"github.com/xssnick/tonutils-go/tlb"
	"github.com/xssnick/tonutils-go/ton"
	"github.com/xssnick/tonutils-go/ton/wallet"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

// AuctionClose is what the treasury's get_auction_close answers: status 0 (no participation yet, E = B,
// a first bid is accepted until D), 1 (open, E = max(B, S)), 2 (nobody may send).
type AuctionClose struct {
	Status           int
	Close            uint32 // E
	BaseClose        uint32 // B
	ParticipateSince uint32 // D
}

const (
	lastSendMargin = 60 * time.Second
	expiryMargin   = 5 * time.Second
	messageTTL     = 180 * time.Second
	extensionZone  = 15 * time.Minute

	// In the last 15 minutes before the close, once the treasury's next release is in force, it refuses a change
	// that raises the rate by less than lastMinutesRaise. Such a change expires landingRoom before those minutes
	// start, so that the wallet's message has time to reach the treasury, and it may be signed until signingRoom
	// before it expires.
	landingRoom = 30 * time.Second
	signingRoom = 20 * time.Second

	// While answering a seat auction, the borrower looks often from closePollStart before the close on, and once
	// at lastChangePoll before it, which leaves time to read and sign a change that has to go out before the last
	// 15 minutes.
	closePollStart = 20 * time.Minute
	lastChangePoll = 965 * time.Second

	// A send the treasury does not show is given up this long after the valid_until it was signed with, or once a
	// block at least blockPastExpiry past it shows that the wallet never accepted it. unshownPoll after it a pass
	// runs to look at such a block, and then one every unshownRepeat.
	unshownGrace    = 30 * time.Second
	blockPastExpiry = 5 * time.Second
	unshownPoll     = 8 * time.Second
	unshownRepeat   = 5 * time.Second
	// blockLag is how far the block a pass reads is allowed to be behind our clock in those looks.
	blockLag = 15 * time.Second

	// exitMethodNotFound is the exit code of a getter the contract does not have.
	exitMethodNotFound = 11
)

// roundState is what is remembered about one round, in memory only.
type roundState struct {
	round uint32
	// mode is the mode the round's memory was made in; a change of mode forgets it.
	mode    Mode
	answers int
	counted bool
	// lastAnswer is the price (min_payment, or the seat fee) of the last answer sent; sending it again is a re-send, not a new answer.
	lastAnswer *big.Int
	// keptRate is the last line logged about a rate that a lowered setting could not lower, so that a poll every
	// 15 s does not repeat it.
	keptRate string
}

// recordAnswer counts an answer about to be sent. A re-send of the answer last sent is not a further one.
func (s *roundState) recordAnswer(p *big.Int) {
	if s.lastAnswer == nil || s.lastAnswer.Cmp(p) != 0 {
		s.answers++
	}
	s.lastAnswer = new(big.Int).Set(p)
}

var rounds roundState

// stateFor is the memory of a round. A round whose mode changed (the treasury was upgraded while it was
// open) starts afresh, but the record of the last send keeps its round, time, transaction and attempt
// count: the lagging-view guard and the limit on sends must hold across the change, or the next pass
// could post a second collateral. Only the price and the collateral it carries are forgotten, since a
// min_payment and a seat fee are not comparable, and a bid refunded at the upgrade is then not settled
// by a request it never made.
func stateFor(round uint32, mode Mode) *roundState {
	if rounds.round != round || rounds.mode != mode {
		if rounds.round == round {
			sent.minPayment, sent.collateral = nil, nil
		}
		rounds = roundState{round: round, mode: mode}
	}
	return &rounds
}

// getterSeen is set once get_auction_close has answered in this process, for any round. From then on a
// missing getter (exit code 11) is a failed read, never old rules. A restart forgets it and learns it
// again from the first answer.
var getterSeen atomic.Bool

// isMethodNotFound is true only for exit code 11.
func isMethodNotFound(err error) bool {
	var e ton.ContractExecError
	return errors.As(err, &e) && e.Code == exitMethodNotFound
}

// resolveRules decides old or new rules from the getter's outcome. Only exit code 11 before the getter
// has ever answered in this process selects old rules; any other error, and an exit code 11 after the
// getter has answered, is a failed read that the caller retries.
func resolveRules(err error) (newRules bool, failed error) {
	if err == nil {
		getterSeen.Store(true)
		return true, nil
	}
	if isMethodNotFound(err) && !getterSeen.Load() {
		return false, nil
	}
	return false, err
}

// RequestDeadline is C, the close counted from: min(E, D) while a request stands, D while the round
// has none (the treasury accepts a first bid until D).
func (a AuctionClose) RequestDeadline() uint32 {
	if a.Status == 0 || a.Close > a.ParticipateSince {
		return a.ParticipateSince
	}
	return a.Close
}

// sendWindow is when a request may be signed and by when its wallet message must expire, in unix seconds.
type sendWindow struct {
	signBefore uint32
	expireBy   uint32
}

// secondsBefore is t less d, and 0 when that is below 0.
func secondsBefore(t uint32, d time.Duration) uint32 {
	if s := uint32(d / time.Second); s < t {
		return t - s
	}
	return 0
}

// usualWindow is the window of a request that only the close C binds: signed before C - 60 s, expired by C - 5 s.
func usualWindow(deadline uint32) sendWindow {
	return sendWindow{signBefore: secondsBefore(deadline, lastSendMargin),
		expireBy: secondsBefore(deadline, expiryMargin)}
}

// changeWindow is the window of a seat fee and a loan sent now. A first request, with none of ours standing,
// has the usual one. A change that raises the rate of the standing request by less than the step must land
// before the last 15 minutes before the close, and one that lowers its loan before the last 15 minutes before
// participate_since, because the treasury refuses them from then on. Today's treasury still takes the first
// kind until the close, but no getter tells the two apart, so the borrower keeps to the stricter rule.
func changeWindow(a AuctionClose, standing *Request, loan, seatFee *big.Int) sendWindow {
	w := usualWindow(a.RequestDeadline())
	if standing == nil {
		return w
	}
	mustLandBefore := func(end uint32) {
		expireBy := secondsBefore(end, extensionZone+landingRoom)
		w.expireBy = min(w.expireBy, expireBy)
		w.signBefore = min(w.signBefore, secondsBefore(expireBy, signingRoom))
	}
	if seatFee.Cmp(RaisedSeatFee(standing.SeatFee, standing.LoanAmount, loan)) < 0 {
		mustLandBefore(a.RequestDeadline())
	}
	if loan.Cmp(standing.LoanAmount) < 0 {
		mustLandBefore(a.ParticipateSince)
	}
	return w
}

// inLastMinutes is true from the moment a change can no longer land before the last 15 minutes before the close,
// so every send must raise the rate by the step.
func inLastMinutes(now uint32, a AuctionClose) bool {
	return now >= secondsBefore(a.RequestDeadline(), extensionZone+landingRoom+signingRoom)
}

// plan reports whether a request may still be signed at now, and the valid_until its wallet message carries:
// 180 s from now, or the window's end when that is sooner.
func (w sendWindow) plan(now uint32) (validUntil uint32, ok bool) {
	if now >= w.signBefore {
		return 0, false
	}
	return min(now+uint32(messageTTL/time.Second), w.expireBy), true
}

// PlanSend reports whether a request may still be sent at now, and the valid_until its wallet
// message carries: min(now + 180 s, C - 5 s). Nothing is sent at or after C - 60 s.
func PlanSend(now, deadline uint32) (validUntil uint32, ok bool) {
	return usualWindow(deadline).plan(now)
}

// PollInterval is how soon to look again while answering: every 60 s until the close c minus 15 min,
// then every 15 s. After c it keeps looking every 15 s until d (participate_since), because a request
// sent at the last moment may have moved the close, and 0 once d has passed.
func PollInterval(now, c, d uint32) time.Duration {
	if now >= c {
		if now < d {
			return 15 * time.Second
		}
		return 0
	}
	zone := int64(c) - int64(extensionZone/time.Second)
	if int64(now) < zone {
		if left := time.Duration(zone-int64(now)) * time.Second; left < time.Minute {
			return left
		}
		return time.Minute
	}
	return 15 * time.Second
}

// SeatPollInterval is PollInterval for the seat fee auction. It looks every 15 s from the close c minus 20 min,
// and at c - 965 s, the last pass that can still sign a change which has to land before the last 15 minutes.
func SeatPollInterval(now, c, d uint32) time.Duration {
	if now >= c {
		return PollInterval(now, c, d)
	}
	until := func(t uint32) time.Duration { return time.Duration(t-now) * time.Second }
	if start := secondsBefore(c, closePollStart); now < start {
		return min(until(start), time.Minute)
	}
	if last := secondsBefore(c, lastChangePoll); now < last {
		return min(until(last), 15*time.Second)
	}
	return 15 * time.Second
}

var errTooLate = errors.New("too close to the close to send")

// buildExpiring builds the wallet's external message so that its signed valid_until is at most the window's
// expireBy. It sets a TTL from the window, with room for the wallet's own reads, builds, reads the
// signed valid_until back, and builds again with more room if it is late. The cut-off is checked
// before each build.
func buildExpiring(window sendWindow, clock func() uint32, setTTL func(uint32) error,
	build func() (*tlb.ExternalMessage, error), validUntilOf func(*cell.Cell) (uint32, error)) (*tlb.ExternalMessage, error) {
	allowance := uint32(3)
	for try := 0; try < 4; try++ {
		now := clock()
		validUntil, ok := window.plan(now)
		if !ok {
			return nil, errTooLate
		}
		ttl := validUntil - now
		if ttl > allowance {
			ttl -= allowance
		}
		if err := setTTL(ttl); err != nil {
			return nil, err
		}
		ext, err := build()
		if err != nil {
			return nil, err
		}
		got, err := validUntilOf(ext.Body)
		if err != nil {
			return nil, err
		}
		if got <= window.expireBy {
			// Checked again after the build, right before it is sent: the build may have been slow.
			if _, ok := window.plan(clock()); !ok {
				return nil, errTooLate
			}
			return ext, nil
		}
		allowance *= 2
	}
	return nil, errors.New("could not build a request that expires before the close")
}

// MessageValidUntil reads the valid_until of a signed wallet message body: v3r2 and v4r2 carry the
// signature first, then the subwallet, then valid_until; v5r1final carries op, wallet id, valid_until
// and the signature last.
func MessageValidUntil(spec any, body *cell.Cell) (uint32, error) {
	validUntil, _, err := signedExpiry(spec, body)
	return validUntil, err
}

// signedExpiry reads the valid_until of a signed wallet message body and the seqno that follows it.
func signedExpiry(spec any, body *cell.Cell) (validUntil, seqno uint32, err error) {
	s, err := body.BeginParse()
	if err != nil {
		return 0, 0, err
	}
	switch spec.(type) {
	case *wallet.SpecV5R1Final:
		if _, err = s.LoadUInt(64); err != nil {
			return 0, 0, err
		}
	case *wallet.SpecV3, *wallet.SpecV4R2:
		if _, err = s.LoadSlice(512 + 32); err != nil {
			return 0, 0, err
		}
	default:
		return 0, 0, errors.New("this wallet version cannot be checked for its expiry")
	}
	v, err := s.LoadUInt(32)
	if err != nil {
		return 0, 0, err
	}
	n, err := s.LoadUInt(32)
	return uint32(v), uint32(n), err
}
