# Rates only go up (v3.3.0)

**Status:** implemented 2026-12-27, released as v3.3.0 on 2026-12-28. Approved by the owner on 2026-12-27; two money
audits of the spec, clean after four re-checks; the code review's findings are fixed and re-checked; two money audits of
the code, no confirmed failing case

## Goal

The treasury's next release refuses a changed request that lowers its rate, and one that raises it too little
shortly before the close. This version never sends such a request.

## In plain terms

Today a borrower can change its request while bids are open: a different loan, a different seat fee, more
collateral. After the treasury's next release a change must follow three rules:

- The seat fee per GRAM lent can never go down.
- In the last 15 minutes before the close, any change must raise the rate by at least 1 GRAM per 1,000,000 lent.
- A change pays a small fee, about 0.02 GRAM, in place of the whole request fee of about 0.73 GRAM. A change that
  pushes the close back also pays for the time it adds, never more than the whole request fee in total.

A request that breaks one of the first two rules is refused. The coins come back and the old request stays.

This version checks the rules before it sends:

- If you lower `seat_rate` or `max_seat_rate` while a request of yours stands, the request keeps its rate for that
  round. The new setting counts from the next round. The log says so.
- If you change `loan` or `max_stake`, the request keeps the rate it has. The change goes out only if it can land
  before the last 15 minutes, so the last moment to send it is about 16 minutes before the close. After that it
  waits for the next round, and the request standing is still defended against outbids as it is.
- An automatic answer to an outbid goes up by at least 1 GRAM per 1,000,000 in the last 15 minutes. If
  `max_seat_rate` leaves no room for that, no answer is sent.

You can install it before the treasury's release. Until then it is a little stricter than the treasury asks: it
will not lower a rate or change a loan in the last 15 minutes, although today's treasury still allows both.

The main risk is a request that is not sent when it could have been. The one standing then stays as it is. No
decisions are needed from borrowers beyond updating.

## Definitions

**Concepts**

- **Standing request**: the request the treasury holds for this borrower in this round.
- **Change**: a request sent while one stands, or while one of ours is in flight. It replaces that one. A request
  sent after the standing one was pushed out of a full book, with none in flight, is a new request, and the rules do
  not apply to it.
- **Request in flight**: one this borrower sent that the treasury does not show yet, until 30 s after the
  `valid_until` it was signed with, or until the wait in Approach ends earlier.
- **Exact rate**: seat fee divided by loan, compared by cross-multiplying, without rounding.
- **Rate in settings units**: `floor(F × 10^9 / L)`, whole nanoGRAM per GRAM, which is 1/1000 GRAM per 1,000,000.
  Only the comparison with `max_seat_rate` uses it.
- **Last 15 minutes**: from 900 s before the close as it stands when the message lands. A bid in it moves the close
  to 900 s later, so once it has started it lasts to the end of bidding, for hours when bids keep coming.

**Formula parameters**

| symbol | meaning | unit | rounding / range |
|---|---|---|---|
| `L`, `F` | loan and seat fee of the change | nanoGRAM | whole |
| `L_old`, `F_old` | loan and seat fee of the request it replaces | nanoGRAM | whole, `L_old` > 0 |
| `F_keep` | least seat fee that does not lower the exact rate | nanoGRAM | rounded up |
| `F_raise` | least seat fee accepted in the last 15 minutes | nanoGRAM | rounded up |
| `C` | the close, `min(close, P)` | unix seconds | moves later, except on a config 15 change |
| `P` | `participate_since` | unix seconds | `C` ≤ `P` |

## Context

The treasury rules are in the contract repo, commit `d4d3478`,
`docs/specs/2026-12-26-revision-fee-and-firm-rates.md`. They are pushed and not deployed. No getter shows whether
they are in force. What v3.2.0 does that they refuse:

- With `respond: no` the price is always the configured one (`borrower/seatbid.go:44`, `FBid`), so a lowered
  `seat_rate` sends a lower rate.
- `considerSeatAnswer` (`borrower/seatbid.go:223`) keeps the standing rate but cuts it to `max_seat_rate`
  (line 234), so a lowered `max_seat_rate` sends a lower rate. `README.md:273` documents this.
- `SendDeadline` (`borrower/limits.go:159`) holds back only a lowered loan or rate, and only for the last 15 minutes
  before `participate_since`. A change at the same rate goes out until the close.
- `SeatAnswer` (`borrower/seatauction.go:269`) can raise by less than 1 per million: with a smaller `answer_step`,
  or when `max_seat_rate` cuts the answer (line 293).
- `SeatFloorFell` (`borrower/seatbid.go:186`) sends the same loan and seat fee again at any time before the close.

## Approach

A change's seat fee is at least

```
F_keep  = ceil(F_old × L / L_old)
```

against the standing request and against any request in flight. In the last 15 minutes it is at least

```
F_raise = ceil(F_old × L / L_old + 1000 × L / 10^9)
```

computed as one fraction and rounded once, which is the contract's own test solved for the seat fee.

**When a change may go out.** With `F` at or above `F_raise`: until the usual cutoff before `C`. If it lowers the
loan of the standing request or of one in flight, its `valid_until` is also at most `P − 930 s`. Any other change
must be signed with a `valid_until` of at most `C − 930 s`. That leaves 30 s for the wallet's message to reach the
treasury. It may be signed until 20 s before that limit, `C − 950 s`; the usual 60 s cutoff does not apply to it.
While answering, the borrower looks every 15 s from `C − 1200 s`, with a pass at `C − 965 s`, which leaves time to
read and sign.

**A raise of one step.** When the configured rate is at least 1 per million over the rate of every request the change
may replace, in settings units, `F` is at least `F_raise`, so rounding cannot leave it a nanoGRAM short. This never
takes `F` above the configured rate in settings units.

**When the configured change cannot be sent.** The pass goes on with the standing request's own loan, seat fee and
`max_stake`. Rivals are ranked against that request, and an answer is for its loan. This holds for every reason a
change cannot be sent: the time, the ceiling, the wallet's balance, the minimum loan, the stake ceiling. An answer
then posts only the collateral the treasury needs beyond what it already holds, at the pool floor in force; a changed
`stake` or `topup_headroom` waits too. An answer replaces the request at the pool floor in force, so when that is
over `max_pool_floor_rate` nothing is sent, as now. The minimum loan, the stake ceiling and the signed factor are
checked on the answer as on any request. From `C − 950 s` on an answer is at least `F_raise`.

**A send that has not shown.** This covers a first request, a change and an answer alike. A new price is worked out
against the standing request, never against our own send in flight. While one is in flight, only the same loan and
seat fee may be sent again, when today's rule allows it. That re-send does not count as another answer. `F_raise` and
the times above are checked for it against the standing request only. With none of ours standing, only the usual cutoff
applies, as in v3.2.0: before `C`, or before `P` while nobody has bid in the round. Anything else waits until the send
shows or expires. The wait also ends once the wallet's seqno, read in a block whose own time is at least 5 s past the
signed `valid_until`, shows that the wallet never accepted the message. While a send has not shown, a pass also runs
8 s after its `valid_until`.

A send counts as landed when the standing request shows the loan, seat fee and `max_stake` that send carried, not the
configured ones. The cap is compared as `CapStands` does, since the treasury may store a raised one; against a treasury
without the loan size limits it is compared exactly, as today. Today's check on the collateral stays. The check on the
stored pool floor stays for a send that kept the loan and seat fee of the request it replaced; for any other the new
seat fee already shows that it landed. A repeat of a send that has not shown keeps the check too, because the first
copy may land alone.

The 30 s after `valid_until` are counted on the time of the block the pass reads, so a view that lags cannot end the wait
early. When that time cannot be read, the wait ends 120 s after the send at the earliest, as in v3.2.0.

**The ceiling.** A held rate is over `max_seat_rate` when its rate in settings units is above it, so the
billionths that rounding adds do not count. Then the configured change is not sent, the log says that a rate cannot
be lowered, and the standing request stays. An answer never goes over `max_seat_rate`.

The new rules apply in every round of the seat fee auction. Rejected: switching on them by the treasury's code hash.
It would need an update for each later treasury release, and a wrong answer means refused requests.

The full request fee stays attached to a change. What the treasury does not charge stays as collateral and comes
back with it. Rejected: attaching less. It would save about 0.8 GRAM of collateral per change, which comes
back anyway, and today's treasury takes the whole fee from it.

## Changes

- `borrower/seatauction.go`: `F_keep` and `F_raise`; `SeatAnswer` takes the least seat fee it must reach.
- `borrower/seatbid.go`: the configured price is lifted to `F_keep`; `considerSeatAnswer` no longer cuts a standing
  rate to `max_seat_rate`; the branch that allows a lower rate in `SizeSeatBid` goes away.
- `borrower/limits.go`, `borrower/rules.go`, `borrower/process.go`: the deadline and short cutoff of a change that
  raises by less than the step, the poll times, falling back to the standing request, the `valid_until` kept with
  the last send, and the log lines. The check at `process.go:565` never runs today, because the pass returns earlier
  while a send is not shown, so the in-flight rule needs its own record. `settleSeatLimits` compares with what the
  send carried.
- `README.md`, `borrower.yaml`: the cost of a change, what a lowered setting does, the last 15 minutes.
- `CHANGELOG.md`: v3.3.0.

## Acceptance criteria

- [x] `seat_rate` lowered from 60 to 50 with a request standing at 60: nothing is sent, and the log says the rate
      stays for this round (test).
- [x] The same, with the loan changed too: the request sent has exactly `F_keep` (test).
- [x] `max_seat_rate` lowered under the standing rate: nothing is sent (test).
- [x] A standing rate that is over `max_seat_rate` only by round-ups (loan 800,000.000010001 at 50 changed to
      1,200,000) is sent (test).
- [x] 100,000 random pairs of old and new loan: `F_keep` passes the contract's test and `F_keep − 1` fails it; the
      same for `F_raise` (test).
- [x] A changed loan or `max_stake`, and a resend after the pool floor fell: signed at `C − 951 s`, held from
      `C − 949 s`, and never signed with a `valid_until` after `C − 930 s` (test).
- [x] With a change held, `respond: yes` and a rival above the standing request, the answer goes out on the standing
      loan (tests): `seat_rate` 50 to 50.5 with a rival at 50.3; loan 1M edited to 900k with a rival of 950k at the
      same rate; the same edit with the close at `P` and a rival at 51.
- [x] While answering, a pass runs at least every 15 s from `C − 1200 s`, and one at `C − 965 s` (test).
- [x] An answer in the last 15 minutes with `answer_step: 0.1` raises by at least 1 per million, and none is sent
      when `max_seat_rate` leaves less room (test).
- [x] While a request of ours at a higher rate than the standing one is in flight, nothing but the same request is
      sent (test).
- [x] A changed loan signed at `C − 1025 s` and lost is not sent again at `C − 905 s`. A first request lost in an empty
      round is sent again until the usual cutoff before `P`. In a round where another borrower has bid, it is not sent
      again from `C − 60 s` on (test).
- [x] An answer lost at `P − 260 s` and valid until `P − 83 s` does not hold back the next one at `P − 70 s`, when a
      block from `P − 78 s` or later shows the wallet's seqno unchanged. A block older than that keeps the wait (test).
- [x] While a send has not shown, a pass is planned 8 s after its `valid_until` (test).
- [x] A top-up, and a resend after a floor fall, that have not shown are not called landed (test).
- [x] With the pool floor in force over `max_pool_floor_rate`, an outbid is not answered (test).
- [x] An answer at 52 that has not shown is not followed by 53 while the rival stays at 51. After it expires the retry
      is 52 again, and `max_responses` counts one answer (test).
- [x] With a loan edit held, four answers in a row land and are all sent: none counts toward the three sends (test).
- [x] `stake` edited from 0 to 5,000 with 500 GRAM in the wallet: an outbid is still answered (test).
- [x] `seat_rate` raised from 50 to 51 on a loan of 800,000.000010001 in the last 15 minutes is sent (test).
- [x] A first request, and one sent after the standing one was pushed out, are the same as in v3.2.0 (test).
- [x] `make test` passes.

## Risks & rollback

A mistake here holds back a request that was wanted, or sends one the treasury refuses. A refused request bounces
and costs gas. The log shows both. Going back to v3.2.0 loses no coins on either treasury, but after the release it
can send requests that are refused, and after three of those it stops for the round.

An answer signed between about `P − 246 s` and `P − 241 s`, with the close already at `P`, that gets lost while the
rival bids again can still cost the round: its replacement has to wait past the cutoff.

## Open questions

None.
