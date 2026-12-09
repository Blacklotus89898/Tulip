package ibkr

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scmhub/ibapi"
)

// sendGap keeps Tulip far under the Gateway's 50 messages a second.
const sendGap = 100 * time.Millisecond

var errDead = errors.New("gateway session is not usable: dial again")

// errBusy is the Gateway's "too many account summary requests" (code 322). A
// cancel is only acknowledged later, so requests sent close together can pile
// up past the limit of two. It clears by itself: wait and ask again.
var errBusy = errors.New("gateway is busy")

// retryBusy runs fn again, after a pause, while it fails with errBusy.
func retryBusy[T any](ctx context.Context, tries int, gap time.Duration, fn func() (T, error)) (T, error) {
	for i := 1; ; i++ {
		v, err := fn()
		if err == nil || !errors.Is(err, errBusy) || i >= tries {
			return v, err
		}
		select {
		case <-time.After(gap):
		case <-ctx.Done():
			return v, ctx.Err()
		}
	}
}

// Gateway is Conn over scmhub/ibapi. One request runs at a time. A request
// that times out kills the session, so a late answer can never be read as
// the next one's. It does not reconnect itself: Broker dials again.
type Gateway struct {
	ibapi.Wrapper // callbacks Tulip ignores
	c             *ibapi.EClient

	req sync.Mutex // one request at a time

	mu       sync.Mutex // everything below
	dead     bool
	offline  bool // IBKR's servers unreachable (error 1100)
	nextID   int64
	reqID    int64
	lastSend time.Time
	accounts []string
	done     chan error // ends the running request
	waiting  int64      // id whose errors and end belong to that request

	contract Contract
	orders   map[int64]*OrderState // by permId
	execs    map[string]*Execution
	// The account is one subscription per session, never cancelled: IBKR
	// allows two account summary requests per client and ignores the cancel
	// (seen 2026-12-09), so asking again each time fails from the third read.
	sumID    int64     // the summary subscription; 0 = not yet
	posOK    bool      // the positions subscription is up
	cash     float64   // last USD cash the summary pushed
	cashAt   time.Time // when it was pushed
	hasCash  bool
	pos      map[string]Position // by symbol, type and currency; pushed on change
	placedID int64
	placed   int64            // permId of the order just placed
	orderMsg map[int64]string // by order id: IBKR's last error or warning
}

// Dial connects to a paper Gateway. minOrderID is above every order id Tulip
// has used: the Gateway may restart its numbering. A live account is refused.
func Dial(ctx context.Context, host string, port int, minOrderID int64) (*Gateway, error) {
	ibapi.SetLogLevel(3) // the library's debug logs carry account data
	g := &Gateway{done: make(chan error, 1), orders: map[int64]*OrderState{}, execs: map[string]*Execution{}}
	g.c = ibapi.NewEClient(g)
	ready := g.arm(-1)
	if err := g.c.Connect(host, port, ClientID); err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	if err := g.wait(ctx, ready); err != nil { // nextValidId
		_ = g.c.Disconnect()
		return nil, err
	}
	// The first request after nextValidId can be dropped.
	time.Sleep(500 * time.Millisecond)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextID = max(g.nextID, minOrderID)
	if err := paperOnly(g.accounts); err != nil {
		_ = g.c.Disconnect()
		return nil, err
	}
	return g, nil
}

// paperOnly refuses a session unless every account it manages is an IBKR
// paper account (IDs start with "DU"). Every order, approved or
// auto-executed, goes through such a session, so a Gateway logged in to a
// live account can never trade (ADR 0005 amendment 2026-12-08, ADR 0006 A3).
func paperOnly(accounts []string) error {
	if len(accounts) == 0 {
		return errors.New("no account reported")
	}
	for _, a := range accounts {
		if !strings.HasPrefix(a, "DU") {
			return errors.New("not a paper account: refusing")
		}
	}
	return nil
}

// Close ends the session. Orders already sent stay at the broker.
func (g *Gateway) Close() error { return g.c.Disconnect() }

// Alive implements Conn.
func (g *Gateway) Alive() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.dead && g.c.IsConnected()
}

// arm prepares the next request's completion; waiting is its id.
func (g *Gateway) arm(waiting int64) chan error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.done, g.waiting = make(chan error, 1), waiting
	return g.done
}

func (g *Gateway) finish(id int64, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id != g.waiting {
		return
	}
	select {
	case g.done <- err:
	default:
	}
}

func (g *Gateway) wait(ctx context.Context, done chan error) error {
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		g.mu.Lock()
		g.dead = true
		g.mu.Unlock()
		return ctx.Err()
	}
}

// begin checks the session and paces the send. The caller holds g.req.
func (g *Gateway) begin() (int64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dead || !g.c.IsConnected() {
		return 0, errDead
	}
	time.Sleep(time.Until(g.lastSend.Add(sendGap)))
	g.lastSend = time.Now()
	g.reqID++
	return 1<<30 + g.reqID, nil // clear of order ids
}

func stock(symbol string) *ibapi.Contract {
	return &ibapi.Contract{Symbol: symbol, SecType: "STK", Exchange: "SMART", Currency: "USD"}
}

// Contract resolves a US stock or ETF.
func (g *Gateway) Contract(ctx context.Context, symbol string) (Contract, error) {
	g.req.Lock()
	defer g.req.Unlock()
	rid, err := g.begin()
	if err != nil {
		return Contract{}, err
	}
	g.mu.Lock()
	g.contract = Contract{}
	g.mu.Unlock()
	done := g.arm(rid)
	g.c.ReqContractDetails(rid, stock(symbol))
	if err := g.wait(ctx, done); err != nil {
		return Contract{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.contract.Symbol == "" {
		return Contract{}, errors.New("no such contract")
	}
	return g.contract, nil
}

// Place sends one DAY limit order and waits for the broker to show it.
func (g *Gateway) Place(ctx context.Context, o LimitOrder) (int64, int64, error) {
	g.req.Lock()
	defer g.req.Unlock()
	if _, err := g.begin(); err != nil {
		return 0, 0, notSent("%v", err)
	}
	g.mu.Lock()
	if g.offline {
		g.mu.Unlock()
		return 0, 0, notSent("IBKR is unreachable from the Gateway")
	}
	oid := g.nextID
	g.nextID++
	g.placedID, g.placed = oid, 0
	g.mu.Unlock()

	order := ibapi.NewOrder()
	order.Action, order.OrderType, order.TIF = strings.ToUpper(o.Side), "LMT", "DAY"
	order.TotalQuantity = ibapi.StringToDecimal(strconv.Itoa(o.Qty))
	order.LmtPrice, order.OrderRef, order.OutsideRTH = o.Limit, o.Ref, false
	done := g.arm(oid)
	g.c.PlaceOrder(oid, stock(o.Symbol), order)
	if err := g.wait(ctx, done); err != nil {
		return oid, 0, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return oid, g.placed, nil
}

// Orders returns open and completed orders.
func (g *Gateway) Orders(ctx context.Context) ([]OrderState, error) {
	g.req.Lock()
	defer g.req.Unlock()
	g.mu.Lock()
	g.orders = map[int64]*OrderState{}
	g.mu.Unlock()
	for _, send := range []func(){func() { g.c.ReqAllOpenOrders() }, func() { g.c.ReqCompletedOrders(false) }} {
		if _, err := g.begin(); err != nil {
			return nil, err
		}
		done := g.arm(-2)
		send()
		if err := g.wait(ctx, done); err != nil {
			return nil, err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]OrderState, 0, len(g.orders))
	for _, s := range g.orders {
		o := *s
		o.Reason = g.orderMsg[s.OrderID]
		out = append(out, o)
	}
	return out, nil
}

// Executions returns today's executions with the fees reported so far.
func (g *Gateway) Executions(ctx context.Context) ([]Execution, error) {
	g.req.Lock()
	defer g.req.Unlock()
	rid, err := g.begin()
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	g.execs = map[string]*Execution{}
	g.mu.Unlock()
	done := g.arm(rid)
	g.c.ReqExecutions(rid, ibapi.NewExecutionFilter())
	if err := g.wait(ctx, done); err != nil {
		return nil, err
	}
	time.Sleep(time.Second) // commission reports trail the end marker
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]Execution, 0, len(g.execs))
	for _, e := range g.execs {
		out = append(out, *e)
	}
	return out, nil
}

// Account reads USD cash and positions. No USD cash figure is an error.
func (g *Gateway) Account(ctx context.Context) (Account, error) {
	return retryBusy(ctx, 4, 2*time.Second, func() (Account, error) { return g.account1(ctx) })
}

func (g *Gateway) account1(ctx context.Context) (Account, error) {
	g.req.Lock()
	defer g.req.Unlock()
	if err := g.subscribe(ctx); err != nil {
		return Account{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dead {
		return Account{}, errDead
	}
	return g.snapshot()
}

// subscribe opens the session's account subscriptions once. The caller holds g.req.
func (g *Gateway) subscribe(ctx context.Context) error {
	g.mu.Lock()
	sum, pos := g.sumID != 0, g.posOK
	g.mu.Unlock()
	if !sum {
		rid, err := g.begin()
		if err != nil {
			return err
		}
		g.mu.Lock()
		g.sumID, g.hasCash = rid, false
		g.mu.Unlock()
		done := g.arm(rid)
		g.c.ReqAccountSummary(rid, "All", "$LEDGER:USD")
		if err := g.wait(ctx, done); err != nil {
			g.mu.Lock()
			g.sumID = 0
			g.mu.Unlock()
			return err
		}
	}
	if !pos {
		if _, err := g.begin(); err != nil {
			return err
		}
		g.mu.Lock()
		g.pos = map[string]Position{}
		g.mu.Unlock()
		done := g.arm(-3)
		g.c.ReqPositions()
		if err := g.wait(ctx, done); err != nil {
			return err
		}
		g.mu.Lock()
		g.posOK = true
		g.mu.Unlock()
	}
	return nil
}

// snapshot is the account as the subscriptions last reported it. The summary
// refreshes only every few minutes, so USD buys filled since its last push
// are taken off the cash here: a fill can never make room for a second buy.
// Sells' proceeds wait for the next push. The caller holds g.mu.
func (g *Gateway) snapshot() (Account, error) {
	if !g.hasCash {
		return Account{}, errors.New("no USD cash balance reported")
	}
	a := Account{USDCash: g.cash}
	for _, x := range g.execs {
		if x.Side == "BOT" && x.Currency == "USD" && x.At.After(g.cashAt) {
			a.USDCash -= x.Shares * x.Price
			if x.FeeCurrency == "USD" {
				a.USDCash -= x.Fee
			}
		}
	}
	keys := make([]string, 0, len(g.pos))
	for k := range g.pos {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a.Positions = append(a.Positions, g.pos[k])
	}
	return a, nil
}

// ---- callbacks ----

// NextValidID implements ibapi.EWrapper.
func (g *Gateway) NextValidID(id int64) {
	g.mu.Lock()
	g.nextID = max(g.nextID, id)
	g.mu.Unlock()
	g.finish(-1, nil)
}

// ManagedAccounts implements ibapi.EWrapper.
func (g *Gateway) ManagedAccounts(a []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.accounts = nil
	for _, s := range a {
		if s != "" {
			g.accounts = append(g.accounts, s)
		}
	}
}

// ConnectionClosed implements ibapi.EWrapper.
func (g *Gateway) ConnectionClosed() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dead = true
}

// Error implements ibapi.EWrapper.
func (g *Gateway) Error(id, _ int64, code int64, msg, _ string) {
	switch code {
	case 1100:
		g.setOffline(true)
		return
	case 1101, 1102:
		g.setOffline(false)
		return
	}
	if code == 399 || code >= 2100 && code < 2200 || code >= 10000 {
		return // notices
	}
	if id > 0 && id < 1<<30 { // an order id, not a request id
		g.mu.Lock()
		if g.orderMsg == nil {
			g.orderMsg = map[int64]string{}
		}
		g.orderMsg[id] = fmt.Sprintf("ib %d: %s", code, msg)
		g.mu.Unlock()
	}
	err := fmt.Errorf("ib %d: %s", code, msg)
	if code == 322 {
		err = fmt.Errorf("%w: ib %d: %s", errBusy, code, msg)
	}
	switch code {
	case 103, 110, 200, 201, 203: // refused: certainly not working
		err = notSent("ib %d: %s", code, msg)
	}
	g.finish(id, err)
}

func (g *Gateway) setOffline(v bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.offline = v
}

// ContractDetails implements ibapi.EWrapper.
func (g *Gateway) ContractDetails(rid int64, d *ibapi.ContractDetails) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if rid == g.waiting {
		g.contract = Contract{Symbol: d.Contract.Symbol, Currency: d.Contract.Currency, PrimaryExchange: d.Contract.PrimaryExchange}
	}
}

// ContractDetailsEnd implements ibapi.EWrapper.
func (g *Gateway) ContractDetailsEnd(rid int64) { g.finish(rid, nil) }

func (g *Gateway) order(permID int64) *OrderState {
	s := g.orders[permID]
	if s == nil {
		s = &OrderState{PermID: permID}
		g.orders[permID] = s
	}
	return s
}

// OpenOrder implements ibapi.EWrapper.
func (g *Gateway) OpenOrder(oid int64, _ *ibapi.Contract, o *ibapi.Order, st *ibapi.OrderState) {
	g.mu.Lock()
	s := g.order(o.PermID)
	s.OrderID, s.Ref, s.Status = oid, o.OrderRef, st.Status
	s.OpenBuy = 0
	if o.Action == "BUY" && st.Status != "Filled" && st.Status != "Cancelled" && st.Status != "ApiCancelled" {
		s.OpenBuy = number(o.TotalQuantity) * o.LmtPrice // ignores partial fills: errs high
	}
	mine := oid == g.placedID
	if mine {
		g.placed = o.PermID
	}
	g.mu.Unlock()
	if mine {
		g.finish(oid, nil)
	}
}

// OrderStatus implements ibapi.EWrapper.
func (g *Gateway) OrderStatus(oid int64, status string, filled, _ ibapi.Decimal, _ float64, permID, _ int64, _ float64, _ int64, _ string, _ float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.order(permID)
	s.OrderID, s.Status, s.Filled = oid, status, number(filled)
}

// OpenOrderEnd implements ibapi.EWrapper.
func (g *Gateway) OpenOrderEnd() { g.finish(-2, nil) }

// CompletedOrder implements ibapi.EWrapper.
func (g *Gateway) CompletedOrder(_ *ibapi.Contract, o *ibapi.Order, st *ibapi.OrderState) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.order(o.PermID)
	s.Ref, s.Status, s.Filled = o.OrderRef, st.Status, number(o.FilledQuantity)
}

// CompletedOrdersEnd implements ibapi.EWrapper.
func (g *Gateway) CompletedOrdersEnd() { g.finish(-2, nil) }

// ExecDetails implements ibapi.EWrapper.
func (g *Gateway) ExecDetails(_ int64, c *ibapi.Contract, e *ibapi.Execution) {
	g.mu.Lock()
	defer g.mu.Unlock()
	x := g.execs[e.ExecID]
	if x == nil {
		x = &Execution{ID: e.ExecID}
		g.execs[e.ExecID] = x
	}
	x.OrderID, x.PermID, x.Ref, x.Side = e.OrderID, e.PermID, e.OrderRef, e.Side
	x.Symbol, x.SecType, x.Currency = c.Symbol, c.SecType, c.Currency
	x.Shares, x.Price, x.At = number(e.Shares), e.Price, execTime(e.Time)
}

// ExecDetailsEnd implements ibapi.EWrapper.
func (g *Gateway) ExecDetailsEnd(rid int64) { g.finish(rid, nil) }

// CommissionAndFeesReport implements ibapi.EWrapper.
func (g *Gateway) CommissionAndFeesReport(r ibapi.CommissionAndFeesReport) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if x := g.execs[r.ExecID]; x != nil {
		x.Fee, x.FeeCurrency = r.CommissionAndFees, r.Currency
	}
}

// AccountSummary implements ibapi.EWrapper.
func (g *Gateway) AccountSummary(rid int64, _, tag, value, currency string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if rid == 0 || rid != g.sumID || tag != "$LEDGER-CashBalance" || currency != "USD" {
		return
	}
	if v, err := strconv.ParseFloat(value, 64); err == nil {
		g.cash, g.cashAt, g.hasCash = v, time.Now(), true
	}
}

// AccountSummaryEnd implements ibapi.EWrapper.
func (g *Gateway) AccountSummaryEnd(rid int64) { g.finish(rid, nil) }

// Position implements ibapi.EWrapper.
func (g *Gateway) Position(_ string, c *ibapi.Contract, qty ibapi.Decimal, _ float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pos == nil {
		g.pos = map[string]Position{}
	}
	k := c.Symbol + "|" + c.SecType + "|" + c.Currency
	if q := number(qty); q != 0 {
		g.pos[k] = Position{Symbol: c.Symbol, SecType: c.SecType, Currency: c.Currency, Qty: q}
	} else {
		delete(g.pos, k)
	}
}

// PositionEnd implements ibapi.EWrapper.
func (g *Gateway) PositionEnd() { g.finish(-3, nil) }

// number reads a library decimal; unset or unreadable is 0.
func number(d ibapi.Decimal) float64 {
	v, err := strconv.ParseFloat(ibapi.DecimalToString(d), 64)
	if err != nil {
		return 0
	}
	return v
}

// execTime parses the Gateway's execution time; zero if it cannot.
func execTime(s string) time.Time {
	if t, err := time.ParseInLocation("20060102-15:04:05", s, time.UTC); err == nil {
		return t
	}
	f := strings.Fields(s)
	if len(f) == 3 {
		if loc, err := time.LoadLocation(f[2]); err == nil {
			if t, err := time.ParseInLocation("20060102 15:04:05", f[0]+" "+f[1], loc); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

var _ Conn = (*Gateway)(nil)
