package ibkr

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/broker"
	"github.com/Blacklotus89898/Tulip/internal/desk"
)

// usExchanges is the §4 guard: only a USD contract listed on one of these may
// be ordered. IBKR Canada forbids API orders on Canadian exchanges. No
// configuration overrides this list.
var usExchanges = map[string]bool{"ARCA": true, "NASDAQ": true, "NYSE": true, "BATS": true, "AMEX": true}

// feeWait is how long Sync waits for a commission report before booking an
// execution without one.
const feeWait = 5 * time.Minute

// redialGap is the shortest time between two dial attempts.
const redialGap = 30 * time.Second

// Broker places orders over a Conn, dialing again when the session is gone
// (the Gateway restarts every night).
type Broker struct {
	Dial func(ctx context.Context) (Conn, error)
	Now  func() time.Time

	mu   sync.Mutex
	conn Conn
	last time.Time // last dial attempt
}

func (b *Broker) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// session returns a usable Conn, dialing if needed.
func (b *Broker) session(ctx context.Context) (Conn, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil {
		if b.conn.Alive() {
			return b.conn, nil
		}
		_ = b.conn.Close()
		b.conn = nil
	}
	if !b.last.IsZero() && b.now().Sub(b.last) < redialGap {
		return nil, fmt.Errorf("no Gateway session; next attempt in %s", redialGap-b.now().Sub(b.last))
	}
	b.last = b.now()
	c, err := b.Dial(ctx)
	if err != nil {
		return nil, err
	}
	b.conn = c
	return c, nil
}

var _ broker.Broker = (*Broker)(nil)

func notSent(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{broker.ErrNotSent}, a...)...)
}

// Submit sends one order, never twice for the same suggestion.
func (b *Broker) Submit(ctx context.Context, o broker.Order) (broker.Ack, error) {
	if o.SuggestionID == "" || o.Qty < 1 || o.Limit <= 0 || (o.Side != "buy" && o.Side != "sell") {
		return broker.Ack{}, notSent("invalid order: %s %d %s, limit %.2f", o.Side, o.Qty, o.Symbol, o.Limit)
	}
	conn, err := b.session(ctx)
	if err != nil {
		return broker.Ack{}, notSent("%v", err)
	}
	c, err := conn.Contract(ctx, o.Symbol)
	if err != nil {
		return broker.Ack{}, notSent("contract %s: %v", o.Symbol, err)
	}
	if c.Symbol != o.Symbol || c.Currency != "USD" || !usExchanges[c.PrimaryExchange] {
		return broker.Ack{}, notSent("%s is not a US listing (%s %s %s)", o.Symbol, c.Symbol, c.Currency, c.PrimaryExchange)
	}
	// Already there? A failed look is not "no": send nothing.
	orders, err := conn.Orders(ctx)
	if err != nil {
		return broker.Ack{}, notSent("cannot check for an earlier order: %v", err)
	}
	for _, s := range orders {
		if s.Ref == o.SuggestionID {
			return ack(s.OrderID, s.PermID), nil
		}
	}
	execs, err := conn.Executions(ctx)
	if err != nil {
		return broker.Ack{}, notSent("cannot check for an earlier fill: %v", err)
	}
	for _, e := range execs {
		if e.Ref == o.SuggestionID {
			return ack(e.OrderID, e.PermID), nil
		}
	}
	orderID, permID, err := conn.Place(ctx, LimitOrder{Ref: o.SuggestionID, Symbol: o.Symbol, Side: o.Side, Qty: o.Qty, Limit: o.Limit})
	if err != nil {
		return broker.Ack{}, err
	}
	return ack(orderID, permID), nil
}

func ack(orderID, permID int64) broker.Ack {
	return broker.Ack{OrderID: strconv.FormatInt(orderID, 10), PermID: id(permID)}
}

func id(n int64) string {
	if n == 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

// SyncResult is what one reconciliation did.
type SyncResult struct {
	Booked, Cancelled int
	// Unfound are working orders the broker no longer shows. They stay
	// working (blocking their symbol) until the operator looks.
	Unfound []string
}

// Sync books the broker's executions on the desk and closes cancelled orders.
// Orders are read before executions, so a fill that a status counts is in the
// executions.
func (b *Broker) Sync(ctx context.Context, d *desk.Desk) (SyncResult, error) {
	var r SyncResult
	conn, err := b.session(ctx)
	if err != nil {
		return r, err
	}
	orders, err := conn.Orders(ctx)
	if err != nil {
		return r, err
	}
	execs, err := conn.Executions(ctx)
	if err != nil {
		return r, err
	}
	now := b.now()
	var out []desk.Execution
	for _, e := range execs {
		if e.FeeCurrency == "" && now.Sub(e.At) < feeWait {
			continue // booked once: wait for its fee
		}
		out = append(out, toDesk(e))
	}
	if r.Booked, err = d.ReconcileOrders(ctx, out); err != nil {
		return r, err
	}
	st, err := d.LoadState(ctx)
	if err != nil {
		return r, err
	}
	for _, w := range st.Working {
		var found *OrderState
		for i, s := range orders {
			if s.Ref == w.ID || (w.PermID != "" && id(s.PermID) == w.PermID) {
				found = &orders[i]
			}
		}
		switch {
		case found == nil:
			r.Unfound = append(r.Unfound, w.ID)
		case (found.Status == "Cancelled" || found.Status == "ApiCancelled") && float64(w.Filled) >= found.Filled:
			if err := d.CloseOrder(ctx, w.ID, desk.KindOrderCancelled, "broker status "+found.Status); err != nil {
				return r, err
			}
			r.Cancelled++
		}
	}
	return r, nil
}

// toDesk maps an execution. Anything that is not a USD stock is renamed so it
// can never match an order, and only USD fees enter the USD book.
func toDesk(e Execution) desk.Execution {
	side := strings.ToLower(e.Side)
	switch e.Side {
	case "BOT":
		side = "buy"
	case "SLD":
		side = "sell"
	}
	symbol, ref, perm := e.Symbol, e.Ref, id(e.PermID)
	if e.SecType != "STK" || e.Currency != "USD" {
		symbol, ref, perm = e.Symbol+"."+e.SecType+"."+e.Currency, "", ""
	}
	fee := 0.0
	if e.FeeCurrency == "USD" {
		fee = e.Fee
	}
	return desk.Execution{ID: e.ID, OrderID: id(e.OrderID), OrderRef: ref, PermID: perm, Symbol: symbol,
		Side: side, Qty: e.Shares, Price: e.Price, Fee: fee, At: e.At}
}

// Holdings keeps the allowlisted USD stock positions, in whole shares. The
// account also reports currencies as positions; those are not holdings.
func (a Account) Holdings(allow []string) map[string]int {
	out := map[string]int{}
	for _, p := range a.Positions {
		for _, s := range allow {
			if p.Symbol == s && p.SecType == "STK" && p.Currency == "USD" && p.Qty >= 1 {
				out[s] = int(p.Qty)
			}
		}
	}
	return out
}
