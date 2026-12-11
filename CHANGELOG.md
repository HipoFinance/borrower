# Changelog

Newest first. What changed, why, and what was declined or left open.

## Unreleased: v3.0.0, the treasury's seat fee auction

The treasury's next release ranks bids by the seat fee per GRAM lent and refuses the old
`request_loan` (exit code 107). Every bid of an earlier version bounces from then on. The spec is
`specs/seat-fee-auction.md`. Tag it right after the treasury upgrade.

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
