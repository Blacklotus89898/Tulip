# Plan: the IBKR paper desk (ADR 0006)

The order of work for [ADR 0006](../adr/0006-ibkr-us-paper-desk.md) and its
2026-12-01 amendment (cited as A1–A8). Each step is one PR unless it says
otherwise, and each PR keeps `gofmt`, `go vet` and `go test` green.

**Already done:** the US universe backtest (#5), the NYSE calendar (#6), and
the second desk on synthetic fills (#8). The `us` desk's 12-month shadow
clock has been running since then.

## Step 0: operator preconditions (blocks the spike) — done
- [x] IBKR Pro account open and funded; paper account created from it.
- [x] Note the paper account's **own username**. The cluster never gets the
      live login (A3).
- [x] In the paper account: US ETF trading permission; decide on a US market
      data subscription only if the spike shows paper fills need it (A6).
      Not needed: a paper LMT filled without one (spike results).
- [x] No credentials ever go in this repo, an issue or a PR (public repo).

PR rules (Tulip AGENTS.md): conventional title citing the ADR, e.g.
`feat: … (ADR 0006) (#N)`; ADR text lands first with status Proposed. Laptop
credential handling follows the `homelab-secrets` skill (OS keychain, no
plaintext); changes on the Proxmox/k3s side follow `homelab-safety`.

## Step 1: spike (branch `spike/ibkr`, never merged as-is, never deployed) — done (#16)
Unticked boxes below were not tested in the spike; ADR 0006 "Spike results"
lists them under *Not yet tested*.
Goal: prove or disprove the library, the Gateway image and the open questions
before any refactor. Run the Gateway locally with Docker, paper mode,
published on 127.0.0.1 only.

Credentials on the laptop (paper login only, A3):
- [x] Source of truth is the operator's password manager. For the spike, the
      password is copied into the OS keychain (Windows Credential Manager /
      libsecret) and written at run time to a Docker secret file read through
      `TWS_PASSWORD_FILE` (not `TWS_PASSWORD_PAPER_FILE`: gnzsnz reads the
      `_PAPER` names only in dual mode — Homelab #98); the file lives outside the repo and is deleted
      after each run. No `.env` with the password, no shell history.
- [x] Agents never read it: no MCP tool, script output or log returns the
      username or password, and the spike's notes record behaviour, not values.

Image:
- [x] Build from the gnzsnz Dockerfile at a tag published **before** the
      ibcontroller switch (A1); record Gateway + IBC versions and the digest.
      The spike ran upstream's image; our own build came with step 6
      (private repo `tulip-ibgateway`: gnzsnz `v10.50.1i-stable`, IBC 3.24.2,
      tag and base image pinned by SHA/digest).

Acceptance list (each box is a test or a written observation in the spike notes):
- [x] Connect, handshake, `nextValidId`; first request after it is answered (A5).
- [x] `reqAccountSummary` (one subscription) and `reqPositions` return USD cash and holdings.
- [ ] `reqContractDetails` resolves IVV, EFA, IEF to conIds (done); the §4 guard refuses `XIU.TO` and a CAD contract (not tested).
- [x] Marketable LMT DAY buy of 1 IVV: `openOrder` (permId), `orderStatus`, `execDetails`, `commissionAndFeesReport` all arrive; record their order.
- [x] Is `orderRef` echoed on the Execution object? On `openOrder`? On `completedOrder`? (A5)
- [x] `reqOpenOrders`, `reqCompletedOrders`, `reqExecutions` find the order by `orderRef` after a client restart.
- [ ] Forced Gateway restart mid-session: reconnect, 1101/1102 handling, reconcile, no duplicate submit.
- [x] Paper login: does the paper username log in alone? Does it ask for 2FA? (A3)
      Alone, and no 2FA on the cluster's first login (2026-12-06).
- [ ] Which order precautions are on; does a paper LMT fill without a data subscription? (A6)
- [x] Library handles the protobuf messages and `CommissionAndFeesReport` (A8).
- [ ] Gateway memory and CPU at idle and during a cycle (sets §6 requests/limits).
      Idle only: 569 MiB (spike), 545 MiB / 2m CPU in the cluster (2026-12-07).
- [ ] Flex Web Service can return yesterday's executions for a missed-day backstop (A5).

Exit: a short "spike results" section appended to ADR 0006. If the Go library
fails, record why and reconsider rust-ibapi or vendoring the subset (§5).

## Step 2: desk mode (`refactor(desk): explicit desk mode (ADR 0006 A4)`) — done (#14)
No IBKR code. Pure safety refactor.
- `Desk.Mode` with `paper | copilot | broker-paper`; `CoPilot()` becomes `Mode == copilot`.
- Construction refuses a Questrade account with any mode but `copilot`.
- Tests pin: `tsx` in co-pilot still refuses `Approve` and `AutoExecute`;
  `paper` behaves exactly as before (existing tests unchanged).

## Step 3: async broker interface (`refactor(broker): submit/ack interface (ADR 0006 A5)`) — done (#15)
**Done.** Left for step 4: releasing a working order, reserving its cash and
blocking a second order on its symbol across cycles.
Also step 4: async fills through `Reconcile`, matched by order reference.
- `broker.Broker` interface: `Submit(ctx, Order) (Ack, error)`; fills come
  back as `desk.Execution` through `Reconcile`.
- `broker.Paper` implements it and fills immediately, so `paper` mode output
  is byte-identical (golden test on journal payloads).
- Benchmark and shadow books keep the synthetic path explicitly.
- Network calls made under `d.mu` take a deadline.
- New journal kinds: `order.submitting`, `order.submitted`, `order.cancelled`,
  `order.expired`, `order.lost`.

## Step 4: IBKR broker (`feat(ibkr): broker over IB Gateway (ADR 0006)`) — done (#17, #18)
Split in two PRs. **4a (desk side, no IBKR code):** working orders, cash
reservation, one order per symbol, execution matching by orderRef then permId
(never the order id, which restarts at 1), `broker-paper` refused by
auto-execute. **4b:** everything that talks to the Gateway, plus:
- reconnect before a submit or sync, with a gap between attempts.

**4b is built (`internal/ibkr`) but not wired. Its read-only test passed against a
paper Gateway on 2026-12-03, and so did a 1-share order with its sync.** Moved to step 5:
- wiring in `main.go` (`Validate` still refuses `broker-paper`);
- sizing the desk from `Account()` USD cash and holdings (only the read exists);
- computing the lowest allowed order id from the journal;
- reconciling the whole desk after a reconnect;
- closing expired and lost orders;
- alerting on `broker.execution_correction`;
- metrics.

- Go 1.25 -> 1.26 in `go.mod` and the Dockerfile (same PR); `scmhub/ibapi` pinned.
- `internal/ibkr`: a Tulip-owned `Conn` interface holding exactly the §5
  subset, an adapter over scmhub/ibapi, and a fake `Conn` for tests.
- Behaviour, each with a test against the fake:
  - write-ahead submit (A5); never resend a claimed suggestion;
  - §4 Canadian-listing guard (test pinned, no env override);
  - working-order cash reservation and one-order-per-symbol rule;
  - marketable LMT DAY, `outsideRth=false`, limit from the band;
  - executions once per execId, corrections superseding;
  - matching by orderRef then permId; foreign orders -> `broker.manual_trade`;
  - reconnect: back off, re-subscribe, reconcile before the next submit;
  - error codes 100, 103, 326, 502, 504, 1100, 1101, 1102 handled;
  - self rate limit well under 50 msg/s.
- One integration test against a paper Gateway behind `//go:build ibkr`.
- Metrics: `tulip_broker_connected{desk="us"}`, submit/fill counters,
  reconnects. Nothing secret in logs, journal, metrics or ntfy.

**Before step 6/7:** the paper account must hold none of IVV, EFA, IEF (spike
leftovers cause `broker.mismatch`). The Homelab change that sets
`TULIP_US_MODE=broker-paper` must remove `TULIP_US_AUTOEXECUTE` in the same
commit, or the service exits at start and takes the TSX desk with it. The
account's USD cash should be at least the desk's starting cash (10,000), or
the rest of the book's cash sits idle and the desk trails its shadow books.

## Step 5: schedule and alerts (`feat(loop): us desk end-of-day reconcile`) — done (#19)
- End-of-day reconcile after 16:00 ET, finished well before the 23:30 ET
  Gateway restart (A5).
- Startup reconcile runs before the first cycle may submit.
- `broker.unavailable` after N minutes down during market hours pages once
  (golden-signals noise budget).

## Step 6: Homelab PR (`services/tulip/`) — done (Homelab #95–#98, #102, #104)
Shipped 2026-12-06: the sidecar is logged in to the paper account, Tulip does
not use it until step 7. What changed from the list below:
- Credentials: `TWS_USERID` (secretKeyRef) and `TWS_PASSWORD_FILE`; the
  `_PAPER` names are read only in dual mode (#98).
- No `JAVA_HEAP_SIZE`: upstream applies it with `sed -i` in the install dir,
  which crashed the sidecar (#96). Default heap; limit 1536Mi.
- Writable root filesystem, accepted: the Gateway writes all over its home
  and its install lives inside it; read-only hung the login (#99, reverted
  in #102; reason in the deployment comment, Trivy ignore in #104).
- NetworkPolicy: only 8080 into the pod. Upstream always runs socat on
  0.0.0.0:4004 → 4002, so without it the API was reachable cluster-wide.
- Image from the private repo `tulip-ibgateway`, pulled with `tulip-ghcr-pull`.

Open: record the password's rotation date (waits for Homelab's credentials
inventory). Original list:
- Gateway sidecar from our GHCR image, by digest; API on 127.0.0.1:4002 only,
  no Service/NodePort/route; VNC off.
- SealedSecret with the **paper** username/password, mounted only into the
  sidecar via `_FILE` variables. Tulip's own container does not mount it: it
  only talks to 127.0.0.1:4002, so a bug or a prompt-injected proposal in
  Tulip has no path to the login.
- Add the secret to Homelab AGENTS.md's never-read list next to
  `tulip-questrade` and `tulip-approval-*`.
- Record its rotation date with the other expiring credentials (password
  changes in IBKR's portal mean a re-seal, then a sidecar restart).
- `TRADING_MODE=paper`, `READ_ONLY_API=no`, `TWS_ACCEPT_INCOMING=reject`,
  `AUTO_RESTART_TIME=11:30 PM` in `America/New_York` (no `JAVA_HEAP_SIZE`, see above).
- Renovate: ignore the ibcontroller major switch (A1). Not needed: our build
  pins the upstream tag in `tulip-ibgateway/UPSTREAM`, changed only by hand.
- SLO probe on `tulip_broker_connected`: the `TulipGatewayDisconnected` alert
  (US market hours, 20 min).
- Mind the worker disk (~82% full): one image, no old tags.

## Step 7: run it — running since 2026-12-08
- Precondition: AGENTS.md says agents never extend auto-execute beyond paper
  mode. `broker-paper` sends real orders to an IBKR *paper* account, so ADR 0005
  must state in writing that this counts as paper mode, and AGENTS.md must name
  `broker-paper` next to `paper`. Merge that wording before this step; never
  enable auto-execute for any live account.
- `TULIP_US_MODE=broker-paper`, auto-execute on (ADR 0005 rules unchanged).
- Watch the first week by hand: every suggestion has exactly one order, every
  order a fill or a cancel, no `order.lost`.

## Not in this plan
Live IBKR trading (needs its own ADR, §7), the ibcontroller migration
(dated follow-up, A1), options, margin, shorting, fractional shares.
