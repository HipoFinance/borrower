# Seat fee support

**Status:** implemented (release pending; diff audited twice, safe after the consent fix)

## Goal

The Hipo treasury's next release (contract specs `docs/specs/2026-12-01-seat-fee.md` and
`docs/specs/2026-12-02-explicit-seat-fee.md`) charges each staked loan a flat seat fee, requires a bid's
collateral to cover it, and requires every bid to state it in the request. This borrower must work
with the treasury before that release and after it, at a fee of 0 and above, with nothing for the
operator to switch on the day of the upgrade.

## In plain terms

After the upgrade the treasury publishes a seat fee (0 at first). For every loan it lends, it charges
the borrower that fee out of what it would get back, and it refuses a bid whose collateral does not
cover the fee or which does not write the fee in the message (exit code 112).

The borrower will read the fee from the treasury on every pass. Against the current treasury there is
no fee and nothing changes: requests are exactly what they are today. When the fee is above 0, each
request carries it as extra collateral and states it after `max_stake`. The dry run and the send lines
show the fee, the README explains it, and operators get a clear "update before the seat fee" notice,
as they did for the soft close.

This borrower never shrinks after the close, so it always states the treasury's current fee. A wrong
amount only makes the treasury refuse the request and send the collateral back; the risk is a missed
round, not lost money. No decisions needed.

## Definitions

**Concepts**

- *Seat fee*: `get_treasury_state` index 31, in nanoGRAM. A treasury before the release returns 31
  values and has no index 31: the fee is read as 0.
- *Stored seat fee*: the trailing `seat_fee:Coins` after `max_stake` in a stored request, absent in
  requests stored before the release.

## Context

- `loadTreasuryState` (borrower/process.go:736-800) reads by index with lower-bound length checks only;
  the auction floors (borrower/floors.go:25-42) show the pattern: nil when the tuple is too short.
- `RequestBody` (borrower/request.go:66-81) is the only body builder; one send pipeline
  (process.go:206-516) covers the first bid, answers and re-sends.
- Collateral: `RequestValue` / `CollateralFor` / `SizeRequest` (request.go:51-126).
- `LoadRequest` (request.go:29-42) ignores trailing bits, so stored requests with the fee still parse.
- Refusals are not decoded; a request missing after a send is re-sent, at most 3 times
  (process.go:386-397, 527).

## Approach

1. Read index 31 as the seat fee when the tuple has it, else 0 (`seatFeeIndex`, beside the floors).
2. Add the fee to `CollateralFor` / `RequestValue`, so sizing, the balance check, the stake floor check
   and the cap check all count it.
3. `RequestBody` appends `seat_fee` after `max_stake` only when the fee is above 0, so a request to the
   current treasury, or at fee 0, is unchanged.
4. `LoadRequest` reads the stored seat fee when present (for logs and tests).
5. **Consent** (amended 2026-12-04 after the money audit): `borrow.max_seat_fee`, the most seat fee the
   operator agrees to pay per loan, default 0. While the treasury's fee is above it, nothing is sent and
   the log says why, so a fee raised by the governor is never paid without the operator's consent.
6. Log the fee in the dry-run and send lines; when a request is not standing after a send and the fee
   is above 0, the message names the seat fee (re-read every pass) as a possible cause.
7. README: the fee in "Pricing a bid", "Capping your stake" and "Collateral"; a new "Update before the
   seat fee" notice; `borrower.yaml` comment on `max_stake`. CHANGELOG entry; release v2.5.0.

## Changes

- `borrower/process.go`, `borrower/floors.go` (or a new `seatfee.go`), `borrower/request.go`, tests
  beside them, `borrower.yaml`, `README.md`, `CHANGELOG.md`.

## Acceptance criteria

- [x] With a 31-value state, the request body and the value sent are exactly what v2.4.0 builds (test).
- [x] With a fee F > 0: the body carries F after `max_stake`, equal bit for bit to the treasury repo's
      own request builder for the same values (fixture test); the collateral is v2.4.0's plus F.
- [x] `LoadRequest` reads cells with and without the stored seat fee.
- [x] `make test` and `go test -race ./...` pass (local; CI not yet run, nothing pushed).
- [x] With `borrow.max_seat_fee` unset, a fee above 0 sends nothing; a fee equal to the setting is sent,
      1 nanoGRAM above it is not (`TestMaxSeatFeeIsTheOperatorsConsent`).
- [ ] Release v2.5.0 is published with its binaries, and the README tells operators to update before
      the treasury's seat fee release.

## Risks & rollback

- A wrong fee or collateral: the treasury refuses and returns the collateral; the operator misses a
  round. Rollback: run v2.4.0 again (fine until the treasury's fee is raised above 0).

## Out of scope

- Shrinking after the close (declined earlier); decoding treasury exit codes.

## Open questions

None.
