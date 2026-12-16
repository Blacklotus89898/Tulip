# ADR 0006: An IBKR desk for US-listed ETFs, beside the Questrade co-pilot

**Status:** Accepted (2026-12-07, operator). Proposed 2026-11-14; the spike, the broker code and the Gateway sidecar (steps 1–6) are done. Step 7 (orders through the paper Gateway) has run since 2026-12-08, after the ADR 0005 amendment.
**Builds on:** [ADR 0001 §4](0001-architecture.md) (the broker interface), [ADR 0003](0003-questrade-copilot.md) (reconciliation, token custody), [ADR 0004](0004-shadow-books-promotion.md) (books, scorecard), [ADR 0005](0005-paper-training-autoexecute.md) (paper auto-execute)
**Does not supersede:** ADR 0003. The TSX co-pilot stays as it is.

## Context

The operator wants Tulip to place orders through a broker API, practising on
paper first. Questrade can't do this, because its retail API is read-only
(ADR 0003). Interactive Brokers can. Two facts from IBKR's official
[TWS API limitations page](https://www.interactivebrokers.com/docs/tws-api/doc/notes-limitations/tws-api-limitations)
(checked 2026-11-14) constrain the design:

1. **Canadian residents may not send API orders for products listed in
   Canada.** IBKR Canada applies CIRO rule DMR 3200 A.1(b)(i), and it applies
   to third-party tools too. Tulip's universe (XIU, VFV, XEF, ZAG) is all on
   the TSX, so it can never be traded through IBKR's API. We don't know whether
   the paper account enforces this, but a paper desk that could never go live
   would be practising the wrong thing.
2. **A paper account can be opened only from an approved and funded live
   account.** The paper account inherits that account's trading permissions
   and market-data subscriptions.

On 2026-11-14 the operator chose to **keep the Canadian strategy and add a
separate IBKR section for US-listed ETFs**, rather than move everything to
USD.

## Decision

### 1. Two desks, each with its own broker and mode
Today `TULIP_MODE` is global (`paper | copilot`, checked in `main.go`). It
becomes a setting of each **desk**:

| desk | universe | broker | mode | who places orders |
|---|---|---|---|---|
| `tsx` (existing) | XIU, VFV, XEF, safe ZAG (CAD) | Questrade, read-only | `paper` or `copilot`, as today | the operator, in Questrade (ADR 0003) |
| `us` (new) | IVV, EFA, safe IEF (USD) (§3) | `paper` now (synthetic fills); `ibkr-paper` after the spike | paper | Tulip (synthetic, then through the API) |

- **One journal per desk** (amended 2026-11-15, before any code). The TSX desk
  keeps `data/tulip.db` and the US desk writes `data/tulip-us.db`. Each desk has
  its own strategy book, benchmark book, shadow books, Thorn limits and
  calendar (`calendar.NYSE`), so no replay code changes and single-use claims
  (`approvals_used`, `executions_seen`) stay per desk. The cost: there is no
  single query across desks, and the kill switch is a fan-out (MCP
  `kill_switch_arm` arms **every** desk and fails closed if any one fails).
  The two desks never net across currencies or books.
- **Off by default.** `TULIP_US=on` adds the US desk; every other `TULIP_US_*`
  variable has a default (symbols, strategy, benchmark, auto-execute, Thorn
  caps). With it unset, Tulip runs exactly as before: a nil calendar is TSX,
  and the TSX desk's journal payloads, metric names and page paths are
  unchanged. The US pages live under `/us/`, and MCP tools take an optional
  `desk` argument (default `tsx`; an unknown desk is an error).
- **US Thorn defaults:** order cap 10,000, position cap 0.55 (two risk ETFs at
  1/2 each; the TSX desk's 0.4 would refuse the plan), safe asset up to 100%,
  8 suggestions a day. Override with `TULIP_US_THORN_*`.
- There is no `ibkr-live` mode in this ADR. Live IBKR trading needs its own
  ADR, with human approval kept on (§7).

### 2. Paper training on the `us` desk follows ADR 0005
`TULIP_AUTOEXECUTE` becomes per desk. On the `us` desk, the `paper` value
lets the rules' own suggestions be sent to the **IBKR paper account** without
approval. Every ADR 0005 rule still applies: only `source == "rules"` orders
qualify; each claim is single-use; the order passes the same execution checks
and Thorn again; it is journaled as `order.auto_executed`; and nothing can
trigger it over MCP or HTTP. Because IBKR fills orders asynchronously, an
`order.submitted` event is journaled first, and the fill (§5) settles it later.

### 3. The US universe and its benchmark
- **Operator decision 2026-11-15: IVV · EFA · safe IEF, with trend-filter-200
  live.** Three universes were fixed before any result was seen and
  backtested (`docs/backtests/`, 2026-11-15). This one has the longest history
  (2003+, so it includes 2008) and mirrors the TSX desk's shape. EFA was chosen
  over its cheaper twin IEFA because it is the fund that was backtested.
- The benchmark is a USD buy-and-hold of the US equity ETF (IVV). Scorecards
  compare percentages and never mix CAD and USD.
- The ADR 0004 candidate set runs as shadow books on this universe from day
  one. Its promotion clock is separate from the TSX desk's.
- **Not modelled:** FX conversion cost (CAD→USD at funding), the 15% US
  withholding tax on dividends in a non-registered account, and US ETF estate
  tax exposure. The scorecard states this; backtests do not pretend otherwise.

### 4. A Canadian-listing guard in code, not config
Before any `placeOrder`, the IBKR broker resolves the contract (conId) and
**refuses** the order if any of these are true:
- its exchange or primary exchange is a Canadian venue (TSE, VENTURE, CSE,
  NEO/Cboe Canada, any `*.TO` / `*.V` / `*.NE` / `*.CN` symbol);
- its currency is not USD;
- its conId is not on the `us` desk's allowlist.

The refusal is journaled as `thorn.rejected` (reason `ca-listing`), and a test
pins it. The rule comes from a regulator, so no environment variable can turn
it off.

### 5. The IBKR broker: an asynchronous order lifecycle behind the interface
- **Library:** [scmhub/ibapi](https://github.com/scmhub/ibapi), an unofficial
  Go client that mirrors the official TWS API. It is MIT-licensed, at v0.10.50
  (tracking API 10.48), with commits as recent as 2026-09. It needs **Go
  1.26**, so Tulip's go.mod and Dockerfile go from 1.25 to 1.26 in the same
  PR. The module is pinned by version and checksummed.
  - *Why Go and not a Rust sidecar:* Thorn, the journal and single-use
    approvals stay in one process, so there is no internal hop where an order
    can be duplicated or lost. A Rust service (the `ibapi` crate, 2.x) is the
    fallback if the Go client fails the spike.
- **The subset Tulip uses.** This list is also the spike's acceptance list:
  - connect, handshake, `nextValidId`, and reconnect after the daily Gateway restart
  - `reqAccountSummary`, `reqPositions`, for USD cash and holdings sizing
  - `reqContractDetails`, to resolve conIds and feed the §4 guard
  - `placeOrder`, a market or marketable-limit DAY order with `orderRef = suggestion ID`
  - `orderStatus`, `execDetails`, `commissionReport`
  - `reqExecutions`, to reconcile at startup and after a reconnect
- **Lifecycle:** submit → `order.submitted` (orderId, permId, orderRef) →
  partial fills → `broker.execution`, journaled once per **execId**
  (`executions_seen`, the same idempotency as ADR 0003) → `order.filled`,
  `order.cancelled` or `order.expired` at the close. Fills match their
  suggestion **exactly through `orderRef`**, not by symbol and side as on the
  co-pilot desk. An execution whose `orderRef` isn't Tulip's is journaled as
  `broker.manual_trade` and left out of the strategy's record.
- **Sizing comes from the account**, as in ADR 0003 §3. If Tulip can't fetch
  an account snapshot, it proposes nothing on the `us` desk.
- **No duplicate sends:** before submitting, the broker checks open orders and
  today's executions for the same `orderRef`. A suggestion that already has a
  `permId` is never sent again.

### 6. IB Gateway in the cluster
- **Image:** built by us from
  [gnzsnz/ib-gateway-docker](https://github.com/gnzsnz/ib-gateway-docker)
  (IB Gateway + IBC for unattended login), because IBKR's license forbids
  redistributing pre-built images. It is pushed to GHCR, pinned by digest, and
  rebuilt when Renovate bumps the Gateway version. Size matters because the
  worker disk is about 82% full, so we pull one image and keep no old tags.
- **Where it runs:** as a **sidecar in the Tulip pod**, with the API on
  `127.0.0.1:4002` (paper). The TWS socket is unencrypted and unauthenticated,
  so there is no Service, no NodePort and no route. IBC sets
  `TRADING_MODE=paper`. The VNC console stays off, and if it's ever needed it
  is reached only through `kubectl port-forward`.
- **Credentials:** the IBKR username and password are a SealedSecret in
  Homelab (the repo is public), mounted only into the Gateway sidecar. They
  never reach the journal, logs, metrics or ntfy.
- **Daily restart:** IBC restarts the Gateway every day at a fixed time,
  outside US market hours. Tulip treats a dropped connection as expected,
  backs off, reconnects and reconciles. If it is still down after N minutes
  during market hours, it journals `broker.unavailable` and sends one ntfy
  push.
- **Resources:** the Gateway is a JVM. It gets measured requests and limits,
  set from the spike's real usage, inside the namespace LimitRange.

### 7. Explicitly out of scope
- **Live IBKR trading.** It needs its own ADR: human approval kept on through
  the approval page, Thorn caps re-tuned for the real account, a decision on
  2FA and IBKR's re-authentication rules, and a measured paper record first.
  The ADR 0004 promotion discipline is the minimum.
- Options, margin, shorting, fractional shares and non-USD currencies other
  than the funding conversion.
- Running Claude or the brain anywhere near the broker. The LLM still never
  touches an order (ADR 0001).

### 8. Order of work
0. **Precondition:** the operator opens and funds an IBKR account and opens
   its paper account. IBC credentials are sealed into Homelab.
1. **Spike** (a branch, not deployed): build the Gateway image and run it
   locally in paper mode. Prove every call in the §5 subset against it with
   scmhub/ibapi, including a forced restart and reconnect, and the §4 guard
   rejecting a `.TO` contract. If the library fails, record why here and
   reconsider Rust or vendoring the subset.
2. Backtest the US universe (`docs/backtests/`), then fix the symbol list.
3. Desk refactor (§1): make mode, broker and books per desk, with the `tsx`
   desk behaving as before. Tests pin that. Until the IBKR broker exists, the
   US desk runs paper training (ADR 0005) on synthetic fills, so its 12-month
   shadow clock starts now.
4. IBKR broker plus reconciliation, with tests against a fake TWS server.
5. Homelab PR: the Gateway sidecar, the SealedSecret, `TULIP_DESKS`, and an
   SLO probe on Tulip's view of the broker connection.

## Consequences
- Tulip gets its first real order path, on paper only. The TSX co-pilot is
  unchanged and keeps its stronger guarantee: Tulip has no ability to trade
  there.
- There are two currencies and two scorecards. Nothing aggregates them into
  one "total", by design.
- Running the Gateway adds an operational dependency: a JVM sidecar, a daily
  restart, and credentials. The ntfy noise budget from the golden-signals work
  applies, so a dropped connection pages once, not every cycle.
- The spike can disprove the library choice cheaply, before any refactor.

## Amendment 2026-12-01: documentation review before the spike

Status stays **Proposed**. This section corrects facts that changed since
2026-11-14 and closes design gaps found by reading the code that #8 merged.
The work breakdown is in [docs/plans/ibkr-desk.md](../plans/ibkr-desk.md).

**Source tags.** IBKR's current documentation site (interactivebrokers.com,
IBKR Campus) refuses automated fetches, so this review read IBKR's
**deprecated** TWS API mirror on GitHub Pages and third-party sources. Each
claim is tagged: **[IBKR]** IBKR's own page, **[mirror]** the deprecated
GitHub Pages docs, **[community]** a maintainer or forum, **[spike]** not
verified, so the spike must prove it. Sources are listed at the end.

### A1. IBC is retired: pin it now, plan the move (corrects §6)
- IBC (the unattended-login tool §6 relies on) **stopped development on
  2026-09-01** and its repository is archived; 3.24.2 is the last release
  **[community]**. gnzsnz/ib-gateway-docker will switch from IBC to
  *ibcontroller* **not before 2027-01-10**, and that switch breaks its env
  variables **[community]**.
- Decision: the spike and first deploy **pin a gnzsnz tag published before
  the switch, by digest** (stable channel: Gateway 10.50.1h + IBC 3.24.2 at
  the time of writing). Moving to ibcontroller is a dated follow-up after it
  ships and has been read, not a Renovate auto-bump; Renovate is told to
  ignore the major change.
- Fallbacks if both stall: community IBC forks or `ibg-controller` (Python
  agent). Both are **unvetted**; adopting either needs its own review.
- §6 said IBKR's licence forbids redistributing pre-built images.
  gnzsnz publishes images to GHCR, so that reason is not established.
  We still **build our own image from the gnzsnz Dockerfile** (pinned
  base, our GHCR, digest-pinned), now justified as supply-chain control, not
  licensing.

### A2. The Web API was considered and rejected (confirms §5)
IBKR's Web API needs OAuth to run unattended; OAuth is documented for
institutions, advisors and third-party services, and IBKR support states retail
clients may use only the Client Portal Gateway, which needs a manual browser
login **[IBKR, community]**. Community reports say OAuth 1.0a sometimes works
for individuals, unsupported **[community]**. Unattended retail access is
therefore the TWS socket API through IB Gateway, as §5 chose.

### A3. The cluster holds paper-account credentials only (tightens §6)
The Gateway logs in with the **paper account's own username and password**
(gnzsnz `TWS_USERID` / `TWS_PASSWORD_FILE` with `TRADING_MODE=paper`; the
`_PAPER` variants are read only in dual mode), never the live
account's. The cluster then has no secret that can trade real money, and the
operator's live login (mobile, web) is never displaced by Tulip's session.
**[spike]**: the paper username logs in alone, and whether it needs 2FA:
sources disagree **[community]**. *Answered 2026-12-06:* it logs in alone,
with no 2FA prompt on the cluster's first login. The weekly re-authentication after
Sunday 01:00 ET applies regardless **[community: IBC guide]**. If paper
needs a second factor, the Gateway waits for the operator's phone once a week
and Tulip pages once (`broker.unavailable`).

### A4. A desk mode that says what it does (closes a gap in §1)
`Desk.CoPilot()` is `Account != nil` (`internal/desk/copilot.go`), and
`Approve`/`AutoExecute` refuse when it is true. That predicate is what keeps
the TSX desk from ever trading. An IBKR desk is account-backed **and**
executes, so the predicate must become an explicit mode:

| mode | account source | places orders | used by |
|---|---|---|---|
| `paper` | none (synthetic books) | synthetic fills | `us` today |
| `copilot` | Questrade, read-only | **never** | `tsx` |
| `broker-paper` | IBKR paper | yes, through the broker interface | `us` after the spike |

`copilot` stays the only mode a Questrade account can be wired to, enforced
at construction, and tests pin that `tsx` in co-pilot still refuses
`Approve` and `AutoExecute`. This change ships **alone, before** any IBKR
code (AGENTS.md: guarantees are not changed as a side effect).

### A5. Submit now, fill later (refines §5)
- `Desk.Broker` is a concrete `broker.Paper` whose `Fill` is synchronous, and
  `execute` holds `d.mu` while calling it. The broker interface becomes
  `Submit(ctx, Order) (Ack, error)` with fills arriving through reconciliation.
  `broker.Paper` implements it by acking and producing the fill at once, so
  the `paper` mode behaves as today. Calls under `d.mu` get a short deadline.
- **Only the strategy book goes to IBKR.** The benchmark book
  (`InitBenchmark`) and every shadow book stay synthetic: they are
  accounting, not trading (ADR 0004).
- **Write-ahead.** Order of operations: claim the suggestion (single use,
  unchanged) -> journal `order.submitting` {suggestion id, orderId,
  orderRef = suggestion id} -> `placeOrder` -> journal `order.submitted`
  {permId} when `openOrder` returns. A crash between the two journal events is
  resolved at startup by looking the orderRef up in open orders, completed
  orders and today's executions. A claimed suggestion is **never resent
  automatically**: it is found, or journaled `order.lost` and the operator is
  paged.
- **Do not trust `orderStatus` alone.** IBKR documents duplicate
  `orderStatus` messages and says a status callback is not guaranteed for
  every change; market orders that fill immediately often send none. It
  recommends watching `execDetails` as well **[mirror]**. Fills are
  therefore journaled from executions, once per execId (`executions_seen`).
  A correction arrives as another execution whose execId differs only after
  the final period **[mirror]**; both stay in the append-only journal, and the
  correction supersedes the earlier execution in the strategy's record.
- **Matching** reuses `Desk.Reconcile`, keyed by `orderRef` (then `permId`)
  instead of symbol and side. `orderRef` and `permId` are on the order and
  completed-order objects **[community]**; whether `orderRef` is on the
  Execution object itself is **[spike]** (if not, join through orderId/permId
  from `openOrder`).
- **Working orders reserve cash.** An account snapshot does not include a
  working order's cost. While a Tulip order on a symbol is working, the desk
  proposes nothing new for that symbol and sizes others against cash minus
  the working order's limit value.
- **Order type:** marketable **limit**, DAY, `outsideRth=false`, limit =
  reference price x (1 +/- the suggestion's band). No market orders, so a
  thin print can't fill far from the band Thorn approved.
- **Order IDs:** taken from `nextValidId` and increased by one per order;
  IDs must exceed every ID previously returned, and a reused ID is error 103
  **[mirror]**. The first message after `nextValidId` can be dropped
  **[mirror]**, so the client waits a moment before its first request and
  checks every request got an answer.
- **Executions are visible only since midnight on IB Gateway** (the 7-day
  view is a TWS Trade Log setting Gateway can't change) **[mirror]**. So the
  end-of-day reconciliation runs after the 16:00 ET close and **before**
  the Gateway's daily restart, which is set to 23:30 ET. A missed day is
  caught by IBKR's Flex Web Service statement **[spike]**, or flagged for the
  operator.
- **Account data:** one `reqAccountSummary` subscription (only two are
  allowed at a time **[mirror]**), cancelled and recreated on reconnect; it
  pushes changes about every three minutes **[mirror]**, so sizing also asks
  `reqPositions` for a fresh snapshot.
- **Pacing:** at most 50 client messages a second for all clients of one
  Gateway; error 100 then disconnects **[mirror]**. Tulip sends a handful per
  cycle; the client still rate-limits itself.
- **Connection errors handled explicitly:** 1100 (IB connection lost: stop
  submitting), 1101/1102 (restored: reconcile before submitting), 502/504
  (socket: back off, reconnect), 326 (client id in use: fixed client id per
  desk, fail loudly), 2104/2106/2158 (informational) **[mirror]**.

### A6. Gateway settings that can block or misroute orders [spike]
- **Read-Only API** is on by default and, while on, hides order information
  from the API too **[mirror]**; it must be off for this desk, which is why the
  socket stays on 127.0.0.1 inside the pod.
- **Order precautions** (price-percentage and size checks, errors 109/163)
  can hold API orders **[mirror]**; the spike records which are on and sets
  them to match Thorn's caps rather than bypassing them.
- **Market data on paper:** the paper account shares the live account's
  market-data subscriptions; whether marketable limit orders fill on paper
  without a US data subscription is unknown.
- **Master client id** unset; Tulip uses one fixed client id per desk and sees
  only its own orders, so a manual order the operator places in the paper
  account is journaled as `broker.manual_trade` through executions.

### A7. The Canadian-listing rule is confirmed
IBKR's own Web API page "Canadian Residents Restricted From Programmatically
Trading Canadian Products" states IBKR Canada does not allow client
applications to submit orders for Canadian-exchange products, citing CIRO
DMR 3200 A **[IBKR]**. §4's code guard stays exactly as written.

### A8. Library check (confirms §5)
scmhub/ibapi: MIT, v0.10.50 (server version 226), Go 1.26, about monthly
releases through 2026-09, one maintainer, no open issues **[community]**. Its
README warns to "test extensively" before live use. Tulip wraps it behind a
small Tulip-owned interface holding exactly the §5 subset, so the library is
replaceable; unit tests use a fake of **that** interface, and one integration
test runs against a paper Gateway behind a build tag. The TWS API now speaks
protobuf and renamed `CommissionReport` to `CommissionAndFeesReport`
**[community]**; the spike confirms the library handles both. Fallback stays
rust-ibapi (MIT, actively developed, auto-reconnect without resuming
subscriptions) **[community]**.

### Sources for this amendment
- IBKR, Canadian residents restriction: https://www.interactivebrokers.com/docs/web-api/v1/requirements-limitations/canadian-residents-restricted-from-programmatically-trading-canadian-products
- IBKR, Trading Web API (OAuth scope): https://www.interactivebrokers.com/campus/ibkr-api-page/web-api-trading/
- IBKR TWS API (deprecated mirror): https://interactivebrokers.github.io/tws-api/order_submission.html, /executions_commissions.html, /connection.html, /message_codes.html, /introduction.html, /account_summary.html, /open_orders.html, /initial_setup.html
- IBC (retired): https://github.com/IbcAlpha/IBC and its user guide; https://github.com/IbcAlpha/IBC/discussions/347
- gnzsnz/ib-gateway-docker: https://github.com/gnzsnz/ib-gateway-docker
- scmhub/ibapi: https://github.com/scmhub/ibapi ; rust-ibapi: https://github.com/wboayue/rust-ibapi
- OAuth for individuals (community): https://github.com/Voyz/ibind/wiki/OAuth-1.0a
- Paper-account 2FA (community, conflicting): https://github.com/gnzsnz/ib-gateway-docker/discussions/126
- orderRef / permId on completed orders (community): https://groups.io/g/twsapi/topic/persistent_reqid_or_orderid/95803352

## Spike results (2026-12-02 and 2026-12-03)

Run from a laptop against a paper Gateway on 127.0.0.1, image
`ghcr.io/gnzsnz/ib-gateway:10.50.1i` (upstream image, not yet our own build;
digest `sha256:27cb53d291a4a272cfd35a0de3a6379b5a07637040ce36ddc0103fb3bc681726`).
One idle reading: 569 MiB memory, 0.4% CPU.
Code: branch `spike/ibkr`, not merged.

**Observed**
- scmhub/ibapi connects, receives `nextValidId`, and handles account summary,
  positions, contract details, orders and `CommissionAndFeesReport`. The Go
  library stays.
- IVV, EFA and IEF resolve to conIds 8991352, 13002510 and 15547844.
- A DAY limit buy of 1 IVV, 0.2% above a delayed price, filled within seconds
  with no market data subscription. Commission 1.00 USD.
- `orderRef` is echoed on `openOrder`, `execDetails` and `completedOrder`.
- After a Gateway container restart the paper login came back with no manual
  step, and completed orders and executions were still found by `orderRef`.
  A new client also found them.
- Without a subscription, US ETF quotes are delayed (notice 10167) and there
  is no USD.CAD quote through the API (error 10089).
- A 10,000 USD.CAD buy on IDEALPRO filled through the API despite the
  odd-lot warning (below 25,000 USD). Commission 2.85 CAD.

**Consequences for step 4**
- The paper account's base currency is CAD, and it bought a USD ETF while
  holding no USD. It evidently can borrow. Size orders from settled USD cash
  only, never from buying power, and refuse any order that would take USD
  below zero.
- Read cash per currency; the account summary used so far reports CAD totals.
- A currency conversion appears in `reqPositions` as a `USD` entry. It is not
  a holding.
- Quotes cannot come from the Gateway alone; keep Tulip's own price source.

**Not yet tested**
- Restart during a working order, 1101/1102 handling, duplicate-submit
  protection.
- The Canadian-listing guard, order precautions, Flex Web Service backstop.
- Whether a first login asks for 2FA.
- Gateway memory and CPU during a cycle; our own image build.

## Amendment 2026-12-03: how the broker desk keeps its books (step 5)

- The `broker-paper` US desk starts a **fresh journal** (`tulip-us-ibkr.db`;
  operator decision). Simulated and broker fills never share a record. Its
  shadow books start again.
- It trades the journal's own book, limited by the account: cash is the
  smaller of the book's and the account's USD cash, and the account must hold
  exactly what the book says, or nothing is proposed (`broker.mismatch`).
  This is stricter than §5's "sizing comes from the account".
- The broker refuses a buy above free USD cash and a sell above the holding.
- An order the broker no longer shows after its session is `order.lost` and
  the operator is paged.
- Orders on this desk still need the operator's approval. Auto-execute waits
  for the step 7 wording.

## Deployment results (2026-12-07, step 6)

The Gateway runs as a native sidecar in Tulip's pod (Homelab #95–#98, #102,
#104), logged in to the paper account; Tulip doesn't use it until step 7.
- **Credentials:** single-mode `TWS_USERID` / `TWS_PASSWORD_FILE` (A3).
- **Heap:** no `JAVA_HEAP_SIZE`, which upstream applies by editing the
  install dir.
- **Root filesystem:** writable, accepted. The Gateway writes all over its home,
  where its install also lives; a read-only root hung the login.
- **Port 4004:** upstream always forwards 0.0.0.0:4004 to the API, so a
  NetworkPolicy admits only Tulip's 8080 into the pod. §6's "API on 127.0.0.1
  only" holds only with that policy.
- **Restart and resources:** the daily 23:30 ET restart re-logs in with no
  manual step. Idle use: 545 MiB, about 2m CPU.

## Amendment 2026-12-09: first live orders

- **Account reads** use one account summary and one positions subscription
  per Gateway session, never cancelled. IBKR allows two summary requests per
  client and ignored our cancels (probe on 2026-12-09: the third read failed
  with error 322 even one second apart). The summary refreshes every few
  minutes, so USD buys filled after its last push are taken off the cash at
  once; sells' proceeds wait for the next push.
- **Limit price** of a real order: at most 1% through the current quote, and
  never past the band Thorn approved around the reference price. A 3% limit
  was cancelled by IBKR ("at or more aggressive than" its cap, about 2.9% for
  IEF that day).
