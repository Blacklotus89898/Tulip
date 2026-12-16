# Tulip 🌷

[![CI](https://github.com/Blacklotus89898/Tulip/actions/workflows/ci.yaml/badge.svg)](https://github.com/Blacklotus89898/Tulip/actions/workflows/ci.yaml)
[![image](https://github.com/Blacklotus89898/Tulip/actions/workflows/build-image.yaml/badge.svg)](https://github.com/Blacklotus89898/Tulip/actions/workflows/build-image.yaml)
[![release](https://img.shields.io/github/v/release/Blacklotus89898/Tulip)](https://github.com/Blacklotus89898/Tulip/releases)
[![Go 1.27](https://img.shields.io/badge/go-1.27-00ADD8?logo=go)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

> **Not financial advice.** A personal project, run on paper accounts by default; any
> real-money use is at your own risk. Nothing here recommends a security or strategy.

Human-approved trading agent. **Claude proposes; Thorn disposes; the journal
remembers.**

Named after the [tulip mania](https://en.wikipedia.org/wiki/Tulip_mania) of
1637 — history's first speculative bubble — as permanent humility for a
money-touching service. Sibling to [Petal](https://github.com/Blacklotus89898/Petal)
(the platform's pipeline orchestrator): Petal builds, Tulip trades.

Autonomous in observation and judgment, human in execution: Tulip runs the
loop itself (watch markets → apply the rules → gate proposals), but **no order
moves without a thumbs-up** delivered to your phone. The one exception is paper
training, which the operator switches on for paper accounts only (ADR 0005).

## Quick start

```bash
go test ./...
go run . backtest -compare   # reproduce the strategy choice (docs/backtests)
go run .                     # paper mode; config by flags/env, see "Operating it"
```

The paper loop needs no broker account or API key.
Contributors: read [AGENTS.md](AGENTS.md) and [ADR 0001](docs/adr/0001-architecture.md) first.

## Architecture

```mermaid
flowchart TD
  T(["ticker: 10:05 and 15:00 Toronto"])
  subgraph Tulip["Tulip, one Go service"]
    J[("journal<br/>append-only SQLite")]
    L["loop<br/>wake on schedule"]
    O["observe<br/>portfolio + watchlist"]
    R["rules<br/>targets and proposals"]
    TH{{"Thorn<br/>allowlist, caps, loss limit,<br/>confidence floor, kill switch"}}
    S["suggestion<br/>pending, 30-min TTL"]
    X["execute<br/>broker interface"]
    M["mcp<br/>supervision surface"]
  end
  P(["your phone<br/>Approve or Decline"])
  CC(["Claude Code"])
  T --> L --> O --> R --> TH
  TH -->|pass| S
  TH -->|no| J
  S -->|ntfy| P
  P -->|passphrase| X
  S --> J
  X --> J
  M -.->|reads| J
  CC -.->|MCP: review, propose| M
```

The model **never** touches a broker: the rules (or Claude Code, through MCP)
propose, Thorn (plain Go) enforces the risk rules, a human approves, the broker
interface executes. The service itself makes no model calls and holds no
Anthropic key: Claude reviews from the operator's Claude Code session (ADR 0002,
"session mode"). The loop keeps an unused `Reviewer` hook for an in-service one.
Full reasoning in [ADR 0001](docs/adr/0001-architecture.md).

## Operating it (v1, paper)

- **Strategy:** `trend-filter-200` (default, `-strategy`/`TULIP_STRATEGY`):
  equal thirds in XIU/VFV/XEF, each one's share moved to ZAG while it trades
  below its 200-day mean, rebalanced **monthly**. Chosen by backtest
  ([docs/backtests](docs/backtests/README.md)): it matches equal-weight
  buy-and-hold with a slightly shallower drawdown and is robust to its
  lookback; `momentum-v1` was retired (whipsaw, ~2%/yr). `equal-weight` is
  the plain alternative. Reproduce: `go run . backtest -compare`.
- **Cycles** run at 10:05 and 15:00 Toronto on TSX trading days (or on demand
  via the `cycle_run` MCP tool). During the **first 5 trading days of a
  month** the allocator computes targets from bars completed by month-end
  (dividend-adjusted, as backtested) and the shared `strategy.Rebalance`
  turns them into orders: **sells first, buys once no sell is pending**, a 3%
  drift band, never two suggestions for one symbol. Each passes Thorn and
  becomes a pending **suggestion** paged to ntfy topic `tulip-approvals`. On
  target → `rebalance.done` for the month.
- **Thorn knobs** (env): `TULIP_THORN_MAX_ORDER_VALUE`,
  `TULIP_THORN_DAILY_LOSS_CAP`, `TULIP_THORN_MAX_POSITION_WEIGHT`,
  `TULIP_THORN_MAX_WEIGHT_BY_SYMBOL` (e.g. `ZAG.TO=1`),
  `TULIP_THORN_MAX_SUGGESTIONS_PER_DAY`.
- **Approve** on the page the notification links to (`/approve/<id>`), with
  **your passphrase**. It executes at once — only during TSX hours, at a fresh
  quote newer than the signal bar, inside the price band, after Thorn re-checks.
  Unapproved suggestions expire after 30 minutes.
- **Paper training** (ADR 0005): `TULIP_AUTOEXECUTE=paper` fills the rules'
  own suggestions in the paper book without approval (same execution checks,
  journaled `order.auto_executed`). Paper mode only; MCP/brain proposals still
  wait for a human.
- **US desk** (ADR 0006, off by default): `TULIP_US=on` adds a second desk for
  US-listed ETFs (IVV, EFA, safe IEF; trend-filter-200; benchmark IVV; NYSE
  calendar) with its own journal (`data/tulip-us.db`), pages under `/us/` and
  a `desk` argument on every MCP tool. Paper only, in one of two modes:
  `TULIP_US_MODE=paper` (default, synthetic fills) or `broker-paper`, which
  places the orders on an IBKR **paper** account through an IB Gateway on
  `127.0.0.1:$TULIP_US_IBKR_PORT` (default 4002) and keeps its own journal
  (`data/tulip-us-ibkr.db`). The homelab has run `broker-paper` since
  2026-12-08. Knobs: `TULIP_US_AUTOEXECUTE=paper`,
  `TULIP_US_SYMBOLS`, `TULIP_US_STRATEGY`, `TULIP_US_BENCHMARK`, `TULIP_US_SHADOW`,
  `TULIP_US_DB`, `TULIP_US_THORN_*` (same names as `TULIP_THORN_*`). The MCP
  `kill_switch_arm` arms every desk.
- **Service settings** (env): `TULIP_API_TOKEN` (bearer token for `/mcp`;
  unset = 503), `TULIP_NTFY_URL` and `TULIP_NTFY_TOPIC` (default
  `tulip-approvals`), `TULIP_PUBLIC_URL` (base of the links in notifications).
  Flags: `-addr` (`:8080`), `-db` (`data/tulip.db`), `-mode`, `-symbols`,
  `-strategy`; `go run . backtest -h` lists the backtest's own.
- **Set the passphrase** (once, on your own machine — only the hash goes in
  the cluster):
  ```bash
  go run . hash-passphrase        # type a 12+ character passphrase
  # seal the printed hash as TULIP_APPROVAL_PASSPHRASE_HASH (Homelab services/tulip)
  ```
  Without it, approvals are disabled (fail closed) and suggestions just expire.
- **Benchmark:** a second book buys XIU.TO once with the same 10,000 CAD and
  holds it; both books are marked daily. A strategy that doesn't beat it isn't
  promoted.
- **Claude Code (MCP):** `tulip_status`, `journal_list`, `portfolio`,
  `suggestions_pending`, `propose`, `review_suggestion`, `decline`,
  `kill_switch_arm`, `cycle_run`, and read-only `broker_account`,
  `rebalance_preview`, `scorecard`.
  No tool approves, executes or disarms — `tools_test.go` enforces the list.
  **An agent must never read the approval secret, call `/approve` or
  `/killswitch`, or approve on the operator's behalf** (ADR 0002 §3).

## Justifications, shadow books, scorecard (ADR 0004)

- **Every suggestion carries a justification**; `Desk.Propose` refuses one
  without (all sources: rules, brain, Claude Code). Rebalance suggestions
  give:
  - the rule with its numbers (e.g. "XEF.TO closed at 50.44, 1.0% above its
    200-day average");
  - what the order does to the book, and the signal date;
  - for a sell, the estimated realized gain or loss (cash account).

  The review page shows it all; the push shows the first line.
- **Shadow books:** every pre-registered candidate (`strategy.Candidates`:
  trend-filter-200, equal-weight, trend-ensemble, dual-momentum-12m,
  inverse-vol-60) trades an unapproved 10k paper book on the live schedule,
  in `shadow.*` journal kinds only. `TULIP_SHADOW=off` disables them.
- **`scorecard` (MCP, read-only):** every book from a common start: return,
  max drawdown, trades, sells, fees, realized P&L, plus what each candidate
  would hold today and why. The promotion rule (12 months + backtest gate,
  operator decides) is in ADR 0004.
- **`/scorecard` page** (read-only, phone-friendly): the same comparison
  plus each candidate's current holdings and reasons. Cached for 10 minutes.
- **`/charts` page** (read-only, phone-friendly): the scorecard drawn. Book
  values indexed to 100 since the common start plus each book's drop from
  peak (the same marks the scorecard measures); the pre-registered backtest
  as growth of $10,000 on a log scale with the held-out 30% shaded ($4.95
  per order, recomputed daily); a flow diagram per strategy — each ETF →
  the rule's test → today's weight, with the reasons; and the decision
  pipeline (rules → proposed → Thorn → Claude review → you / paper training
  → Thorn at fill → fills) with journal counts at each step.
- **Monthly push:** one ntfy message per month, right after that month's
  shadow rebalance. It gives return, max drop and sells per book, and opens
  `/scorecard` when tapped. In the first month it lists positions instead.

## Co-pilot mode (Questrade, real account — ADR 0003)

Questrade's API is **read-only for retail clients**, so Tulip never trades:
`-mode copilot` (or `TULIP_MODE=copilot`) reads **one** account
(`TULIP_QUESTRADE_ACCOUNT`) and **you place every order yourself** in Questrade.

- **Sizing** (the strategy's cash, equity, holdings, and Thorn's checks) comes
  from a fresh account snapshot. If the account can't be read, **nothing is
  proposed** (`broker.unavailable`).
- **Suggestions** stay open until the session closes; the page tells you what
  to place. Approving in Tulip is disabled (`ErrCoPilot`) — Decline still works.
- **Reconciliation** polls today's executions every 3 minutes from the open to
  an hour after the close. Each execution is journaled once (`executions_seen`),
  partial fills are aggregated per order, and an order matching a suggestion
  (same symbol and side, same day, placed before it closed) records
  `suggestion.acted` with slippage; anything else is a `broker.manual_trade`,
  excluded from the strategy's record.
- **Daily loss cap** uses the account's first equity of the day (`broker.mark`).
  Caps are tunable: `TULIP_THORN_MAX_ORDER_VALUE`, `TULIP_THORN_DAILY_LOSS_CAP`,
  `TULIP_THORN_MAX_POSITION_WEIGHT`.
- **Token:** a Questrade manual-authorization refresh token, sealed as
  `QUESTRADE_REFRESH_TOKEN`, only **bootstraps**: tokens are single-use, so the
  rotated one is persisted (0600, atomic) next to the journal before use. A
  re-sealed value is detected by hash and re-bootstraps. Health:
  `tulip_broker_auth_ok`, `broker.auth_ok` / `broker.auth_failed` events.
  **Never use the token anywhere else** — one stray refresh spends it and
  breaks Tulip's chain.

## Stages

| Stage | Broker | Risk |
|---|---|---|
| **v1** | `PaperBroker` — synthetic fills at quote + slippage | none; proves the loop and calibrates Claude on paper |
| **v2** | Questrade **co-pilot** — read-only API, the operator places every order (ADR 0003; the practice stage no longer exists) | real, capped by Thorn and by you |
| **US desk** | IBKR **paper** account — Tulip places the orders through the API (ADR 0006) | none; proves real order handling |
| **v3** | automatic execution — needs a broker whose API allows retail orders | real |
| **v4?** | autonomy inside Thorn's limits | only if the journal earns it over months |

(Canada constraints baked in: no Alpaca live, no Wealthsimple API — see ADR 0001.)

## Layout

```
main.go                 # entrypoint: flags, lifecycle, desks
tools.go                # the MCP tool table
copilot.go, ibkr.go     # wiring for the Questrade co-pilot and the IBKR desk
backtest.go             # the backtest command
internal/loop/          # the autonomy: wake → observe → think → gate → suggest
internal/strategy/      # allocators and the shared Rebalance
internal/backtest/      # backtester
internal/thorn/         # the deterministic risk gate
internal/broker/        # paper fills
internal/questrade/     # read-only Questrade client (accounts, balances, positions, executions)
internal/ibkr/          # orders and reconciliation on an IBKR paper account, through IB Gateway
internal/approval/      # passphrase check and attempt limits
internal/calendar/      # exchange calendars (TSX, NYSE)
internal/portfolio/, internal/shadow/   # positions; shadow books (ADR 0004)
internal/desk/          # suggest → approve (paper) / reconcile (co-pilot)
internal/marketdata/    # interface: free quotes/candles today, subscriptions later
internal/journal/       # append-only SQLite registry (the product)
internal/notify/        # ntfy suggestion pages with action buttons
internal/mcp/           # supervision surface (streamable HTTP)
internal/web/           # approval, kill switch, scorecard and charts pages
docs/adr/               # decision log — read 0001 before the code
```

## Deployment

Built and operated through the Homelab platform golden path: GitHub Actions
→ `ghcr.io/blacklotus89898/tulip:<sha>` → Backstage scaffolder PR → ArgoCD →
`https://tulip.lab.home`. Secrets (API token, passphrase hash, broker logins) live only
as SealedSecrets in the Homelab repo — nothing secret-shaped ever lands in
this public repo.

Pages on `https://tulip.lab.home` (LAN only): `/` redirects to
[`/charts`](https://tulip.lab.home/charts); [`/scorecard`](https://tulip.lab.home/scorecard);
`/approve/{id}` and `/killswitch` (operator only, passphrase-gated); `/health`;
`/metrics`; `/charts.json` (the data behind the charts). The US desk has the same
pages under `/us/`.
`POST /mcp` needs the MCP bearer token.

## License

[MIT](LICENSE)
