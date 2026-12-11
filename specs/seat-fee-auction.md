# Bidding in the treasury's seat fee auction

**Status:** approved 2026-12-10

## Problem

The treasury's next release (contract spec `docs/specs/2026-12-09-seat-fee-auction.md`, message
`request_loan_v2` in `contracts/schema.tlb`) changes the loan auction:

- Bids rank by seat fee per GRAM lent, `seat_fee / loan_amount`, highest first. `min_payment` is no
  longer bid.
- The old `request_loan` (0x36335da9) is refused with exit 107 and bounced. The new op is
  `request_loan_v2#77d54089 query_id:uint64 round_since:uint32 loan_amount:Coins seat_fee:Coins
  max_stake:Coins new_stake_msg:^NewStakeMsg`.
- A bid below the minimum seat rate is refused with exit 114. A rate of 1/256 per GRAM or more is
  refused with exit 109.
- Every loan owes the pool a governor-set floor, `ceil(pool_floor_rate × loan / 10^9)`. The governor
  may set any 24-bit rate in the fee-change window. In v2.5.0 the operator's `min_payment` was their
  consent to what the pool charges, and that consent goes away with the bid.
- Collateral must cover that floor, the burn floor, the seat fee and the max punishment of loan +
  collateral (exit 102). Collateral beyond that minimum, own stake included, lets the loan take a
  top-up, up to `max_stake`, and the seat fee and the pool floor grow with the top-up. At the starting
  rates each GRAM of extra collateral buys about 1,570 GRAM of top-up. A v2.5.0 config with
  `stake: 1000` and `max_stake: 0` on a 1,000,000 GRAM loan could be lent about 2,570,000 GRAM and pay
  about 129 GRAM of seat fee instead of 50. A non-zero `max_stake` is raised to `stake_cap_floor`
  (2,500,000 GRAM when it was set), so the cap cannot hold the total below that.
- `get_treasury_state` grows from 33 to 35 values. Indices 28 (`min_efficiency`) and 31 (the flat seat
  fee) read 0. Index 33 is `min_seat_rate` (starts at 50,000 nanoGRAM per GRAM lent) and index 34 is
  `pool_floor_rate` (starts at 585,938).
- At the upgrade every standing bid for the open round is refunded, and borrowers bid again.

The soft close timing is unchanged. After the close a request may only shrink:
`seat_fee × old_loan ≥ old_seat_fee × loan`.

This borrower sends only the old op, so from the upgrade on every bid it makes bounces. It also sends
`finish_participation` and the other round messages from `Process()`, which reads `get_treasury_state`
through the same `loadTreasuryState` as bidding. A strict read added there for indices 33 or 34 would
stop those messages for every round, as a strict read did in September 2026.

## In plain terms

After the upgrade, validators no longer compete on what they promise stakers. The pool's part is a
floor the treasury sets for everyone. Validators compete on the seat fee they offer Hipo per GRAM
borrowed, and the highest rate goes first. The seat fee and the pool floor are paid on everything the
treasury lends, including any leftover it adds.

Version 3.0.0 reads the treasury on every pass and picks the rules from what it sees. Against today's
treasury it sends exactly what v2.5.0 sends. Against the upgraded one it sends the new message. By
default it bids exactly the treasury's minimum rate, and only within what the operator agreed to pay:

- `max_seat_rate`, the most seat fee per GRAM lent. Until it is set, nothing is sent.
- `max_pool_floor_rate`, the most pool floor per GRAM lent. It defaults to the starting rate rounded
  up, so a raise by the governor stops the bids until the operator agrees.
- `max_seat_fee`, the most seat fee per loan including top-up. It matters when own stake or extra
  collateral can buy top-up, since that top-up pays the seat fee too.

Answering outbids works as it does today, with the rate in place of `min_payment`. The first answer
steps up by `answer_step` (1 GRAM per million lent by default), and each later answer in the round
doubles the step. Two borrowers then cannot use up their ten answers on small steps, and the one
willing to pay more ends on top.

The round messages (`participate_in_election`, `vset_changed`, `finish_participation`) read only the
list of rounds from the treasury, so nothing in the new getter values can stop them.

The README explains the money plainly. The seat fee is paid on every GRAM lent, top-up included. Own
stake and extra collateral buy top-up, and the seat fee and the pool floor are paid on it. The
operator should price a seat against what the validator seat is worth to them.

Risk: a wrong amount makes the treasury refuse the bid and bounce the collateral, so the operator
misses a round. A bid accepted at a price the operator did not agree to costs money. The three
consent checks and their tests exist for that.

## Definitions

### Concepts

- **Mode**, chosen on every pass from the length n of `get_treasury_state`:
  - n ≥ 35: seat mode, the new message and the rules below;
  - 31 ≤ n ≤ 34: min_payment mode, exactly v2.5.0's behaviour, with no new refusals;
  - n < 31: no bid, and the log says the treasury is not one this version knows.
- **Rate in `borrower.yaml`**: GRAM per 1,000,000 GRAM lent. It is parsed from the decimal string
  exactly: digits with an optional point and at most three decimals, no sign. It is never parsed as
  a float or with tonutils' `FromDecimal`, which truncates and accepts a minus. A rate × 1000 is a
  whole number of nanoGRAM per GRAM. The logs and the README use the same unit.
- **Getter values**: r_min must be in 0..1,000,000 and r_pool in 0..2^24 − 1. Otherwise there is no
  bid that pass.
- **Standing request, top-up, close E, deadline C**: as in `specs/soft-close-answers.md`. A stored
  request keeps its layout: `MinPayment` now holds the pool floor m, and `SeatFee` holds the bid F.

### Formula parameters

| Symbol | Meaning | Unit | Rounding / range |
|---|---|---|---|
| L | the configured loan | nanoGRAM | > 0 |
| r_min | `get_treasury_state` index 33 | nanoGRAM per GRAM lent | 0..1,000,000 |
| r_pool | index 34 | nanoGRAM per GRAM lent | 0..2^24 − 1 |
| r_cfg | `seat_rate` when it is a number, × 1000 | nanoGRAM per GRAM | integer |
| r_bid | max(r_min, r_cfg), or r_min when `seat_rate` is `min` | nanoGRAM per GRAM | integer |
| r_max | `max_seat_rate` × 1000 | nanoGRAM per GRAM | must be set; < 3,906,250 |
| r_pmax | `max_pool_floor_rate` × 1000 | nanoGRAM per GRAM | default 586,000 |
| Δ | `answer_step` × 1000 | nanoGRAM per GRAM | default 1,000 |
| F | seat fee sent: `ceil(r_bid × L / 10^9)` | nanoGRAM | rounded up, so `F × 10^9 ≥ r_min × L` |
| F_cap | `ceil(r_max × L / 10^9)` | nanoGRAM | rounded up |
| m | pool floor: `ceil(r_pool × L / 10^9)` | nanoGRAM | rounded up, as the treasury does |
| b | burn floor: 1 GRAM while `borrower_fee` (index 20) > 0, else 0 | nanoGRAM | exact |
| φ, f | flat and proportional fine of config 40, as the contract's `punishment_params` reads them; 101 GRAM and 0 when config 40 is absent | nanoGRAM, 1/2^32 | exact |
| s | own `stake` | nanoGRAM | ≥ 0 |
| H | `topup_headroom` | nanoGRAM | ≥ 0, default 0 |
| base | `m + b + F + s + H` | nanoGRAM | exact |
| S | collateral: `max(base + 1 GRAM, ceil(((base + φ) × 2^32 + L × f) / (2^32 − f)))` | nanoGRAM | rounded up; over by at most a few nanoGRAM |
| P | check read: max(1 GRAM, `get_max_punishment(L + S)`), read once | nanoGRAM | exact; no bid if S < base + P |
| posted | `StakeAmount` of our standing request, 0 when there is none | nanoGRAM | |
| S_h | upper bound on the collateral the treasury will hold: max(S, posted) + slack, where the slack is the attached fee less the `request_loan_fee` read (the treasury keeps the fee itself, and the slack stays as stake). Every send attaches fee + slack, and a replacement keeps what is posted, so the treasury holds max(S, posted) + slack. Accepted residual: each replacement can add one slack of top-up without the consent check (about 0.006 GRAM of seat fee at the starting rates) | nanoGRAM | upper bound |
| M | `max_stake` after the raise to `stake_cap_floor`; 0 for no cap | nanoGRAM | |
| A_max | most top-up: min(cap room, collateral room). Cap room is `M − L − max(S, posted)` (no limit at M = 0): the lower bound of the stake, because cap room falls as stake rises. Collateral room is the contract's formula 6 on S_h with φ, f | nanoGRAM | rounded down, ≥ 0 |
| F′_max | most seat fee for the loan: `floor(F × (L + A_max) / L)` | nanoGRAM | rounded down; 0 when F = 0 |
| K(F, L) | rate part of the sort key: `floor(F × 2^48 / L)` | 2^-48 per nanoGRAM | rounded down, < 2^40 |
| key | `K × 2^80 + 2^80 − max(1, L >> 40)` | | ties: smaller loan, then lower address |
| K_r | K of the outranking request being answered | | integer |
| k | answers already sent this round (`roundState.answers`), capped at 12 in the formula: the cap keeps Δ × 2^k inside int64 and limits the doubling (for a small `answer_step` the step can still be under the rate cap at k = 12; the answer is clamped to F_cap in any case) | count | 0..12 |
| F₁ | answer: `min(F_cap, max(ceil((K_r + 1) × L / 2^48) + ceil(Δ × 2^k × L / 10^9), F_min))`, F_min = `ceil(r_min × L / 10^9)` | nanoGRAM | rounded up |

Rate cap: a bid is sent only when `F × 2^48 < 2^40 × L` (a rate under 3,906.25 per million).

The consent in `max_seat_rate` is on the rate. With a top-up A the treasury charges
F′ = floor(F × (L + A) / L), which is above F_cap, by at most (L + A) / L nanoGRAM over
`r_max × (L + A) / 10^9`. `max_seat_fee` bounds the total for the loan.

S is the smallest collateral with S ≥ base + φ + (L + S) × f / 2^32. That bounds the contract's
`min(T, φ + floor(T × f / 2^32))` from above, so one calculation covers any config 40 with f < 2^32.
The single `get_max_punishment` read checks it against the treasury's own figure.

Top-up bought by collateral, for the README: with a flat punishment, collateral covers a total lent of
about `(S_h − b − P) × L / (m + F)`. At the exact minimum (s = H = 0) the only top-up is what the 10%
request-fee slack buys, about 114 GRAM at the starting rates. Each extra GRAM of collateral buys about
1,570 GRAM.

## Decision

1. **v3.0.0, dual mode per pass.** The mode comes from the same `get_treasury_state` read that sizes
   the bid in that pass. In seat mode the borrower refuses to bid while index 28 or 31 is non-zero, so
   a treasury that still means a flat fee or an efficiency floor is never sent the new message.
2. **The reader is split.** `Process()` calls a new `loadParticipations`, which reads only index 7.
   Bidding calls `loadBidState`. In min_payment mode it reads what v2.5.0 reads, the same way. In seat
   mode it also reads 33 and 34, with a length and type check on each and the ranges above. A missing,
   mistyped or out-of-range value means no bid this pass, with a log line, and never a panic in
   `Process()`.
3. **The bid.** `seat_rate: min` (default) bids F at r_min. A number bids at max(that rate, r_min),
   with a log line when the minimum lifts it (Decided 3).
4. **Seat rate consent.** In seat mode nothing is sent until `max_seat_rate` is set explicitly, even
   at r_min = 0. A bid or answer is sent only when F ≤ F_cap. `max_seat_fee` is not mapped onto a rate,
   because the fee actually paid, F′, grows with the top-up.
5. **Pool floor consent.** `max_pool_floor_rate`, default 586 per million (the starting 585,938 rounded
   up). In seat mode nothing is sent while r_pool > r_pmax, and the log names the treasury's rate and
   the setting to raise.
6. **Collateral.** In seat mode S comes from the closed form above, with φ and f from config 40 as
   read. One `get_max_punishment(L + S)` read then checks it, and there is no bid if S < base + that
   read. Min_payment mode keeps v2.5.0's `SizeRequest` and its two reads. `topup_headroom` defaults
   to 0 (Decided 2).
7. **Top-up consent.** Every seat-mode pass computes A_max and F′_max with config 40 as read and logs
   both; the dry run prints them. While s + H > 0 or posted > S + slack (own stake, headroom, or collateral
   already posted above what this bid needs, the slack the treasury keeps counted as part of it), nothing is sent unless F′_max ≤ `max_seat_fee`. One exception: a re-send that lowers F is allowed when its F′_max is below the standing request's F′_max, even if above `max_seat_fee`. The standing maximum is computed from the standing request's own fields (its loan, `max_stake`, pool floor, seat fee and burn floor) with the collateral posted as both stake bounds, and the two F′ are compared as absolute amounts, because it strictly reduces what the operator can pay. The log gives both values. A
   replacement only tops up what the treasury holds (treasury.fc:1019), so collateral posted by an
   earlier bid counts even after `stake` is set to 0. In seat mode `max_seat_fee` means the most seat
   fee per loan including top-up. In min_payment mode it keeps its v2.5.0 meaning, the flat fee. The
   floor messages name only `borrow.loan` in seat mode, because more own stake buys top-up.
8. **`min_payment` becomes optional.** `loadBorrowConfig` accepts an empty `min_payment`, and
   `LoadAnswering` checks `max_min_payment ≥ min_payment` only when `min_payment` is set, and in seat mode neither key is read. In
   min_payment mode an empty `min_payment` fails as it does in v2.5.0. `min_payment` and
   `max_min_payment` are ignored in seat mode.
9. **Standing check.** In seat mode the target is F at r_bid, or max(that, the standing `SeatFee` scaled to this loan, `ceil(SeatFee × L / standing loan)`, so rates are compared and not fees on different loans) while
   `respond` is on, as `considerAnswer` does today. The target is capped at F_cap. A standing request is
   unchanged when its `SeatFee` equals the target, its loan, reward share and `max_stake` equal what
   would be sent, and its `StakeAmount` ≥ S. Its stored `MinPayment` is not compared. A standing bid
   above a lowered `max_seat_rate` is re-sent at min(target, F_cap) before the close. The standing
   check re-runs the top-up consent on the posted collateral, and logs when that collateral can buy
   more seat fee than `max_seat_fee` allows. The re-send at a lowered cap is not blocked by that consent (Decision 7). `sendRecord.settle` compares `SeatFee` the same way.
10. **Answers.** With `respond: yes` in seat mode: among the outranking requests not listed in
    `ignore`, take the highest-ranked K_r with `ceil((K_r + 1) × L / 2^48) ≤ F_cap` that passes the rate
    cap. Rank is taken from the target about to be sent, so a configured bid that already outranks the rival is sent with no answer counted. Send F₁ only if it is above our standing F. The step doubles with each answer sent in the
    round (Δ × 2^k), so the borrower with the higher cap reaches it within `max_responses`, and F₁
    never passes our own F_cap. Loan, `max_stake` and stake message stay the same.
    `max_responses`, the poll schedule and the last-moment rules are unchanged. The restart recount
    parses `request_loan_v2` bodies for the round and counts rises in F.
11. **Round memory follows the mode.** `roundState` is reset when the mode of a round changes, so a bid
    refunded at the upgrade is not counted as an answer. `sendRecord` keeps its round, time, transaction
    and attempt count, and loses only its price and collateral, so the lagging-view guard and the limit on
    sends hold across the change. Once seat mode has been read in a process, a shorter tuple is a failed
    read (nothing is sent, with an alert line), never a return to the old rules; a restart forgets it.
    `get_treasury_state` of a seat treasury and a lagging liteserver's older one would otherwise flip the
    mode between passes.
12. **No shrink after the close**, as before.
13. **Release.** Tag v3.0.0 on `main` right after the treasury upgrade, with nothing announced
    before. The README notice, CHANGELOG entry and GitHub release go out together. Until an outside
    operator updates, their bids are refused with exit 107 and the collateral bounces back.

## Changes

Line numbers are at `ce9c514`.

- `borrower/process.go`: `Process()` (line 43) calls `loadParticipations`. `RequestLoan` (232-238)
  calls `loadBidState` and picks the mode. The seat branch covers the three consents, F, m, sizing
  (314-339), A_max and F′_max, the standing check (379) and the answer (341-377). It builds the body
  with `RequestBodyV2` (496). Split `loadTreasuryState` (751-817) and extend its index table to 35.
  Config 40 is read by `loadPunishmentParams` from the full config, never by name, because a named absent parameter is an error in the client library; absent means 101 GRAM and f = 0. It is not added to `loadBlockchainConfig`, which `Process()` calls. `loadBorrowConfig` (998-1037) makes `min_payment`
  optional. `considerAnswer` and the recount (1133-1293) dispatch on the mode.
- New `borrower/seatauction.go`: pure functions `ModeOf`, `SeatFeeFor`, `PoolFloorFor`, `TopUpRoom`
  (formula 6 and the cap room), `SeatSortKey`, `SeatAnswer`, `SeatBidRate`, `requestLoanV2SeatFee`,
  and `SizeSeatRequest` (the closed form).
- `borrower/request.go`: `OpRequestLoanV2 = 0x77d54089` beside `OpRequestLoan` (51-52), `RequestBodyV2`
  beside `RequestBody` (81-94), and an `UnchangedSeat` beside `Unchanged` (108-111). `RequestBody`,
  `RequestValue`, `CollateralFor` and `SizeRequest` (58-72, 119-139) are not changed.
- `borrower/rules.go`: `roundState` (34-58) carries the mode.
- `borrower/config.go`: `SeatRate`, `MaxSeatRate`, `MaxPoolFloorRate`, `AnswerStep`, `TopupHeadroom`
  in `Borrow` (24-45), an exact decimal rate parser, and a validating loader beside `LoadAnswering`
  (88-115), whose `min_payment` check becomes conditional.
- `borrower/floors.go`: `CheckRequestStakeFloor` (87-100) names only `borrow.loan` in seat mode.
- `borrower/answer.go`, `bid.go`, `seatfee.go`: unchanged, used in min_payment mode only.
- `borrower.yaml`: the five keys with comments, and `max_seat_fee`'s meaning in each mode. The comments
  on `min_payment` and `max_min_payment` say they apply before the seat fee auction only.
- `README.md`: an "Update to v3.0.0" notice. Rewrite "What you bid", "How requests are ranked",
  "The auction floors", "The soft close and answering outbids", "The seat fee", "Pricing a bid",
  "Capping your stake" and "Collateral" for the seat auction, with the old rules kept briefly for the
  pre-upgrade treasury. Add a worked example with the figures of the day, including what own stake
  and collateral already posted cost in top-up. Say that each answer doubles the step.
- `CHANGELOG.md`: v3.0.0.
- Tests beside each file, and `borrower/testdata/request_loan_v2_bodies.json`, generated from the
  contract repo's `wrappers/Treasury.ts` `sendRequestLoanV2` (contract commit recorded in the file).

## Invariants

- In min_payment mode, request bodies, values and refusals are exactly v2.5.0's.
- In seat mode no `request_loan` (0x36335da9) is sent. In min_payment mode no `request_loan_v2` is
  sent.
- Every seat-mode bid has `F × 10^9 ≥ r_min × L`, `F ≤ F_cap`, `F × 2^48 < 2^40 × L` and
  `r_pool ≤ r_pmax`.
- S ≥ m + b + F + P(L + S), with config 40 as read in the pass.
- While s + H > 0 or posted > S + slack, every seat-mode bid has F′_max ≤ `max_seat_fee`, with S_h
  counting collateral already posted, unless it lowers the standing request's fee and F′_max (Decision 7).
- After seat mode has been read, no `request_loan` is sent in the same process.
- Nothing is sent in seat mode while `max_seat_rate` is unset, index 28 or 31 is non-zero, or a getter
  value is out of range.
- `Process()` reads nothing from `get_treasury_state` but index 7.
- An answer never lowers F and never exceeds F_cap. There are at most `max_responses` answers a round.
- Every request is sent bounceable. Close timing is as in v2.4.0.

## Compatibility

- Config: an existing `borrower.yaml` loads. Against a 33-value treasury it behaves as v2.5.0.
  Against a 35-value one it sends nothing until `max_seat_rate` is set, and says so. With own stake,
  headroom or extra collateral already posted, it also sends nothing until `max_seat_fee` covers
  F′_max.
- Treasury: the mode switches from min_payment to seat on the first pass that reads 35 values. A
  rollback to the 33-value code needs a restart of the borrower to return to min_payment mode. The flat seat fee comes back with it, so `max_seat_fee` keeps its
  flat-fee meaning there, and operators should not remove it from their config.
- Older borrowers against the upgraded treasury: each bid is refused with exit 107 and bounces, at
  most three sends a round, so only gas is lost. Their `Process()` reads indices 7, 9, 20, 26 and
  28-31, which are all present in the 35-value tuple with the types it expects, so their round
  messages keep working.
- A malformed index 7 still stops `Process()` in every version. That cannot be avoided: the round
  messages need the list of rounds.
- Rolling back to v2.5.0 works only while the treasury has 33 values.

## Acceptance criteria

- [x] `TestModeOfLength`: lengths 30, 31, 33, 34, 35 and 36 give no bid, min_payment, min_payment,
      min_payment, seat and seat. Seat mode with index 28 or 31 non-zero gives no bid.
- [x] `TestBidStateValidatesRates`: r_min of 1,000,001, r_pool of 2^24 and a non-integer at 33 or 34
      give no bid in seat mode.
- [x] `TestProcessReadsOnlyIndex7`: `loadParticipations` parses 33- and 35-value tuples in which every
      index but 7 holds a cell or nil, and `Process()` calls no other state reader (Decided 1).
- [x] `TestMinPaymentModeIsV250`: the existing `TestRequestBodyEqualsTheContractWrapperFixture` and
      `TestWithNoSeatFeeTheRequestIsWhatV240Builds` pass unchanged, and a 33-value state run through
      the mode dispatch builds the same body hashes.
- [x] `TestRequestBodyV2EqualsTheContractWrapperFixture`: every case in
      `request_loan_v2_bodies.json` matches by body hash.
- [x] `TestSeatFeeAndPoolFloorRoundUp`: F and m for divisible and non-divisible L; F × 10^9 ≥ r_min × L
      and (F − 1) × 10^9 < r_min × L.
- [x] `TestSeatCollateralCoversWhatTheTreasuryChecks`: S − (m + b + F + P) = s + H with a flat 101 GRAM.
      With φ = 101 GRAM and f = 1%, and again with f = 10%, the bid is sent and
      S ≥ m + b + F + P(L + S) under the contract's punishment formula. A `get_max_punishment` read
      above the closed form gives no bid.
- [x] `TestMaxSeatRateIsTheOperatorsConsent`: unset sends nothing, also at r_min = 0; r_max = r_min
      sends; r_min one nanoGRAM per GRAM above r_max sends nothing; an answer above F_cap is not sent.
- [x] `TestMaxPoolFloorRateIsTheOperatorsConsent`: with the default, r_pool = 586,000 sends and
      586,001 sends nothing, with a log naming `max_pool_floor_rate`.
- [x] `TestTopUpConsent`: s = 1,000 GRAM, `max_stake` 0, `max_seat_fee` 50 on a 1,000,000 GRAM loan at
      the starting rates sends nothing, and the log shows A_max and F′_max. With `max_seat_fee` at or
      above F′_max it sends. A request posted with s = 1,000 GRAM, then `stake` set to 0 and an answer
      due: nothing is sent while F′_max on the posted collateral is above `max_seat_fee`, and the
      standing check logs it. With s = H = 0, nothing posted and `max_seat_fee` unset, the bid is sent.
      A_max equals the contract's formula 6 on fuzzed inputs, and the cap room binds when M is smaller.
- [x] `TestSeatAnswer` (table): no outranker gives nothing; F₁ follows the formula, with K(F₁, L) ≥
      K_r + 1, and is clamped to F_cap; an outranker with `ceil((K_r + 1) × L / 2^48)` above F_cap gives
      nothing; of two outrankers the highest-ranked beatable one is answered; an equal-rate smaller
      loan outranks us and is answered; an ignored wallet is not answered; F₁ is never below F_min or
      at or below our standing F.
- [x] `TestAnswerWarEndsAtTheHigherCap`: two simulated borrowers with `max_responses` 10 and the default
      doubling step, with `max_seat_rate` 60 against 100 and 99 against 100. The 100 borrower ends on
      top whichever bids first, and no answer passes its sender's F_cap.
- [x] `TestSeatSortKey`: keys equal the reference `sortKey` in the contract's
      `tests/SeatAuction.spec.ts` on a table of vectors, including its tie of 40 GRAM on 200,000 with
      20 GRAM on 100,000 (same rate part).
- [x] `TestRecountReadsV2Bodies`: the round's `request_loan_v2` seat fees are read, other rounds and the
      old op are skipped, and rises are counted.
- [x] `TestStandingSeatCheck`: the stored `MinPayment` is not compared; with `respond` on, the target is
      max(F at r_bid, standing `SeatFee`); a standing bid above a lowered F_cap is re-sent at F_cap
      before the close.
- [x] `TestModeSwitchResetsRoundMemory`.
- [x] `TestSeatConfig`: defaults (`min`, unset, 586, 1, 0). Refused at load: a rate with four decimals,
      a minus sign, an exponent or a float form, a rate at or above 3,906.25, a negative or malformed
      `answer_step`, and a fixed `seat_rate` above `max_seat_rate`. An empty `min_payment` loads.
- [x] `make test` and `go test -race ./...` pass.
- [ ] Before the upgrade, `borrower -dry-run` on a configured host prints the request v2.5.0 prints.
- [ ] v3.0.0 is published with binaries after the upgrade, with the README notice.

## Out of scope

- Shrinking after the close, and changing the loan in response to rivals.
- Sizing headroom automatically to reach `max_stake`.
- Decoding the treasury's exit codes.

## Decided

1. Decided: `Process()` test depth (b). The reader test with poisoned tuples that fail on any read past
   index 7, plus the rule that `Process()` calls only `loadParticipations`.
2. Decided: `topup_headroom` defaults to 0, and the README says so.
3. Decided: a fixed `seat_rate` below a raised minimum bids at the minimum while it is within
   `max_seat_rate`.
4. Decided: rates are shown and written in GRAM per million lent.
5. Decided: `max_pool_floor_rate` defaults to 586 per million, with the trade-off stated in the README.
