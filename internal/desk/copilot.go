package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/calendar"
	"github.com/Blacklotus89898/Tulip/internal/journal"
	"github.com/Blacklotus89898/Tulip/internal/portfolio"
)

// Co-pilot mode (ADR 0003): Tulip reads ONE real Questrade account and the
// operator places every order. Sizing and Thorn use the live account; fills
// come from reconciled broker executions, never from Tulip.

// Event kinds for co-pilot mode.
const (
	KindBrokerUnavailable = "broker.unavailable"
	KindBrokerExecution   = "broker.execution"    // one order's aggregated fills
	KindSuggestionActed   = "suggestion.acted"    // the operator placed it
	KindManualTrade       = "broker.manual_trade" // an order matching no suggestion
	KindBrokerMark        = "broker.mark"         // the account's first equity of the day
)

// Snapshot is the live account, in CAD, as the broker reports it.
type Snapshot struct {
	Cash   float64        `json:"cash"`
	Equity float64        `json:"equity"`
	Held   map[string]int `json:"held"` // whole shares by symbol
	At     time.Time      `json:"at"`
}

// AccountSource reads the real account (read-only).
type AccountSource interface {
	Snapshot(ctx context.Context) (*Snapshot, error)
}

// Mode says what a desk trades against (ADR 0006 A4). It is explicit so a
// desk can never become a real-account desk by accident.
type Mode string

const (
	ModePaper       Mode = ""             // synthetic fills; the zero value
	ModeCoPilot     Mode = "copilot"      // reads one real Questrade account; the operator trades
	ModeBrokerPaper Mode = "broker-paper" // Tulip places orders on an IBKR paper account
)

// ParseMode maps the TULIP_*_MODE strings to a Mode; "paper" and "" are paper.
func ParseMode(s string) (Mode, error) {
	switch s {
	case "", "paper":
		return ModePaper, nil
	case string(ModeCoPilot):
		return ModeCoPilot, nil
	case string(ModeBrokerPaper):
		return ModeBrokerPaper, nil
	}
	return ModePaper, fmt.Errorf("unknown desk mode %q", s)
}

// Validate refuses a desk whose mode, broker and account disagree. An
// order-placing desk is never a TSX one: IBKR Canada forbids API orders on
// Canadian exchanges (ADR 0006 §4).
func (d *Desk) Validate() error {
	switch {
	case d.Mode == ModeCoPilot && d.Account == nil:
		return errors.New("copilot mode needs an account source")
	case d.Mode == ModePaper && d.Account != nil:
		return errors.New("paper mode has no account source")
	case d.Mode == ModeCoPilot && !d.paperBroker():
		return errors.New("copilot mode cannot have a broker")
	case d.Mode == ModePaper && !d.paperBroker():
		return errors.New("paper mode cannot have a real broker")
	case d.Mode == ModeBrokerPaper && (d.paperBroker() || d.Account == nil):
		return errors.New("broker-paper mode needs a broker and an account source")
	case d.Mode == ModeBrokerPaper && d.Cal != calendar.NYSE:
		return errors.New("broker-paper mode is only for the NYSE desk")
	}
	return nil
}

// CoPilot reports whether the desk runs against a real account.
func (d *Desk) CoPilot() bool { return d.Mode == ModeCoPilot }

// ErrCoPilot: in co-pilot mode Tulip never fills — the operator trades in Questrade.
var ErrCoPilot = errors.New("co-pilot mode: place this order yourself in Questrade — Tulip only reads the account")

// sizingBook is the book Thorn and the strategy see, with its equity: the
// live account in co-pilot mode (fail closed if unreadable), the paper
// strategy book otherwise.
func (d *Desk) sizingBook(ctx context.Context, cycle string, st *State) (*portfolio.Book, float64, error) {
	if d.Account == nil {
		b := st.Books[portfolio.Strategy]
		return b, b.Equity(d.quotes(ctx, b)), nil
	}
	sctx, cancel := context.WithTimeout(ctx, ioTimeout) // Propose holds d.mu
	defer cancel()
	snap, err := d.Account.Snapshot(sctx)
	if err != nil {
		_, _ = d.J.Append(ctx, KindBrokerUnavailable, cycle, map[string]string{"error": err.Error()})
		return nil, 0, fmt.Errorf("account snapshot unavailable — proposing nothing: %w", err)
	}
	if d.Mode == ModeBrokerPaper {
		return d.brokerPaperBook(ctx, cycle, st, snap)
	}
	b := &portfolio.Book{Name: "questrade", Funded: true, Cash: snap.Cash, Positions: map[string]portfolio.Position{}}
	for sym, q := range snap.Held {
		if q > 0 {
			b.Positions[sym] = portfolio.Position{Qty: q}
		}
	}
	d.markBroker(ctx, snap.Equity)
	return b, snap.Equity, nil
}

// KindMismatch records that the account and the desk's book disagree.
const KindMismatch = "broker.mismatch"

// brokerPaperBook is the desk's own book, limited by the account: it spends no
// more than the smaller of its cash and the account's USD cash, and it needs
// the account to hold exactly what the book says. Otherwise something happened
// that the journal does not know, and nothing is proposed.
func (d *Desk) brokerPaperBook(ctx context.Context, cycle string, st *State, snap *Snapshot) (*portfolio.Book, float64, error) {
	own := st.Books[portfolio.Strategy]
	if len(st.Working) == 0 { // while an order works, fills may be on their way
		for _, sym := range d.cfg().Thorn.Allowlist {
			if own.Held(sym) != snap.Held[sym] {
				_, _ = d.J.Append(ctx, KindMismatch, cycle, map[string]any{"symbol": sym, "book": own.Held(sym), "account": snap.Held[sym]})
				return nil, 0, fmt.Errorf("account holds %d %s, the journal says %d — proposing nothing", snap.Held[sym], sym, own.Held(sym))
			}
		}
	}
	b := *own
	b.Cash = math.Min(own.Cash, snap.Cash)
	equity := b.Equity(d.quotes(ctx, &b))
	d.markBroker(ctx, equity)
	return &b, equity, nil
}

// markBroker journals the account's equity once per Toronto day: the base of
// Thorn's daily loss cap in co-pilot mode. (A same-day deposit reads as gain —
// the cap errs late, never early; the cap is sized for that.)
func (d *Desk) markBroker(ctx context.Context, equity float64) {
	today := d.now().In(calendar.Toronto).Format("2006-01-02")
	if _, ok := d.brokerMark(ctx, today); !ok {
		_, _ = d.J.Append(ctx, KindBrokerMark, "", map[string]any{"day": today, "equity": equity})
	}
}

func (d *Desk) brokerMark(ctx context.Context, day string) (float64, bool) {
	evs, err := d.J.ByKinds(ctx, KindBrokerMark)
	if err != nil {
		return 0, false
	}
	for _, e := range evs {
		var m struct {
			Day    string  `json:"day"`
			Equity float64 `json:"equity"`
		}
		if json.Unmarshal(e.Payload, &m) == nil && m.Day == day {
			return m.Equity, true
		}
	}
	return 0, false
}

func (d *Desk) brokerDayPnL(ctx context.Context, equity float64) float64 {
	if base, ok := d.brokerMark(ctx, d.now().In(calendar.Toronto).Format("2006-01-02")); ok {
		return equity - base
	}
	return 0
}

// SizingBook exposes the sizing book and its equity to the loop.
func (d *Desk) SizingBook(ctx context.Context, cycle string) (*portfolio.Book, float64, error) {
	st, err := d.LoadState(ctx)
	if err != nil {
		return nil, 0, err
	}
	return d.sizingBook(ctx, cycle, st)
}

// ---- reconciliation ----

// Execution is a broker fill, broker-agnostic.
type Execution struct {
	ID       string
	OrderID  string
	OrderRef string // order-placing desks: the suggestion id sent with the order
	PermID   string // order-placing desks: the broker's lasting order id
	Symbol   string
	Side     string // buy | sell (other sides are journaled as manual trades)
	Qty      float64
	Price    float64
	Fee      float64
	At       time.Time
}

// OrderFill is one order's aggregated, newly seen fills.
type OrderFill struct {
	OrderID  string    `json:"order_id"`
	Symbol   string    `json:"symbol"`
	Side     string    `json:"side"`
	Qty      float64   `json:"qty"`
	AvgPrice float64   `json:"avg_price"`
	Fees     float64   `json:"fees"`
	First    time.Time `json:"first"`
	Fills    int       `json:"fills"`
}

// Reconcile journals new executions once each (idempotent), aggregates them
// by order, and matches each order to a pending suggestion — same symbol and
// side, created the same Toronto day (a suggestion that expired at the close
// still matches an order placed before it); it is closed as acted on.
// Orders matching nothing are manual trades (excluded from the strategy's
// record). Returns how many orders were newly journaled.
func (d *Desk) Reconcile(ctx context.Context, execs []Execution) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	orders := map[string]*OrderFill{}
	for _, e := range execs {
		if err := d.J.ClaimExecution(ctx, e.ID); errors.Is(err, journal.ErrAlreadyUsed) {
			continue
		} else if err != nil {
			return 0, err
		}
		o, ok := orders[e.OrderID]
		if !ok {
			o = &OrderFill{OrderID: e.OrderID, Symbol: e.Symbol, Side: e.Side, First: e.At}
			orders[e.OrderID] = o
		}
		o.AvgPrice = (o.AvgPrice*o.Qty + e.Price*e.Qty) / (o.Qty + e.Qty)
		o.Qty += e.Qty
		o.Fees += e.Fee
		o.Fills++
		if e.At.Before(o.First) {
			o.First = e.At
		}
	}
	if len(orders) == 0 {
		return 0, nil
	}
	st, err := d.LoadState(ctx)
	if err != nil {
		return 0, err
	}
	actedOrders, err := d.actedOrders(ctx)
	if err != nil {
		return 0, err
	}
	ids := make([]string, 0, len(orders))
	for id := range orders {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		o := orders[id]
		o.AvgPrice = math.Round(o.AvgPrice*10000) / 10000
		if _, err := d.J.Append(ctx, KindBrokerExecution, "", o); err != nil {
			return 0, err
		}
		// A later partial fill of an order already attributed (an earlier
		// poll) belongs to the same suggestion.
		if a, ok := actedOrders[o.OrderID]; ok {
			if _, err := d.J.Append(ctx, KindSuggestionActed, "", acted(a.id, a.ref, 0, o, true)); err != nil {
				return 0, err
			}
			continue
		}
		s := matchSuggestion(st.Pending, o)
		if s == nil {
			// Placed before the session closed but polled after the
			// suggestion expired: still the strategy's trade.
			if e := matchSuggestion(st.Expired, o); e != nil && !o.First.After(e.Expires) {
				s = e
			}
		}
		if s != nil {
			if _, err := d.J.Append(ctx, KindSuggestionActed, "", acted(s.ID, s.RefPrice, s.Qty, o, false)); err != nil {
				return 0, err
			}
			actedOrders[o.OrderID] = actedRef{s.ID, s.RefPrice}
			sid := s.ID
			st.Pending, st.Expired = removeID(st.Pending, sid), removeID(st.Expired, sid)
			continue
		}
		if _, err := d.J.Append(ctx, KindManualTrade, "", o); err != nil {
			return 0, err
		}
	}
	return len(orders), nil
}

type actedRef struct {
	id  string
	ref float64
}

func acted(id string, ref float64, suggestedQty int, o *OrderFill, followUp bool) map[string]any {
	slip := 0.0
	if ref > 0 {
		slip = (o.AvgPrice - ref) / ref
		if o.Side == "sell" {
			slip = -slip
		}
	}
	m := map[string]any{
		"id": id, "order_id": o.OrderID, "filled_qty": o.Qty, "ref_price": ref,
		"avg_price": o.AvgPrice, "fees": o.Fees, "slippage": math.Round(slip*1e5) / 1e5,
	}
	if followUp {
		m["follow_up"] = true
	} else {
		m["suggested_qty"] = suggestedQty
	}
	return m
}

// actedOrders maps broker order ids already attributed to their suggestion.
func (d *Desk) actedOrders(ctx context.Context) (map[string]actedRef, error) {
	evs, err := d.J.ByKinds(ctx, KindSuggestionActed)
	if err != nil {
		return nil, err
	}
	out := map[string]actedRef{}
	for _, e := range evs {
		var m struct {
			ID      string  `json:"id"`
			OrderID string  `json:"order_id"`
			Ref     float64 `json:"ref_price"`
		}
		if json.Unmarshal(e.Payload, &m) == nil && m.OrderID != "" {
			if _, seen := out[m.OrderID]; !seen {
				out[m.OrderID] = actedRef{m.ID, m.Ref}
			}
		}
	}
	return out, nil
}

func matchSuggestion(pending []Suggestion, o *OrderFill) *Suggestion {
	day := o.First.In(calendar.Toronto).Format("2006-01-02")
	for i := range pending {
		s := &pending[i]
		if strings.EqualFold(s.Symbol, o.Symbol) && s.Side == o.Side &&
			s.Created.In(calendar.Toronto).Format("2006-01-02") == day {
			return s
		}
	}
	return nil
}

func removeID(list []Suggestion, id string) []Suggestion {
	out := list[:0]
	for _, s := range list {
		if s.ID != id {
			out = append(out, s)
		}
	}
	return out
}

// sessionClose is today's TSX close if it's still ahead, else now+ttl.
func sessionClose(now time.Time, ttl time.Duration) time.Time {
	_, close := calendar.SessionBounds(now)
	if now.Before(close) {
		return close
	}
	return now.Add(ttl)
}

// Attributed is the strategy's real record in co-pilot mode: one row per
// broker order matched to a suggestion (partials across polls summed; manual
// trades excluded), as facts for the scorecard.
func (d *Desk) Attributed(ctx context.Context) ([]map[string]any, error) {
	evs, err := d.J.ByKinds(ctx, KindSuggestionActed)
	if err != nil {
		return nil, err
	}
	type agg struct {
		id, order          string
		ref, qty, cost, fe float64
		suggested          int
		first              string
	}
	byOrder := map[string]*agg{}
	var order []string
	for _, e := range evs {
		var m struct {
			ID        string  `json:"id"`
			OrderID   string  `json:"order_id"`
			Ref       float64 `json:"ref_price"`
			Qty       float64 `json:"filled_qty"`
			Avg       float64 `json:"avg_price"`
			Fees      float64 `json:"fees"`
			Suggested int     `json:"suggested_qty"`
		}
		if json.Unmarshal(e.Payload, &m) != nil {
			continue
		}
		a, ok := byOrder[m.OrderID]
		if !ok {
			a = &agg{id: m.ID, order: m.OrderID, ref: m.Ref, first: e.TS}
			byOrder[m.OrderID] = a
			order = append(order, m.OrderID)
		}
		a.qty += m.Qty
		a.cost += m.Qty * m.Avg
		a.fe += m.Fees
		if m.Suggested > 0 {
			a.suggested = m.Suggested
		}
	}
	out := []map[string]any{}
	for _, id := range order {
		a := byOrder[id]
		avg := 0.0
		if a.qty > 0 {
			avg = math.Round(a.cost/a.qty*10000) / 10000
		}
		out = append(out, map[string]any{"id": a.id, "order_id": a.order, "suggested_qty": a.suggested,
			"filled_qty": a.qty, "ref_price": a.ref, "avg_price": avg, "fees": a.fe, "at": a.first})
	}
	return out, nil
}
