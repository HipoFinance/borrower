# Bidding within the treasury's loan size limits (v3.1.0)

**Status:** implemented 2026-12-15 (v3.1.0); approved 2026-12-15 by the owner, with the recommended answer to every open question.

## Problem

The treasury's next release (contract `e216cc1`; specs `docs/specs/2026-12-12-loan-size-limits.md` and
`docs/specs/2026-12-14-close-ends-revisions-and-halter-min-loan.md`) changes what a `request_loan_v2` must meet:

- `get_treasury_state` returns 39 values. Index 29 becomes the minimum loan in whole GRAM, for the loan alone
  (680,000 at the upgrade, 700,000 after a second governor order). Index 30 is retired: it reads 2,500,000 until
  that order, then 0.
- A loan under the minimum is refused (exit 102). A stake, loan plus collateral, over the stake ceiling T is
  refused (exit 109): 3,060,000 GRAM at 680k, 3,150,000 at 700k on mainnet. A `new_stake` whose signed
  `max_factor` is under config 17's is refused (exit 109). A non-zero `max_stake` below T is stored as T.
- From the close until `participate_since` every request is refused (exit 201). In the last 15 minutes before
  `participate_since` a revision that lowers the loan or the seat fee per GRAM is refused (exit 201).
- The top-up no longer pays seat fee or pool floor.

v3.0.0 reads 39 values as the seat fee auction and keeps bidding. With the default config (`max_stake: "0"`,
`max_factor_ratio: 0`, a loan well inside the limits) nothing changes for it. With other configs it goes wrong:

1. **A cap below T is re-sent.** `FloorCap` (`floors.go` 62) raises a non-zero `max_stake` to index 30, but the
   treasury stores T, so `UnchangedSeat` (`process.go` 478) never matches. The borrower re-sends up to 3 times a
   round (`process.go` 503 to 517, 679), 2 extra request fees, and logs "refused". With `respond: yes`,
   `settleSeat` (`process.go` 446) never matches either, the 3 sends are used up in minutes, and later outbids go
   unanswered.
2. **The minimum is checked on loan plus collateral.** `CheckRequestStakeFloorFor` (`floors.go` 93) passes a loan
   just under the minimum when the collateral makes up the gap, and the treasury refuses it, every round. Its
   message tells the user to raise the loan by an amount that counts the collateral.
3. **No stake ceiling check.** A loan plus collateral over T is sent and refused.
4. **A `max_factor_ratio` under the network's** (`resolveMaxFactor`, `config.go` 297) signs a factor the treasury
   now refuses, every round.
5. **A lowering in the last window** (after an operator edits `loan`, `seat_rate` or `max_seat_rate`) is refused,
   and with `respond: yes` re-sent up to `maxSends` (3) times, each paying compute gas.
6. **The consent check counts the top-up** (`SeatFeeWithTopUp`, `seatauction.go` 237, and `Consent`,
   `seatbid.go` 131). The treasury no longer charges seat fee on the top-up, so a loan pays at most its seat fee F,
   which `max_seat_rate` already bounds; yet a config with stake or headroom and `max_seat_fee` unset sits out.

Nothing here loses collateral. The costs are request fees, bounced sends and missed rounds.

## In plain terms

After the upgrade every loan must be at least 680,000 GRAM (700,000 a few hours later), and no borrower may stake
more than about 3,060,000 GRAM (3,150,000 later), loan plus collateral. Borrowers who leave `max_stake` and
`max_factor_ratio` at their defaults and bid a loan well inside the limits are not affected. (The default `loan`
of config 17's `min_stake`, 300,000 GRAM, is under the minimum and was already refused.) Those who set a stake cap,
a lower stake factor or a loan near the limits would pay extra request fees or miss rounds.

This release reads the new limits from the treasury and the network, checks every bid against them before
sending, and says in the log which setting to change when a bid would be refused. It sends the cap the treasury
will store, so it no longer re-sends a request that already stands. Against today's treasury it behaves as
v3.0.0, message for message.

Users who do not update can avoid the new size refusals with three settings: `max_stake: "0"`,
`max_factor_ratio: 0`, and a `loan` of at least 700,000 GRAM with `loan` plus `stake` at most 3,055,000 (the
borrower adds about 2,050 GRAM of its own collateral near the ceiling). They should also not edit `loan`,
`seat_rate` or `max_seat_rate` in the last 15 minutes. The consent hold on the top-up (problem 6) stays until
they update.

Decisions needed: see Open questions.

## Definitions

### Concepts

- *Limits mode*: `get_treasury_state` returns 39 values or more. Below 39 the borrower behaves as v3.0.0.
- *Stake ceiling* (`stake_ceiling` in the contract): the most loan plus collateral one request may stake.
- *Last window*: the 15 minutes before `participate_since`.

### Formula parameters

| Symbol | Meaning | Unit | Rounding / range |
|---|---|---|---|
| n | number of values `get_treasury_state` returns | count | integer |
| L_min | index 29 | whole GRAM; × 10^9 for nanoGRAM | uint32 |
| φ | config 17 `max_stake_factor` | 1/65536 | 294,912 on mainnet |
| M | config 17 `max_stake` | nanoGRAM | 10,000,000 GRAM on mainnet |
| T | min(floor(L_min · 10^9 · φ / 65536), M) | nanoGRAM | floor |
| L | `loan_amount` to send | nanoGRAM | as configured |
| H | upper bound on what the treasury will hold: max(collateral, posted) plus the whole value attached for the request fee, slack included (today's `held`, as `CapFits` uses) | nanoGRAM | exact; conservative by at most about 0.8 GRAM |
| c | the user's `max_stake`, 0 for none | nanoGRAM | as configured |
| D | `participate_since` | unix seconds | |

## Decision

In limits mode only. Limits mode is a flag inside the existing seat mode, not a new mode, so a liteserver that
lags between 35 and 39 values does not reset the answer count.

1. **The minimum loan bounds the loan alone.** L ≥ L_min · 10^9, else no send. The message names `borrow.loan`
   and the shortfall in the loan. The check sits where today's `CheckRequestStakeFloorFor` does, after the standing
   check, so a request standing when the minimum is raised is not re-sent for it.
2. **Index 30 is not read, and a moving T re-sends nothing.** For a send, a non-zero c below T is raised to T, as
   the treasury will store it; c = 0 stays 0. A standing request's cap counts as unchanged, in `UnchangedSeat` and
   `settleSeat` alike, when its effective cap is the one we would send: for c > 0, when c ≤ stored (the
   stored cap is never below T when it is sent, and decide applies min(stored, T)); for c = 0, when stored is 0. Decide applies min(stored cap, current T), so a re-send
   would buy nothing. The upgrade, the 700k order, a halter raise and a governor lowering of T therefore cost no
   request fee by themselves; T is sent only when a send is needed for another reason. The rule takes c and T
   separately, never the already-raised cap.
3. **The stake ceiling.** L + H ≤ T, else no send. The check runs before `CapFits`, so a bid near T is never told
   to raise `borrow.max_stake`. The message names `borrow.loan` and `borrow.stake` and computes the shortfall from
   the same H. With `respond: yes` it also says to leave room for answers, about (max_seat_rate − rate) · L. All
   arithmetic on T is big integer: L_min · 10^9 · φ exceeds 2^64.
4. **The signed factor.** A factor under φ means no send, with a message naming `max_factor_ratio: 0`.
5. **No consent check on the top-up.** In limits mode `Consent` is skipped: a loan pays at most F, and
   `max_seat_rate` already bounds F. `SeatFeeWithTopUp` returns F unscaled, also when the top-up is unknown.
6. **No lowering in the last window.** A send that lowers L, or lowers the exact rate (`F_new · L_old < F_old ·
   L_new`, the contract's own test, never the rounded rate), against each of the standing request and our last
   send, the loan and the exact rate compared separately, has the deadline min(close, D − 900), where the close is
   today's `RequestDeadline()`. It goes through the same `PlanSend` path, so its message expires by D − 905 at the
   latest and none is sent after D − 960. A held lowering is a hold, not a retry. "Our last send" counts only while
   `viewPrecedesSend` holds (the treasury has not yet shown the send); `sendRecord` gains the loan it sent.

T is computed on every check from index 29 and config 17 of the same block. A failed read of config 17 in limits
mode holds the send, as an unreadable treasury does today.

## Changes

- `borrower/floors.go`: limits-mode floors (L_min, T); `FloorCap` against T; the loan-alone check and message.
- `borrower/config.go`: read config 17 `max_stake` beside the factor in `loadBlockchainConfig`.
- `borrower/process.go`: the ceiling check before `CapFits`, the factor check; the cap rule in `UnchangedSeat`
  (`request.go`) and `settleSeat`; the last-window deadline in `PlanSend` (`rules.go`).
- `borrower/seatbid.go`: `Consent` skipped in limits mode.
- `borrower/process.go` `sendRecord`: the loan sent, for Decision 6.
- `borrower/seatauction.go`: `SeatFeeWithTopUp` unscaled in limits mode.
- Tests; `borrower.yaml` comments (the `loan` floor is the loan alone; a non-zero `max_stake` now binds only if T
  rises between the send and decide, since the treasury stores at least T); README (floors and the seat fee auction);
  `CHANGELOG.md`.

## Invariants

- At n ≤ 38 every message is the one v3.0.0 sends (golden bodies unchanged).
- In limits mode every send has L ≥ L_min · 10^9, L + H ≤ T, a signed factor ≥ φ, and a `max_stake` of 0 or ≥ T.
- No send is retried after a refusal the borrower could have predicted from these checks.

## Compatibility

- Today's treasury (35 values): unchanged.
- Upgrade day: a request standing at the upgrade keeps the cap the old code stored. The first send after the
  upgrade uses T.
- Rollback of the treasury: the borrower falls back to v3.0.0's behaviour at 35 values. A capped borrower then
  re-sends up to twice (once when the stored T differs from its cap, once when the governor restores the old
  floor), one request fee each; accepted.
- Config files load unchanged. No new keys.

## Acceptance criteria

- [x] `TestLimitsModeByLength`: n = 35 and 38 behave as v3.0.0; n = 39 and 40 are limits mode.
- [x] Existing golden tests pass unchanged at 33 and 35 values.
- [x] `TestStakeCeiling`: T is 3,060,000 GRAM at L_min 680,000 and 3,150,000 at 700,000 with mainnet config 17; M
      binds when φ is raised.
- [x] `TestMinLoanIsTheLoanAlone`: L_min 700,000, loan 699,999 with 2,000 of stake is not sent, and the message
      asks for 1 more GRAM of loan.
- [x] `TestCapStoredAsCeiling`: `max_stake` 2,600,000 with T 3,060,000 sends T; `max_stake` 0 sends 0. Standing
      caps of 2,500,000 (stored before the upgrade with c = 2,000,000), 2,600,000 and 3,060,000 read unchanged
      at T = 3,060,000 and again at T = 3,150,000, and a cap stored at 3,150,000 with c = 2,600,000 after T falls
      to 3,060,000: nothing is re-sent, in `UnchangedSeat` and `settleSeat`. c raised above the stored cap, and
      c = 0 against a stored cap, are re-sent.
- [x] `TestCeilingRefusesOversizedStake`: loan 3,059,000 with 2,000 of stake at T 3,060,000 is not sent; a loan
      with L + collateral = T exactly is not sent (the slack would push it over); the message's suggested loan,
      applied, passes the check and the contract's `loan + stake_amount ≤ T`. T at L_min 700,000 does not wrap.
- [x] `TestFactorUnderNetwork`: `max_factor_ratio` 3.0 with φ 4.5 is not sent in limits mode; sent at 35 values.
- [x] `TestNoConsentOnTopUp`: limits mode, stake 1,000 GRAM, `max_seat_rate` 60, `max_seat_fee` unset, loan
      700,000: sent. At 35 values the v3.0.0 hold stands.
- [x] `TestNoLoweringInLastWindow`: with the close extended to D, a lower loan or exact rate at D − 905 is held
      (its message could land inside the window); at D − 1,000 it is sent with an expiry no later than D − 905; a
      raise at D − 600 is sent; with the close at its base value (D − 14,400, not extended), a lowering at
      D − 7,200 is held; a raised loan at a rate that rounds equal but is exactly lower (standing
      700,000.000000001 GRAM at 50/M, new 700,001 GRAM) is held.
- [x] `make test` passes.

## Out of scope

- Modelling the tail fill in the borrower's view of the book.
- fleet-borrower (its own spec), gauge, poker, sdk.

## Open questions

Decided by the owner on 2026-12-15: the recommended answer to each question below.

1. **Release timing: decided by the owner on 2026-12-15.** v3.1.0 is released before the treasury upgrade, with an
   announcement that also gives the three settings for anyone who cannot update in time.
2. **The last-window hold (Decision 6): in or later?** It only matters after an operator edits the config inside
   the last 15 minutes, and costs compute gas, not request fees. Recommended: in, it is about 20 lines.
3. **Limits mode once seen: sticky or per read?** (a) Sticky in the process, as fleet-borrower does: a lagging
   liteserver that still shows 35 values right after the upgrade cannot make a pass use the old rules (cap raised
   to index 30, floor on loan plus collateral), whose bid could be refused; a treasury rollback then needs a
   restart of the borrower, which the rollback announcement would say. (b) Per read: a rollback needs nothing, but
   a lagging read can cost a refused send (gas) or a missed answer. Recommended: (a); a rollback is rare and
   announced, a lagging liteserver is not.
