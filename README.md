# Borrower

Borrower is a utility for TON blockchain validators to request loans from hGRAM: Hipo liquid staking protocol.

If you're a node operator, but you don't have enough GRAM to stake, you're at the right place. With Borrower you can request a loan from [hGRAM](https://github.com/HipoFinance/contract), validate blocks, and earn a reward for your service.

Before moving forward, first read the documentation of [hGRAM contract](https://github.com/HipoFinance/contract).

## Validating Blocks

TON blockchain is a Proof-of-Stake (PoS) blockchain. That means that in order to create new blocks, you don't have to buy expensive hardware and pay a lot of money for electricity to produce lots of hashes, like Bitcoin miners. Instead, you have to stake your money for a fixed period of time and use a generally available server to participate in block creation.

PoS blockchains reward their validators for their service, and in TON, every new block that is created will generate some GRAM that will be distributed between validators. In addition, transaction fees paid by blockchain users will be distributed between validators.

Now, to start validating, you need access to a large sum of GRAM, like 300,000 GRAM or more. If you don't have access to that, you're at the right place. Borrower helps you in requesting a loan from hGRAM treasury. hGRAM treasury is the place where other users put their GRAM to help validators like you, and in return they want a portion of the rewards. We refer to these users as stakers.

If your loan request is accepted, you'll be given at least the requested amount, so that you can use it to participate in elections for the next round, and assuming you win in the election, your node will start to validate blocks for a fixed period of time, like 18 hours.

To prevent validators from doing nasty things to the blockchain, after a round of validation, there is a period of time (like 9 hours) that validators may be punished. This process is done by other validators, and they might propose to punish a rogue validator. So, in order to validate, you have to bring the maximum possible punishment for your requested loan when asking for it. This way, hGRAM won't have to pay the punishment from stakers' pocket. At the time of writing, the maximum punishment is 101 GRAM.

### Competition Between Validators

The treasury is permission-less: anyone can request a loan. When there are more requests than GRAM
to lend, the treasury decides who gets one. This section describes exactly how, so that you can
price a request instead of guessing. The authoritative source is `decide_loan_requests` and
`recover_stake_result` in [the contract](https://github.com/HipoFinance/contract), and its
[integration guide](https://github.com/HipoFinance/contract/blob/main/docs/integration.md).

#### Update to v3.0.0

The treasury's upgrade of 2026-12-11 changed the loan auction. Bids rank by the seat fee per GRAM lent, and the
old `request_loan` message is refused (exit code 107) and bounced. Earlier versions send only that
message, so every bid they make now bounces: the collateral comes back, but the round
is lost.

v3.0.0 bids under both the old and the upgraded treasury. It reads
the treasury on every pass and picks the rules from what it sees. Against the old treasury it sends
exactly what v2.5.0 sends. Against the upgraded one it sends the new message. Once it has read the
upgraded treasury it never goes back to the old rules in the same process: a shorter reply is treated
as a failed read (a lagging liteserver), and the log says so. If the treasury itself is rolled back,
restart the borrower. Going back to v2.5.0 yourself works only while the treasury still has 33 values.

After the upgrade the borrower sends nothing until you set `borrow.max_seat_rate`, the most seat fee
you agree to pay per 1,000,000 GRAM lent. See *The seat fee auction* below.

#### Update to v3.1.0

The treasury's next release sets a minimum for the loan and a ceiling for the stake. The borrower reads
both on every pass and checks every bid before it sends. With 39 values from `get_treasury_state` it:

- Refuses a loan under the minimum, counted on the loan alone. The minimum is index 29, in whole GRAM
  (680,000 at the upgrade, 700,000 after a second order of the governor). Collateral does not make up a
  shortfall, and the log says how much more `loan` to set.
- Refuses a stake, loan plus collateral (the request fee included), over the stake ceiling. The
  ceiling is the smaller of the minimum times config 17's `max_stake_factor`, and config 17's `max_stake`
  (3,060,000 GRAM at 680,000, 3,150,000 at 700,000). The log says how much `loan` to lower, and with
  `respond: yes` to leave room for answers, since a raised seat fee needs more collateral.
- Refuses a `max_factor_ratio` below the network's factor. Set it to 0.
- Sends a non-zero `max_stake` below the ceiling as the ceiling, which is what the treasury stores, and
  does not re-send a request that already stands when the ceiling moves.
- Asks no consent to the top-up. The treasury no longer charges seat fee on it, so a loan pays at most
  its seat fee, which `max_seat_rate` bounds. `max_seat_fee` is not checked against it.
- Does not send a request that lowers the loan or the seat fee per GRAM in the 15 minutes before
  `participate_since`, where the treasury refuses it. This matters only when you edit `loan`,
  `seat_rate` or `max_seat_rate` in that time. v3.3.0 is stricter, see *Update to v3.3.0*.

Against today's treasury (35 values) it sends what v3.0.0 sends. Once it has read 39 values it treats
a shorter reply as a failed read, as it does for the seat fee auction. After a rollback of the treasury,
restart it.

If you do not update, three settings keep v3.0.0 clear of the new size refusals: `max_stake: "0"`,
`max_factor_ratio: 0`, and a `loan` of at least 700,000 GRAM with `loan` plus `stake` at most
3,055,000. The borrower adds collateral of its own for the pool floor, the seat fee and the fine, about
2,050 GRAM near the ceiling at 50 GRAM per million, and more at a higher seat rate or after answers, so
the 5,000 GRAM margin covers it with room. Also do not edit `loan`, `seat_rate` or `max_seat_rate` in the
15 minutes before `participate_since`.

If you stay on v3.0.0 or v3.1.0 through the treasury's recovery release, change two more things before it
lands. Set `max_pool_floor_rate` (to 1250, say): both versions default to 586, and the floor goes to about
617 per 1,000,000 at the release, so they stop bidding then. And neither reads the maximum stake the
governor may store at index 30: with a maximum of 3,000,000 GRAM, keep `loan` plus `stake` at most
2,995,000, or the treasury refuses the request, up to three times a round.

#### Update to v3.3.0

**Update before the treasury's next release.** That release sets three rules for a change to a request that
already stands in the round:

- The seat fee per GRAM lent can never go down.
- In the last 15 minutes before the close, any change must raise it by at least 1 GRAM per 1,000,000 lent. A
  bid in those minutes moves the close to 15 minutes later, so once they have started they last until bidding
  ends, which can be hours.
- A change costs about 0.02 GRAM instead of the whole request fee of about 0.73 GRAM. One that moves the
  close also pays for the time it adds, and never more than the whole request fee in total.

The treasury refuses a change that breaks one of the first two rules. The coins come back, less gas, and the
old request stays. v3.2.0 and earlier can send such changes, and after three refused ones they send nothing
more in that round. v3.3.0 checks every change against the rules before it sends:

- If you lower `seat_rate` or `max_seat_rate` while a request of yours stands, the request keeps its rate for
  that round. The new setting counts from the next round, and the log says so.
- If you change `loan`, `max_stake`, `stake` or `topup_headroom`, the request keeps at least the rate it has.
  The change goes out only if it can land before the last 15 minutes, so the last moment to send it is about 16
  minutes before the close. After that it waits for the next round. A lower `loan` also has to land before the
  last 15 minutes before `participate_since`, even when the rate goes up.
- While a change waits, whether for the time, the wallet's balance or a limit of the treasury, the
  request that stands is still defended. With `respond: yes` an outbid is answered with that request's own
  `loan` and `max_stake`.
- An answer in the last 15 minutes goes up by at least 1 GRAM per 1,000,000 lent. If `max_seat_rate` leaves no
  room for that, no answer is sent.
- While a request of yours is on its way and the treasury does not show it yet, only the same request may be
  sent again. A different one waits until it shows, or until its message has expired.

You can update now. No getter says whether the new rules are in force, so v3.3.0 always keeps to them. Until the
release it is a little stricter than the treasury asks: it does not lower a rate, or change a loan in the
last 15 minutes, although the treasury still takes both. A change still costs the whole request fee until then.

#### What you bid

Against a treasury before the seat fee auction, a request carries three numbers you choose:

- **`loan`**: how much GRAM you want to borrow. Together with your own `stake` it must reach the
  network's `min_stake` (config 17), though in practice the smallest stake the elector actually
  elects is much higher than that, and a stake below it earns nothing.
- **`min_payment`**: what you promise the pool for the loan. It is best read as a rate: see
  *Pricing a bid* below.
- **`max_stake`**: the most your loan will stake in total: `loan`, plus whatever leftover the
  treasury adds to it, plus your collateral (your own `stake` included), or 0 for no cap. See
  *Capping your stake* below.

Against the upgraded treasury, `min_payment` is gone from the bid. A request carries `loan`, the
**seat fee** you offer Hipo for it, and `max_stake`. The pool's part is a floor the treasury sets for
every loan, so validators compete on the seat fee alone. In `borrower.yaml` you do not write the fee
itself but a rate, in GRAM per 1,000,000 GRAM lent, and the borrower works out the fee for your loan.
By default it bids exactly the treasury's minimum rate. `min_payment` and `max_min_payment` are
ignored there, and `min_payment` may be left empty.

The **reward share** is not part of the bid. The treasury sets one value for every loan
(`reward_share`, out of 65535, index 26 of `get_treasury_state`), and a request that tries to name
its own is refused. This borrower reads it from the treasury, so there is nothing to configure; an
old `reward_share` or `validator_reward_share` key left in `borrower.yaml` is ignored. It needs a
treasury from 21 September 2026 or later, when the share became the protocol's.

#### How requests are ranked and accepted

At the upgraded treasury, requests are ranked on the **seat fee rate**, `seat_fee / loan`, highest
first. The rate is compared as `floor(seat_fee × 2^48 / loan)`, so two rates closer than 2^-48 per
nanoGRAM tie. On a tie the smaller loan goes first (the loan rounded down to units of about 1,100
GRAM), and in the same bucket the lower address. A rate of 1/256 per GRAM or more is refused.

Before the upgrade, requests are ranked on **efficiency**, `min_payment / loan`, with both rounded
down first: `min_payment` to units of about 1.07 GRAM and `loan` to units of about 1,100 GRAM. On a
tie the smaller loan goes first. The borrower logs your bid's efficiency when it sends a request.

In both, the treasury serves requests in that order. **A request that does not fit in what is left
is skipped, and the next one is tried**, so a lower-ranked request still wins if it fits. Rank only
decides the order of service. Whatever is left after the accepted requests is added to them (the
*accrued* amount, or top-up), each at its own rate. While no `max_stake` binds, the shares are
proportional to `loan`. A loan that reaches its cap, or the room its collateral covers, takes no
more, and what it cannot take goes to the accepted loans with room, so the pool stays fully lent
unless every accepted loan is at its limit.

#### The auction floors

Since the treasury's auction-floors release (deployed on 29 September 2026), `request_loan` enforces
three governor-set floors. At the upgraded treasury, `min_efficiency` reads 0, because the bid no
longer carries `min_payment`; the other two stay, and two new values replace it. They are the last three values of `get_treasury_state` (indices 28-30),
and each is 0 when off:

- **`min_efficiency`**: a bid whose efficiency is below it is refused and its collateral bounced.
- **`min_request_stake`**: a request whose `loan` + collateral is below it, in whole GRAM, is refused
  the same way.
- **`stake_cap_floor`**: a non-zero `max_stake` below it, in whole GRAM, is not refused. It is raised
  to the floor and stored raised.

Those are the floors up to 35 values. With 39 values (v3.1.0, see *Update to v3.1.0*), index 29 is the
minimum loan, counted on the loan alone, and index 30 is retired and not read. The stake ceiling
replaces the cap floor.

The borrower reads them on every pass. If a bid would be refused, it does not send it. It says which
floor, and what to set instead: the smallest `min_payment` that reaches `min_efficiency` for your
`loan`, or how much more `loan` (or `stake`) you need. A `max_stake` below the cap floor is sent as
the floor, and the borrower logs that it was raised. That way the request the treasury stores
matches the one the borrower sent, and is not replaced for another request fee on every check. The
sample `borrower.yaml`'s zero defaults, with `min_payment` 0 and a `loan` of the network's
`min_stake`, clear none of the floors, so set both.

At the upgraded treasury the last two values of `get_treasury_state` (indices 33 and 34) are the
**minimum seat rate** (50 GRAM per 1,000,000 lent when it started) and the **pool floor rate** (about
586 per 1,000,000 when it started). A bid below the minimum is refused (exit code 114). Every loan owes
the pool its floor, `ceil(pool_floor_rate × loan / 10^9)`. The governor may change the minimum seat rate
in the fee-change window. Until the treasury's recovery release the governor sets the pool floor rate
too. From that release the treasury works it out (the governor can still reset the rates it comes from): the pool's share of the higher of the last two measured
rates, about 617 per 1,000,000 at the release. It can then move after each settlement, at most 25% up or
10% down, also while bids are open. A request keeps the `min_payment` it was placed with. When the floor
rises, the borrower leaves a standing request as it is; when it falls by enough that the request's `min_payment`
drops by at least one request fee, the borrower sends the request again at the lower floor, since the pool is
paid on the stored value. That is a change like any other, so it goes out only while it can land before the last 15
minutes before the close. The borrower bids at least the minimum, and it refuses to send while
the pool floor rate is above `max_pool_floor_rate` (see *The seat fee auction*).

Requests are public the moment they land. Replacing a request keeps your collateral: the borrower sends only
the request fee and whatever the posted collateral falls short of. Until the treasury's next release a
replacement costs the whole request fee, about 0.73 GRAM. From that release it costs about 0.02 GRAM, plus a
share of the request fee for the time it adds when it moves the close: the whole fee at most, for a full 15
minutes. The borrower attaches the whole fee either way. What the treasury does not charge stays as collateral
and comes back with it.
After every send it checks, two minutes later, that the request is actually standing, and sends again
if the treasury refused it -- at most three times a round.

#### The soft close and answering outbids

Treasuries with the soft close (the `get_auction_close` getter) turn the auction into an ascending one:

- New requests and price changes stop at the close **E**, normally four hours before
  `participate_since` (**D**).
- A request in the last 15 minutes before E moves E to 15 minutes after it, never past D. So an
  outbid always leaves 15 minutes to answer, and the auction ends later while people keep answering.
- Between E and D a request can only be shrunk; anything else is refused.
- A round with no request yet accepts a first bid until D.

**Update to v2.4.0 or later before the treasury gets the soft close.** v2.3.0 and earlier know only
the old rules, so they may send after the close; the treasury then refuses the request and bounces it.
The collateral comes back, but the round is lost. v2.4.0 works with the treasury before and after the
upgrade, so you can update now.

The borrower switches to these rules, round by round, as soon as the getter answers. Only a missing
getter (exit code 11) means the old rules, where bidding closes at `participate_since` and the
borrower stops sending three minutes before it. Any other error is a failed read and is tried again,
and once the getter has answered in this process the borrower never goes back to the old rules. A
restart forgets this and learns it again from the first answer.

Under the new rules the borrower sends nothing in the last 60 seconds before the close (E, or D while
the round has no request). Every request message expires at most five seconds before the close, and at
most three minutes after it is built, so a message that is delayed expires instead of landing late. The
borrower reads the expiry back from the signed message and builds it again if the wallet's own network
reads made it too late. A request that lands too late is refused and its value bounced; only gas is
lost.

By default the borrower still sends its configured bid once and checks it stands, now before the new
close. To compete, set `respond: yes` and `max_min_payment`, the most you are willing to promise (at
the upgraded treasury, `max_seat_rate`, and see *The seat fee auction* for how its answers step):

- Every 60 seconds (every 15 seconds in the last 15 minutes before E, or the last 20 minutes in the seat fee
  auction, and after E until D, because a last-second request may have moved E) it reads the round. When another
  request ranks above yours, it replaces yours with one at the smallest `min_payment` that ranks above
  the highest such request your ceiling can beat. A request priced beyond the ceiling is not chased.
- It answers at most `max_responses` times a round (10 by default), counted when an answer is sent. The
  count survives a restart: it is rebuilt from the wallet's own requests for the round. If that
  rebuild fails (or the wallet has too many recent transactions to read back to the start of bidding), it is tried again on the next pass and no answer is sent until it works (the first
  send and the standing check are not affected). An outbid beyond the count is logged, not answered.
- It never lowers `min_payment` within a round. The loan, `max_stake` and stake message do not change.
- Requests from the wallets listed under `ignore` are never answered, so two instances of one operator
  cannot bid each other up. List the operator's other borrower wallets there.
- Each answer costs another request fee (about 0.73 GRAM at the time of writing). From the treasury's next
  release it costs about 0.02 GRAM, and a share of the request fee when it moves the close.

`max_min_payment` caps the `min_payment` the borrower sends, not what you pay: when the treasury adds
leftover to your loan, it scales what is owed by `(loan + added) / loan` (see *Pricing a bid*).

Set `max_min_payment` no higher than the price you would pay in any round. A rival can push you up to
it with a request the pool will never lend (a loan larger than the pool is refused when the treasury
decides), and that costs the rival one request fee, or less for a changed request from the treasury's next
release on.

#### The seat fee before the auction

**Update to v2.5.0 before the treasury's seat fee is raised above 0.** The treasury's seat fee
release lets the governor charge every loan a flat seat fee (0 at first). Once it is above 0, the
treasury refuses a request that does not state it after `max_stake` (exit code 112) or whose
collateral does not cover it. Earlier versions do neither, so from then on their requests are
bounced: the collateral comes back, but the round is lost. While the fee is 0 they keep working.
v2.5.0 works with the treasury before and after the release, at a fee of 0 and above, so you can
update now. Then set `borrow.max_seat_fee` in `borrower.yaml` to the most seat fee you agree to pay
per loan: while the treasury's fee is above it (and it is 0 unless you set it), v2.5.0 sends nothing
and says why in the log, so a fee is never paid without your consent.

#### The seat fee auction

At the upgraded treasury you bid a rate, and three settings in `borrow` say how much you agree to pay.
Rates are written in GRAM per 1,000,000 GRAM lent, as decimal text with at most three decimals (`50`,
`75.5`, `0.001`), and read exactly. A sign, an exponent or a fourth decimal is refused when the config
loads. A rate of 3,906.25 or more is refused too, because the treasury refuses it.

- **`seat_rate`**: `min` (the default) bids the treasury's minimum rate. A number bids that rate. If
  the treasury raises its minimum above a fixed rate, the borrower bids the minimum while it is within
  `max_seat_rate`, and logs that it did. A lowered `seat_rate` counts from the next round: a request that
  already stands keeps its rate.
- **`max_seat_rate`**: the most seat fee per 1,000,000 GRAM lent. There is no default: until it is set,
  nothing is sent, even when the treasury's minimum is 0. A new bid or an answer is never above it. A request
  that already stands above a lowered `max_seat_rate` stays, and no change to it is sent in that round.
- **`max_pool_floor_rate`**: the most pool floor per 1,000,000 GRAM lent. It defaults to 1,250. While
  the treasury's rate is above it, nothing is sent and the log names the rate and this setting. Before
  v3.2.0 the default was 586, which the recovery release's floor of about 617 is already above.
- **`max_seat_fee`**: in this mode, the most seat fee per loan including top-up (see below). It is
  checked only when own stake, `topup_headroom` or extra collateral already posted could buy top-up.
  With 39 values the top-up pays no seat fee and this check is skipped.

From the recovery release the pool floor follows what loans actually earned. A settlement moves it at
most 25% up or 10% down. The governor can still move it in one step, by resetting the measured rates
(`set_deposit_pricing`) or changing the reward share, and this setting is your guard against that. The
default is a little over twice the floor at the release, above three of the largest rises in a row by
settlement. Set a lower value if you want the borrower to pause sooner; the cost of pausing is that
capital left unlent earns stakers nothing for the round. If you set 586 yourself, or run v3.0.0 or
v3.1.0 on their default, raise it before the treasury's recovery release, or the borrower stops bidding
the moment the release lands.

Answering outbids works as before, with the rate in place of `min_payment`, up to `max_seat_rate`. The
first answer steps up by `answer_step` (1 GRAM per 1,000,000 lent by default), and each later answer in
the round doubles the step, so two borrowers cannot use up their ten answers on small steps, and the
one willing to pay more ends on top. The count survives a restart: it is rebuilt from the
`request_loan_v2` messages in the wallet's transactions.

In the last 15 minutes before the close an answer goes up by at least 1 GRAM per 1,000,000 lent over your own
standing rate, also when `answer_step` is smaller, because the treasury refuses less from its next release on. If
`max_seat_rate` leaves less room than that, no answer is sent.

A rival can push your answers up by the doubling step and then withdraw its own bid. Your answer never
lowers, so you may end up paying the higher fee. `max_seat_rate` is the bound: set it to what you would
pay in any round, before the round starts. Lowering it later does not lower a request that already stands: it only
stops further answers, and counts in full from the next round.

The round messages (`participate_in_election`, `vset_changed`, `finish_participation`) read only the
list of rounds from the treasury, so nothing in the new values can stop them.

#### Pricing a bid

When a round ends, the pool receives the larger of your `min_payment` and its **contractual share**
of the reward, `reward × (65535 − reward_share) / 65535`. You keep the rest, less the borrower fee
(`borrower_fee`, index 20: a share of your own contractual reward, at least 1 GRAM, sent to the HPO
burner).

- A `min_payment` **below** the pool's contractual share is never paid. It costs you nothing and
  only sets your rank.
- A `min_payment` **above** it is paid out of your reward, and if the reward falls short, out of
  your collateral. The pool never collects more than the reward plus your collateral.
- **`min_payment` is scaled to the whole stake.** When the treasury adds an accrued amount to your
  loan, it scales `min_payment` by `(loan + accrued) / loan`. What you promise is therefore a rate
  on everything your loan stakes, and the efficiency you rank on is exactly that rate. Price it that
  way: a bid priced on leftover you *expect* to receive, but divided by a smaller `loan`, pays that
  same inflated rate on the leftover too.

  This applies from treasury code `f003de4b…`, deployed on 26 September 2026. Before it,
  `min_payment` was not scaled.

  One consequence to price for: the elector pays nothing on stake above its cap (`max_factor` times
  the smallest elected stake), but the treasury scales `min_payment` on everything it lends you. A
  loan that ends up taking most of the pool -- because it is the only one accepted -- can pass that
  cap, and then even a `min_payment` at the pool's contractual share binds. Set `max_stake` to stop
  that (below); without it, if the pool is larger than the cap, keep `min_payment` below
  `cap / pool` of the break-even figure below.
- **The seat fee.** From the seat fee release the treasury also charges each staked loan a flat
  amount (`seat_fee`, index 31 of `get_treasury_state`, in nanoGRAM; 0 until the governor sets it),
  taken from what you would get back. It is the same for every loan, whatever its size, so it adds
  to the cost of a round without changing your rank. Price it in: a bid is worth it only if the reward
  you keep, less the fee, beats what you would earn without the loan.

At the upgraded treasury, price the seat rate against what the validator seat is worth to you. The
seat fee is paid on every GRAM lent, top-up included, whether or not the loan is elected, and the pool
floor is paid on it as well. Nothing else is promised: there is no `min_payment`. Pay no more per
1,000,000 GRAM than the reward you keep from them, less the pool floor, and set `max_seat_rate` there.

A worked example at the starting rates (seat fee 50 per 1,000,000, pool floor 585.938, burn floor 1
GRAM, punishment 101 GRAM), for a loan of 1,000,000 GRAM and `stake: 0`: the seat fee is 50 GRAM and
the pool floor about 585.9 GRAM. The collateral is about 738 GRAM. The 10% slack on the request fee
buys about 114 GRAM of top-up. With `stake: 1000` and `topup_headroom: 0` the collateral is about
1,738 GRAM, which lets the loan take up to about 1,572,590 GRAM of top-up, and then the seat fee grows
to about 128.6 GRAM. Own stake is therefore not free: each extra GRAM of collateral buys about 1,570
GRAM of top-up, and the seat fee and the pool floor are paid on it. Collateral already posted for the
round counts the same way after `stake` is set back to 0.

The rest of this section is about a treasury before the auction. A worked example with the figures of
September 2026: a stake earned about **660 GRAM per 1,000,000
staked** per round, and `reward_share` was 1799, so the pool's contractual share was 97.25% of the
reward and the borrower's 2.75%, of which the borrower fee (50%) burned half. On a 1,000,000 GRAM
loan that is a reward of about 660, of which the pool's share is about 642 and the borrower keeps
about 9. A `min_payment` of about **651** is where a borrower breaks even: above it the loan costs
money, below it the promise is only a ranking signal. The borrower logs this rate as
`GRAM per 1,000,000 lent` with every request. Rewards move from round to round (between about 644
and 689 per million over the same period), so a bid priced exactly at break-even loses money in a
round that pays less.

#### Capping your stake

`max_stake` bounds everything your validator stakes: `loan` + accrued + collateral, where collateral
is everything the request leaves with the treasury, your own `stake` included. The treasury stops
adding leftover to your loan at that total, and gives what your loan cannot take to the other
accepted loans with room. A non-zero cap below the treasury's `stake_cap_floor` is raised to the floor
(see *The auction floors*). Set it to the cap you expect the elector to apply to you, about
`max_factor` times the smallest stake it will elect, and you are never lent stake that earns nothing
while `min_payment` is charged on it. With a cap you can price `min_payment` on the loan you
request again. 0 means no cap. The seat fee is part of the collateral, so it counts toward the cap.

At the upgraded treasury the cap also limits top-up: the treasury adds no more than `max_stake` less
`loan` less your collateral. A non-zero cap is raised to `stake_cap_floor` (2,500,000 GRAM when it
was set), so the cap cannot hold the total below that. With 39 values the stake ceiling does the same
(3,060,000 GRAM or more): a non-zero cap below it is stored as the ceiling, so it binds only if the
ceiling rises between your send and the round's decision, which uses the smaller of the stored cap and the
ceiling of that day. The borrower sends the ceiling and does not re-send a standing request for it. `topup_headroom` does not size itself to reach
`max_stake`; set it yourself if you want it.

The treasury refuses a `max_stake` below `loan` + collateral, where the collateral includes whatever
part of the request fee it does not charge, so the borrower checks the cap against `loan` +
collateral + the request fee before it sends, and says so instead. A changed `max_stake` counts as a
changed bid and is re-sent, at the rate the request has, while it can land before the last 15 minutes before
the close.

`max_stake` is a **required** field of `request_loan` since the treasury's stake-cap release (code
`54d84afc…`, deployed on 26 September 2026). **Borrower v2.0.0 and earlier cannot bid since then**:
the treasury bounces their requests (the collateral comes back) until you update. v2.1.x switched
on the treasury's code hash across the upgrade; from v2.2.0 the field is always sent.

#### Collateral, and a loan that is not elected

At the upgraded treasury the collateral must cover the pool floor, the burn floor (1 GRAM while the
borrower fee is above 0), the seat fee and the maximum punishment of loan plus collateral (exit code
102 otherwise). The borrower sizes it as the smallest collateral that covers those plus your own
`stake` and `topup_headroom`, using the punishment fines of network config 40, and then checks the
result against `get_max_punishment` once. If that read is higher, nothing is sent. Collateral beyond the
minimum, own stake included, lets the loan take a top-up up to `max_stake`, and the seat fee and the
pool floor grow with the top-up. With a flat punishment, collateral covers a total lent of about
`(collateral - burn - punishment) × loan / (pool floor + seat fee)`.

`topup_headroom` is extra collateral you add on purpose to buy top-up. It defaults to 0, so a bid at the
minimum collateral gets almost no top-up (about 114 GRAM from the fee slack at the starting rates), and
its share of the leftover goes to the other winners. Nothing costs you that you did not choose. Before
the borrower sends, it logs the most top-up your collateral can take (A_max) and the most seat fee that
top-up would pay (F'_max). While `stake` plus `topup_headroom` is above 0, or the collateral already
posted is more than the bid needs, nothing is sent unless F'_max is within `max_seat_fee`.

Before the upgrade, the rest of this section applies.

With the request you send collateral of at least `min_payment` + the maximum punishment for your
stake (currently 101 GRAM) + 1 GRAM for the burn floor, plus the seat fee (0 on a treasury before the seat fee release), plus the request fee. The borrower
reads the seat fee on every pass, states it in the request, computes and sends this for you, and refuses to send when the wallet cannot cover it. Collateral comes back
with the loan result, less whatever the round took from it.

If your stake is accepted but not elected, it earns nothing and the pool takes your `min_payment`
(scaled, if the loan accrued) out of your collateral, up to the whole collateral. The seat fee is
charged on every staked loan, an unelected one included, after the pool's take and the burn floor.

## Setup

Rent a server that has the [minimum hardware requirements](https://docs.ton.org/participate/run-nodes/full-node#hardware-requirements).

1. Install [mytonctrl](https://github.com/ton-blockchain/mytonctrl/) in full mode, but after the installation don't create any wallets or pools.

    `mytonctrl` is a tool that installs a TON blockchain full node to validate blocks, configures and starts it. It also helps with upgrading the validator software. To install it on Ubuntu, run its install.sh script like this:

    ```sh
    wget https://raw.githubusercontent.com/ton-blockchain/mytonctrl/master/scripts/install.sh
    sudo bash install.sh -m full -d
    ```

    Note 1: If you want to run the validator on the testnet, don't use the `-d` flag and instead add this flag: `-c https://ton-blockchain.github.io/testnet-global.config.json`.

    Note 2: Follow [mytonctrl installation manual](https://github.com/ton-blockchain/mytonctrl/blob/master/docs/en/manual-ubuntu.md), sections 1 and 2. There is no need to create wallets for other steps of the manual. The borrower needs a sync liteserver, so you may wait at this step for `mytonctrl` to get synced.

    After the installation, run `mytonctrl` executable. Then run the `status` command. Now your node should be syncing or maybe already synced. Just note the "ADNL address of local validator" in the output of the `status` command, since you'll need it to configure Borrower.

    Note 3: If you got an error like "Check `total_wt >= W[a]` failed" when running the status command on the testnet, use `status fast` instead.

2. Install Borrower. Either:

    - download a release from the [releases page](https://github.com/HipoFinance/borrower/releases):
      `borrower-linux-amd64` or `borrower-linux-arm64`, plus `SHA256SUMS`. Check the download and
      install it:

      ```sh
      sha256sum --check --ignore-missing SHA256SUMS
      install -D -m 755 borrower-linux-amd64 ~/go/bin/borrower
      ~/go/bin/borrower -version
      ```

      For a root user that path is `/root/go/bin`.

    - or build from source: install Go 1.26 or later (`snap install go --classic`), then run
      `make install` (or `go install`) in a clone of this repository.

3. Download the `borrower.yaml` template config file from this repository. Copy it to `~/go/bin` alongside the `borrower` executable. Then edit it and set your configuration:

    - `treasury`: Address of the treasury contract.

    - `borrow`: Configuration related to each loan request.

    - `wallet`: Your wallet configuration that is used to send loan requests and the needed GRAM amount.

    - `validator_engine`: Configure your validator here, specifically enter your ADNL address from the `status` command of `mytonctrl`.

    Then check the configuration without sending anything. From the directory holding `borrower.yaml`:

    ```sh
    borrower -dry-run
    ```

    It reads the chain, the validator engine and the wallet once, and logs the loan request it would
    send: the loan, the `min_payment`, the GRAM it would attach, and the bid's rate and efficiency. It
    stops before the validator engine is configured or the wallet sends anything. It exits 0 when it
    would send a request (or yours already stands), 2 when a real run would send none -- inactive,
    wallet too short, bidding closed, a loan under `min_stake` -- and 1 on an error.

4. Install the service file. Copy `borrower.service` to `/etc/systemd/system` and edit it according to your configuration. Then run these one by one:

    ```sh
    sudo systemctl daemon-reload
    sudo systemctl enable borrower.service
    sudo systemctl start borrower.service
    sudo systemctl status borrower.service
    ```

Now the service is installed and will always run. To view its logs use `journalctl -u borrower.service` or `journalctl -u borrower.service -f`.

The service file restarts the borrower 10 seconds after it exits, and runs it with the system
directories read-only and without the ability to gain privileges. The borrower writes nothing to disk,
so this costs nothing; the comments in `borrower.service` say what each line is for.

## Building and Releasing

`make` lists the targets. The ones that matter:

- `make test` runs `go vet`, checks formatting and runs the tests; `make build` builds `bin/borrower`
  for this machine.
- `make dist VERSION=v3.0.0` cross-compiles `dist/borrower-linux-amd64` and
  `dist/borrower-linux-arm64` with `-trimpath`, stamps the version into them (`borrower -version`
  prints it, and the log's first line repeats it), and writes `dist/SHA256SUMS`.

CI runs the tests on every push and pull request. A release is cut by pushing a tag:

```sh
git tag -a v3.0.0 -m "v3.0.0"
git push origin v3.0.0
```

The release workflow refuses a tag that is not on `main`, runs the tests, builds with `make dist`
using the newest stable Go, and publishes a GitHub release with the two binaries and `SHA256SUMS`
(a tag with a `-`, such as `v3.0.0-rc1`, is marked as a prerelease). A binary built any other way
reports its version as `dev`.

## License

MIT
