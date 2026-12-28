# Changelog

Newest first. What changed, why, and what was declined or left open.

## v3.3.0 (2026-12-28): Rates only go up

The treasury's next release (contract `d4d3478`) refuses a change that lowers the rate of a standing request, and
one that raises it by less than 1 GRAM per 1,000,000 lent in the last 15 minutes before the close. In return a change
costs about 0.02 GRAM instead of the whole request fee of about 0.73 GRAM, plus the time it adds to the
auction. This version checks every change against these rules before it sends. The spec is `specs/firm-rates.md`.

- **Update before the treasury's next release.** v3.2.0 and earlier can send changes that are refused from then
  on, and after three of them they stop for the round. This version works with the treasury before and after
  the release. No getter tells the two apart, so it keeps to the new rules from the start.
- **A lowered `seat_rate` or `max_seat_rate` counts from the next round.** A standing request keeps its rate and
  the log says so. v3.2.0 re-sent it at the lower rate, also past `max_seat_fee`. That exception is gone.
- **A changed `loan`, `max_stake` or `stake`, and a resend after the pool floor fell,** keep the rate of the
  request, rounded up, and go out only while they can land before the last 15 minutes before the close: signed
  until 950 s before it, expired by 930 s before it.
- **A change that cannot be sent no longer stops the answers.** Whatever the reason (the time, the ceiling, the
  wallet's balance, a limit of the treasury), an outbid is answered on the standing request's own loan and
  `max_stake`, with only the collateral the treasury needs beyond what it holds.
- **An answer in the last 15 minutes raises by at least 1 per million,** also with a smaller `answer_step`, and is not
  sent when `max_seat_rate` leaves less room.
- **One send at a time.** While a request is on its way, only the same loan and seat fee may be sent again. The
  wait ends when it shows, 30 s after its message expired by the time of the block that was read, or sooner when
  the wallet's seqno shows that it was never accepted. A send counts as landed by the terms it carried, no longer
  by the configured ones, so answers that go out beside a waiting change are not taken for refused.
- **Passes:** while answering, every 15 s from 20 minutes before the close, with one at 965 s, and one 8 s after the
  expiry of a send that has not shown. After a failed pass the same times hold, once the
  round's close has been read.
- **Config:** no new keys. The README and the `borrower.yaml` comments for `seat_rate`, `max_seat_rate`,
  `answer_step` and `respond` are updated.
- **Declined:** switching on the rules by the treasury's code hash, which would need an update for each later
  release, and attaching less than the whole request fee to a change, which today's treasury would take from the
  collateral.
- **Left open:** an answer signed about 245 s before `participate_since`, lost while the rival bids again, can still
  cost the round. A treasury before the seat fee auction is bid on exactly as before.

## v3.2.0 (2026-12-22): The treasury's recovery release

The treasury's recovery release (contract `d99b494`) keeps `get_treasury_state` at 39 values but changes
what two of them mean. Index 34, the pool floor rate, is no longer set directly by the governor: it is the
pool's share of the higher of the last two measured rates (indices 35 and 36), and it moves after each
settlement, at most 25% up or 10% down, also while bids are open. The governor can still move it in one
step by resetting those rates (`set_deposit_pricing`) or changing the reward share. Index 30 becomes the stored maximum
stake, in whole GRAM, 0 for none.

- **Raise `max_pool_floor_rate` if you set 586, or if you stay on v3.0.0 or v3.1.0.** Read from the chain
  on 2026-12-22, the floor goes from 570 to about 617 per 1,000,000 lent the moment the release lands, so
  a config that names 586, and both earlier versions on their default of 586, stop bidding then. Update,
  or set it, before the release. Those versions also do not read the stored maximum stake (below).
- **The default `max_pool_floor_rate` is now 1,250**, up from 586. That is a little over twice the
  floor at the release and above three of the largest rises in a row by settlement. It still guards
  against a governor reset of the rates and against a broken reading.
- **A standing request keeps its own pool floor when the floor rises.** The treasury stores each request's
  `min_payment` and settles the loan on it, so the standing check sizes the collateral on the stored value,
  and a floor that rose after a settlement no longer causes a re-send and another request fee. A floor that
  fell does, when the request's `min_payment` drops by at least one request fee: the request is sent again at
  the lower floor. A performing loan pays the larger of its share and nine tenths of the stored value, so
  the lower floor saves money only in a round that earns more than a tenth below the old rate, or for a loan
  that is not elected, and then a 10% fall saves tens of GRAM per million. In other rounds the resend costs
  one request fee. The owner keeps it as insurance (2026-12-22). A higher fine (config 40) still needs a
  top-up.
- **The stored maximum stake lowers the stake ceiling.** In limits mode index 30 is read as the third
  term of the ceiling, never as the retired stake cap floor, which would have raised `max_stake` to it.
  The 0 of today's treasury adds nothing, so one reading serves both versions.
- **Config:** no new keys. The README (what you bid, the seat fee auction, the advice for those who do not
  update) and the `borrower.yaml` comment for `max_pool_floor_rate` are updated.
- **Left open:** the release's batch settlement (`settle_parked_loans`) and the fine charged on a
  settled loan are not read here; this borrower does not parse settlement logs.

## v3.1.0 (2026-12-15): The treasury's loan size limits

The treasury's next release (contract `e216cc1`) refuses a loan under a minimum (index 29 of
`get_treasury_state`, 39 values now), a stake over a ceiling, a signed factor under the network's, and
any lowering of the loan or the seat fee in the last 15 minutes before `participate_since`. v3.0.0
would re-send, bounce or miss rounds with some configs. The spec is `specs/treasury-bundle-2026-12.md`.

- **Limits mode** is 39 values or more, inside seat mode. Against 35 values every message is v3.0.0's,
  byte for byte. Once 39 values have been read, a shorter reply holds the bid with an alert, as for the seat
  fee auction; restart the borrower after a rollback of the treasury.
- **The minimum loan is on the loan alone.** The check no longer counts collateral, and the message
  says how much more `borrow.loan` to set. Index 30 is not read.
- **The stake ceiling** is min(minimum loan x config 17's `max_stake_factor`, config 17's `max_stake`),
  in big integers. A loan plus the collateral and request fee over it is not sent. The message gives the
  loan that fits, and with `respond: yes` says to leave room for answers.
- **`max_stake` below the ceiling** is sent as the ceiling, as the treasury stores it. A standing request
  counts as unchanged when the configured cap is no more than the stored one (and 0 only against 0), so
  the upgrade, a new minimum or a change of the ceiling cost no request fee.
- **A `max_factor_ratio` under the network's** is not sent; the message says to set 0.
- **No consent check on the top-up** in limits mode: the treasury charges seat fee on the loan only.
- **No lowering in the last window.** A send that lowers the loan, or the exact rate, against the standing
  request or a send not yet in the view is held from `participate_since` - 900 s on, through the same
  expiry rule as the close. A raise is not held.
- **Config:** no new keys. Comments for `loan` and `max_stake` and the README (floors, seat fee
  auction, what `max_stake` does now) are updated.
- **Declined or left open:** modelling the tail fill in the borrower's view of the book. fleet-borrower,
  gauge, poker and the sdk are separate. The last-send comparison of the lowering rule cannot trigger
  today: the pass already waits while the view precedes the send.

## v3.0.0 (2026-12-11) — The treasury's seat fee auction

Since the treasury upgrade of 2026-12-11 19:38 UTC, bids rank by the seat fee per GRAM lent and the
old `request_loan` is refused (exit code 107). Every bid of an earlier version bounces. The spec is
`specs/seat-fee-auction.md`.

- **One binary, both treasuries.** The mode is chosen on every pass from the length of
  `get_treasury_state`: 35 or more values is seat mode, 31 to 34 is exactly v2.5.0 with no new
  refusals, fewer is no bid. Round memory resets when the mode changes, so a bid refunded at the upgrade
  is not counted as a refused send or an answer.
- **No way back inside a process.** Once the upgraded treasury has been read, a shorter reply (a lagging
  liteserver) holds the bid with an alert line instead of sending the old message or forgetting a send
  that is not yet visible. Restart the borrower after a treasury rollback. The send record keeps its
  guard across a mode change.
- **The new bid.** `request_loan_v2` carries the seat fee instead of `min_payment`. The pool's floor
  is the treasury's. The default bids the treasury's minimum rate; the fee is rounded up.
- **Consent, since the bid no longer states what the pool is paid.** `max_seat_rate` has no default,
  so nothing is sent until it is set. `max_pool_floor_rate` defaults to 586 per 1,000,000, so a raise of
  the pool floor pauses the bids until the operator agrees. `max_seat_fee` bounds the seat fee including
  top-up whenever own stake, `topup_headroom` or collateral already posted could buy top-up.
- **Collateral** comes from a closed form with the fines of config 40 (absent on mainnet: 101 GRAM and 0), checked once against
  `get_max_punishment`. `topup_headroom` is new and defaults to 0.
- **Answers** step by `answer_step` and the step doubles with each answer in a round (the count is
  capped at 12 in the formula), so the borrower with the higher cap ends on top. The restart recount reads
  `request_loan_v2` bodies.
- **Rates** are written in GRAM per 1,000,000 lent and parsed exactly from decimal text.
- **Safety of the round messages.** `Process()` reads only index 7 of `get_treasury_state`, so a change
  in any other value cannot stop `participate_in_election`, `vset_changed` or `finish_participation`.
- **Config:** `min_payment` may be empty, and is ignored in seat mode. New keys: `seat_rate`,
  `max_seat_rate`, `max_pool_floor_rate`, `answer_step`, `topup_headroom`.
- **Declined or left open:** shrinking after the close, sizing headroom automatically up to
  `max_stake`, and decoding the treasury's exit codes. A dry run against a live pre-upgrade host was not
  run here.

## v2.5.0 (2026-12-04) — The treasury's seat fee

The treasury's next release lets the governor charge each staked loan a flat seat fee (0 at first).
Once it is above 0, the bid's collateral must cover it and a request that does not state it after
`max_stake` is refused (exit code 112). The spec is `specs/seat-fee.md`.

- **Works with both treasury versions.** The fee is `get_treasury_state` index 31. A treasury that
  returns 31 values has none: the fee is 0, and the request and its value are exactly v2.4.0's.
  Nothing for the operator to switch on while the fee is 0.
- **Consent: `borrow.max_seat_fee`.** The most seat fee the operator agrees to pay per loan, in GRAM.
  While the treasury's fee is above it, nothing is sent and the log says why. Unset, it is 0: no seat
  fee is accepted until the operator sets it (a money audit found the borrower would otherwise follow any
  fee the governor sets, up to the contract's 1,000 GRAM).
- **Collateral and request.** The fee is added to the collateral, so sizing, the balance check, the
  stake floor and the cap check all count it. It is written after `max_stake` only when above 0. It is
  read on every pass, so a fee that changes is stated as changed in the next request.
- **Logs.** The dry run and the send show the fee when it is above 0. A request that is not standing
  after a send names the seat fee as one possible cause, since refusals are not decoded.
- **Setup:** the README says to update to v2.5.0 before the treasury's seat fee is raised above 0;
  earlier versions keep working while it is 0, and their requests are bounced once it is not.
- **Declined:** shrinking after the close, and decoding the treasury's exit codes.

## v2.4.0 (2026-11-22) — Bidding under the treasury's soft close

The treasury's soft close ends the loan auction about four hours before `participate_since`. A
request in the last 15 minutes before the close moves the close 15 minutes later, never past
`participate_since`. After the close, a borrower can only shrink its own request. This release
makes the borrower bid correctly under those rules, and lets an operator answer outbids. The spec
is `specs/soft-close-answers.md`.

- **Works with both treasury versions.** The new rules apply once the treasury's `get_auction_close`
  answers. Only exit code 11 means the getter is absent. Against today's treasury, the borrower
  behaves as before.
- **Sends stop before the close.** Nothing is sent within 60 s of the close, and every message
  expires at most 5 s before it. The expiry is checked on the signed message.
- **Optional answers.** These `borrow` keys are new:
  - `respond` (default `no`);
  - `max_min_payment` (default: `min_payment`, so nothing is raised);
  - `max_responses` (default 10);
  - `ignore` (the operator's other borrower wallets).

  With `respond: yes`, a request that ranks above yours is answered at one efficiency step above
  it, up to the ceiling. The answer count is rebuilt from the wallet's transactions after a
  restart. An operator who doesn't change the yaml gets exactly the previous behaviour.
- **Setup:** the README now says to update to v2.4.0 before the treasury's soft-close upgrade, since
  v2.3.0 and earlier may send after the close and lose the round (the collateral is bounced back).
- **Declined:** shrinking after the close, and estimating whether a rival's loan can actually be
  lent. A rival can push you to `max_min_payment` with a request the pool will never lend, so set
  that ceiling no higher than you would pay in any round. The README says so.
