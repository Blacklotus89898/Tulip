# ADR 0005: Paper training — the rules' suggestions fill the paper book without approval

**Status:** Accepted (2026-10-27), operator decision
**Amends:** [ADR 0002 §3](0002-strategy-brain-approvals.md) for the **paper** book only
**Relates to:** [ADR 0003](0003-questrade-copilot.md) (co-pilot), [ADR 0004](0004-shadow-books-promotion.md) (shadow books)

## Context

The operator places every real order themselves (ADR 0003: Questrade's retail
API is read-only). Approving *paper* orders adds friction without protecting
any money, and approvals are not yet enabled (no sealed passphrase), so the
live paper book would sit in cash while every suggestion expired. The operator
asked (2026-10-27): run paper as a **training phase without approval**; turn
approvals on later, when they are ready, so Tulip records and tracks what was
actually traded.

## Decision

1. **`TULIP_AUTOEXECUTE=paper`** (operator-set, in the Homelab manifest) lets
   the loop fill the paper strategy book's suggestions immediately. Any other
   non-empty value refuses to start; so does `paper` with `-mode copilot`.
2. **Only the rules' own suggestions** (`source == "rules"`, proposed by the
   loop) auto-execute. Proposals from the MCP token (`claude-code`) or the
   brain stay pending for a human, exactly as before — a proposal can never
   approve itself. There is no HTTP route or MCP tool for it (`tools_test`).
3. **Same execution path as an approval:** `Desk.AutoExecute` claims the
   suggestion single-use (`approvals_used`) and runs the shared execution
   checks — fresh quote, price band, Thorn again (kill switch, caps, daily
   loss). It refuses in co-pilot mode even if the flag were set.
4. **Journaled as `order.auto_executed` (`by: paper-training`)**, never
   `approval.accepted`; `service.started` carries `auto_execute`. The training
   period stays separable from the approved period in every later analysis.
5. **No approval page for these:** the ntfy approval link is not sent for an
   auto-filled suggestion (the monthly scorecard push still reports).
6. **Rebalance in one cycle:** after sells fill, the cycle re-plans once so
   buys are sized from the cash the sells freed.

## Consequences

- The live strategy book now trades monthly like `shadow:trend-filter-200`;
  the two differ only by Thorn's live caps (equities ≤ 40%, order value) and
  slippage — expect near-twins on the scorecard.
- The approval boundary for agents is unchanged: Claude Code still never
  reads `tulip-approval*`, calls `/approve` or `/killswitch`, and never
  enables auto-execution beyond paper or for other sources.
- **Leaving training** = remove `TULIP_AUTOEXECUTE`. Then either approvals
  (sealed passphrase) for paper, or co-pilot mode (ADR 0003) to record and
  reconcile what the operator actually traded in Questrade.

## Amendment 2026-12-08: an IBKR paper account counts as paper (ADR 0006 step 7)

**Status:** Accepted when the operator merges it (2026-12-08). Merging is the decision.

ADR 0006 adds `broker-paper`: the US desk sends real orders to an IBKR
**paper** account through the Gateway. For this ADR, that counts as paper mode.
- **No money is at risk.** The account is simulated, and the cluster holds only
  the paper login (ADR 0006 A3); it has no secret that can trade money.
- **Leaving training stays the same:** remove the variable.

1. **The variable:** `TULIP_US_AUTOEXECUTE=paper` is allowed with
   `TULIP_US_MODE=broker-paper` (operator-set, in the Homelab manifest).
   `copilot` still refuses it.
2. **Unchanged:** every other rule of this ADR. Only the rules' own
   suggestions; the same single-use claim and execution checks (fresh quote,
   price band, Thorn, kill switch); journaled as `order.auto_executed`.
   On top, the broker desk's own checks apply (ADR 0006, step 5 amendment):
   free USD cash, holdings, `broker.mismatch`, `order.lost` paging.
3. **One extra guard:** Tulip refuses auto-execution unless the connected
   account is an IBKR paper account (its ID starts with `DU`). A Gateway
   logged in to a live account can therefore never auto-trade, whatever the
   variables say.
4. **Never live.** Auto-execution of a live account (Questrade or IBKR) is
   out of scope; live IBKR trading needs its own ADR (ADR 0006 §7).
5. **First week by hand:** every auto-executed suggestion has exactly one
   order, every order a fill or a cancel, no `order.lost` (ADR 0006 step 7).
