package desk

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/portfolio"
)

// Working orders at a real broker (ADR 0006 A5): sent, or possibly sent, and
// not finished. Until it finishes, an order blocks its symbol and a buy keeps
// its cash reserved.

// KindExecutionCorrection records a broker correction of an execution already
// in the book. It is not applied automatically: the operator must look.
const KindExecutionCorrection = "broker.execution_correction"

// WorkingOrder is one unfinished broker order, replayed from the journal.
type WorkingOrder struct {
	ID      string  `json:"id"` // suggestion id = the broker's order reference
	OrderID string  `json:"order_id,omitempty"`
	PermID  string  `json:"perm_id,omitempty"`
	Symbol  string  `json:"symbol"`
	Side    string  `json:"side"`
	Qty     int     `json:"qty"`
	Limit   float64 `json:"limit"`
	Filled  int     `json:"filled,omitempty"`
}

// Reserved is the cash the working buys may still spend.
func (s *State) Reserved() float64 {
	sum := 0.0
	for _, o := range s.Working {
		if o.Side == "buy" && o.Qty > o.Filled {
			sum += float64(o.Qty-o.Filled) * o.Limit
		}
	}
	return sum
}

func (s *State) workingOn(symbol string) bool {
	for _, o := range s.Working {
		if strings.EqualFold(o.Symbol, symbol) {
			return true
		}
	}
	return false
}

// orderBook replays every order ever sent, finished or not.
type orderBook struct {
	all   map[string]*WorkingOrder
	done  map[string]bool
	order []string
}

func newOrderBook() *orderBook {
	return &orderBook{all: map[string]*WorkingOrder{}, done: map[string]bool{}}
}

func (b *orderBook) apply(kind string, payload []byte) {
	var p struct {
		WorkingOrder
		SuggestionID string `json:"suggestion_id"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return
	}
	switch kind {
	case KindOrderSubmitting:
		w := p.WorkingOrder
		w.OrderID, w.PermID, w.Filled = "", "", 0
		b.all[w.ID] = &w
		b.order = append(b.order, w.ID)
	case KindOrderSubmitted:
		if o := b.all[p.ID]; o != nil {
			o.OrderID, o.PermID = p.OrderID, p.PermID
		}
	case KindOrderRejected, KindOrderCancelled, KindOrderExpired, KindOrderLost:
		b.done[p.ID] = true
	case portfolio.KindFill: // Fill.Qty shares the "qty" key
		if o := b.all[p.SuggestionID]; o != nil {
			o.Filled += p.Qty
		}
	}
}

// byPermID is the one order with this permanent id; nil if none or several.
func (b *orderBook) byPermID(id string) *WorkingOrder {
	var found *WorkingOrder
	for _, o := range b.all {
		if id != "" && o.PermID == id {
			if found != nil {
				return nil
			}
			found = o
		}
	}
	return found
}

func (b *orderBook) working() []WorkingOrder {
	var out []WorkingOrder
	for _, id := range b.order {
		if o := b.all[id]; !b.done[id] && o.Filled < o.Qty {
			out = append(out, *o)
		}
	}
	return out
}

// MaxOrderID is the highest broker order id journaled, so a new session can
// number above it.
func (d *Desk) MaxOrderID(ctx context.Context) (int64, error) {
	evs, err := d.J.ByKinds(ctx, KindOrderSubmitted)
	if err != nil {
		return 0, err
	}
	var top int64
	for _, e := range evs {
		var p struct {
			OrderID string `json:"order_id"`
		}
		if json.Unmarshal(e.Payload, &p) == nil {
			if n, err := strconv.ParseInt(p.OrderID, 10, 64); err == nil {
				top = max(top, n)
			}
		}
	}
	return top, nil
}

// SentAt is when each order was first journaled as being sent.
func (d *Desk) SentAt(ctx context.Context) (map[string]time.Time, error) {
	evs, err := d.J.ByKinds(ctx, KindOrderSubmitting)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, e := range evs {
		var p struct {
			ID string `json:"id"`
		}
		if at, err := time.Parse(time.RFC3339Nano, e.TS); err == nil && json.Unmarshal(e.Payload, &p) == nil {
			out[p.ID] = at
		}
	}
	return out, nil
}

// CloseOrder ends a working order that will fill no further: cancelled,
// expired or lost. Reconciliation calls it.
func (d *Desk) CloseOrder(ctx context.Context, id, kind, reason string) error {
	if kind != KindOrderCancelled && kind != KindOrderExpired && kind != KindOrderLost {
		return fmt.Errorf("%q does not close an order", kind)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st, err := d.LoadState(ctx)
	if err != nil {
		return err
	}
	for _, o := range st.Working {
		if o.ID == id {
			_, err := d.J.Append(ctx, kind, "", map[string]string{"id": id, "reason": reason})
			return err
		}
	}
	return nil // already finished
}

// ReconcileOrders books the broker's executions on an order-placing desk. An
// execution belongs to a Tulip order through its order reference, else its
// permanent id (never the order id, which repeats); everything else is a manual trade, outside the strategy's
// record. Each execution is booked once: the journal entry carries its id, so
// one append both records and marks it. Fees must already be in the desk's
// currency. A late fill of a closed order is still booked. Returns how many
// executions were newly journaled.
func (d *Desk) ReconcileOrders(ctx context.Context, execs []Execution) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	evs, err := d.J.ByKinds(ctx, KindOrderSubmitting, KindOrderSubmitted, portfolio.KindFunded, portfolio.KindFill,
		KindManualTrade, KindExecutionCorrection)
	if err != nil {
		return 0, err
	}
	books, err := portfolio.Replay(evs, portfolio.Strategy)
	if err != nil {
		return 0, err
	}
	book := books[portfolio.Strategy]
	orders := newOrderBook()
	seen := map[string]bool{} // exec ids, and their base without the revision
	mark := func(id string) {
		if id != "" {
			seen[id], seen[execBase(id)] = true, true
		}
	}
	for _, e := range evs {
		orders.apply(e.Kind, e.Payload)
		var x struct {
			ExecID string `json:"exec_id"`
		}
		if json.Unmarshal(e.Payload, &x) == nil {
			mark(x.ExecID)
		}
	}

	n := 0
	for _, e := range execs {
		if e.ID == "" {
			return n, fmt.Errorf("execution without an id: %s %s", e.Side, e.Symbol)
		}
		if seen[e.ID] {
			continue
		}
		o := orders.all[e.OrderRef]
		if o == nil {
			o = orders.byPermID(e.PermID)
		}
		qty := int(e.Qty)
		ours := o != nil && o.Symbol == e.Symbol && o.Side == e.Side &&
			qty >= 1 && float64(qty) == e.Qty && e.Price > 0 && !math.IsNaN(e.Price) &&
			(e.Side == "buy" || qty <= book.Held(e.Symbol)) // never break the replay
		kind := portfolio.KindFill
		var payload any
		switch {
		case ours && seen[execBase(e.ID)]:
			kind, payload = KindExecutionCorrection, map[string]any{"exec_id": e.ID, "id": o.ID, "qty": e.Qty, "price": e.Price, "fee": e.Fee}
		case ours:
			f := portfolio.Fill{Book: portfolio.Strategy, Symbol: e.Symbol, Side: e.Side, Qty: qty, Price: e.Price,
				QuotePrice: e.Price, QuoteTime: e.At.UTC().Format("2006-01-02T15:04:05Z07:00"), Fee: e.Fee,
				SuggestionID: o.ID, ExecID: e.ID}
			if err := book.Apply(f); err != nil {
				return n, err
			}
			payload = f
		default:
			kind, payload = KindManualTrade, map[string]any{"exec_id": e.ID, "order_id": e.OrderID, "order_ref": e.OrderRef,
				"symbol": e.Symbol, "side": e.Side, "qty": strconv.FormatFloat(e.Qty, 'f', -1, 64), "price": e.Price}
		}
		if _, err := d.J.Append(ctx, kind, "", payload); err != nil {
			return n, err
		}
		mark(e.ID)
		n++
	}
	return n, nil
}

// execBase drops the part after the last period: IBKR sends a correction as
// the same execution id with a new suffix.
func execBase(id string) string {
	if i := strings.LastIndexByte(id, '.'); i > 0 {
		return id[:i] + "."
	}
	return id + "."
}

// maxLimitBand: how far through the current price a real order's limit goes.
// IBKR cancels a limit about 3% or more through the market ("at or more
// aggressive than"), so the full Thorn band is too far; 1% still fills a
// liquid ETF at once.
const maxLimitBand = 0.01

// orderLimit is the limit sent to a real broker: at most maxLimitBand through
// the current quote, and never past the band Thorn approved around the
// suggestion's reference price.
func orderLimit(side string, quote, ref, band float64) float64 {
	l := limitPrice(side, quote, math.Min(band, maxLimitBand))
	if side == "sell" {
		return math.Max(l, limitPrice(side, ref, band))
	}
	return math.Min(l, limitPrice(side, ref, band))
}

// limitPrice is the marketable limit: the reference price moved by the band
// Thorn approved, rounded inwards to cents (ADR 0006 A5).
func limitPrice(side string, ref, band float64) float64 {
	if side == "sell" {
		return math.Ceil(ref*(1-band)*100-1e-9) / 100
	}
	return math.Floor(ref*(1+band)*100+1e-9) / 100
}
