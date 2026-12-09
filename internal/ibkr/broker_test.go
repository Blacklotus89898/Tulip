package ibkr

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/broker"
	"github.com/Blacklotus89898/Tulip/internal/desk"
	"github.com/Blacklotus89898/Tulip/internal/journal"
	"github.com/Blacklotus89898/Tulip/internal/marketdata"
	"github.com/Blacklotus89898/Tulip/internal/portfolio"
)

type fake struct {
	contract Contract
	orders   []OrderState
	execs    []Execution
	placed   []LimitOrder
	lookErr  error
	placeErr error
	dead     bool
	account  *Account // nil = plenty of cash, 100 IVV
	reads    int      // Account calls
}

func (f *fake) Alive() bool  { return !f.dead }
func (f *fake) Close() error { return nil }

func over(f *fake) *Broker {
	return &Broker{Dial: func(context.Context) (Conn, error) { return f, nil }}
}

func (f *fake) Contract(context.Context, string) (Contract, error) { return f.contract, nil }
func (f *fake) Place(_ context.Context, o LimitOrder) (int64, int64, error) {
	f.placed = append(f.placed, o)
	return 7, 9001, f.placeErr
}
func (f *fake) Orders(context.Context) ([]OrderState, error)    { return f.orders, f.lookErr }
func (f *fake) Executions(context.Context) ([]Execution, error) { return f.execs, f.lookErr }
func (f *fake) Account(context.Context) (Account, error) {
	f.reads++
	if f.account != nil {
		return *f.account, nil
	}
	return Account{USDCash: 1e6, Positions: []Position{{Symbol: "IVV", SecType: "STK", Currency: "USD", Qty: 100}}}, nil
}

var ivv = Contract{Symbol: "IVV", Currency: "USD", PrimaryExchange: "ARCA"}

var order = broker.Order{SuggestionID: "sug_1", Symbol: "IVV", Side: "buy", Qty: 2, Limit: 740}

func TestSubmitSendsOnce(t *testing.T) {
	f := &fake{contract: ivv}
	b := over(f)
	a, err := b.Submit(context.Background(), order)
	if err != nil || a.OrderID != "7" || a.PermID != "9001" || len(f.placed) != 1 || f.placed[0].Ref != "sug_1" {
		t.Fatalf("ack=%+v err=%v placed=%+v", a, err, f.placed)
	}
	f.orders = []OrderState{{OrderID: 7, PermID: 9001, Ref: "sug_1"}}
	if a, err = b.Submit(context.Background(), order); err != nil || a.PermID != "9001" || len(f.placed) != 1 {
		t.Fatalf("an order already at the broker must not be resent: %+v %v", a, err)
	}
	f.orders, f.execs = nil, []Execution{{OrderID: 7, PermID: 9001, Ref: "sug_1"}}
	if _, err = b.Submit(context.Background(), order); err != nil || len(f.placed) != 1 {
		t.Fatalf("a filled order must not be resent: %v", err)
	}
}

func TestSubmitRefusals(t *testing.T) {
	noLimit := order
	noLimit.Limit = 0
	for name, c := range map[string]struct {
		f *fake
		o broker.Order
	}{
		"canadian symbol":  {&fake{contract: Contract{Symbol: "XIU", Currency: "CAD", PrimaryExchange: "TSE"}}, broker.Order{SuggestionID: "s", Symbol: "XIU.TO", Side: "buy", Qty: 1, Limit: 40}},
		"canadian listing": {&fake{contract: Contract{Symbol: "IVV", Currency: "CAD", PrimaryExchange: "TSE"}}, order},
		"usd on the TSX":   {&fake{contract: Contract{Symbol: "IVV", Currency: "USD", PrimaryExchange: "TSE"}}, order},
		"no market orders": {&fake{contract: ivv}, noLimit},
		"cannot check":     {&fake{contract: ivv, lookErr: errors.New("timeout")}, order},
	} {
		_, err := over(c.f).Submit(context.Background(), c.o)
		if !errors.Is(err, broker.ErrNotSent) || len(c.f.placed) != 0 {
			t.Errorf("%s: err=%v placed=%d", name, err, len(c.f.placed))
		}
	}
}

// working journals one sent order, as the desk's submit does.
func working(t *testing.T) *desk.Desk {
	t.Helper()
	ctx := context.Background()
	j, err := journal.Open(ctx, filepath.Join(t.TempDir(), "j.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	d := &desk.Desk{J: j}
	if err := d.EnsureFunded(ctx); err != nil {
		t.Fatal(err)
	}
	for kind, p := range map[string]map[string]any{
		desk.KindOrderSubmitting: {"id": "sug_1", "symbol": "IVV", "side": "buy", "qty": 2, "limit": 740},
	} {
		if _, err := j.Append(ctx, kind, "", p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := j.Append(ctx, desk.KindOrderSubmitted, "", map[string]string{"id": "sug_1", "perm_id": "9001"}); err != nil {
		t.Fatal(err)
	}
	return d
}

func load(t *testing.T, d *desk.Desk) *desk.State {
	t.Helper()
	st, err := d.LoadState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestSyncBooksFillsWithTheirFee(t *testing.T) {
	d := working(t)
	at := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	e := Execution{ID: "a.01.01", PermID: 9001, Ref: "sug_1", Symbol: "IVV", SecType: "STK", Currency: "USD", Side: "BOT", Shares: 2, Price: 739, At: at}
	fx := Execution{ID: "fx.01.01", Ref: "sug_1", Symbol: "USD", SecType: "CASH", Currency: "CAD", Side: "BOT", Shares: 10000, Price: 1.43, At: at, Fee: 2.85, FeeCurrency: "CAD"}
	f := &fake{execs: []Execution{e, fx}, orders: []OrderState{{Ref: "sug_1", PermID: 9001, Status: "Filled", Filled: 2}}}
	b := over(f)
	b.Now = func() time.Time { return at.Add(time.Minute) }

	r, err := b.Sync(context.Background(), d)
	if err != nil || r.Booked != 1 || len(load(t, d).Working) != 1 {
		t.Fatalf("without a commission report the fill waits: %+v %v", r, err)
	}
	f.execs[0].Fee, f.execs[0].FeeCurrency = 1, "USD"
	r, err = b.Sync(context.Background(), d)
	st := load(t, d)
	book := st.Books[portfolio.Strategy]
	if err != nil || r.Booked != 1 || len(st.Working) != 0 || book.Held("IVV") != 2 || book.Cash != 10000-2*739-1 {
		t.Fatalf("r=%+v err=%v cash=%v held=%d", r, err, book.Cash, book.Held("IVV"))
	}
}

func TestSyncClosesCancelledAndKeepsUnfound(t *testing.T) {
	d := working(t)
	f := &fake{}
	b := over(f)
	r, err := b.Sync(context.Background(), d)
	if err != nil || len(r.Unfound) != 1 || len(load(t, d).Working) != 1 {
		t.Fatalf("an order the broker does not show stays working: %+v %v", r, err)
	}
	// Cancelled after a fill whose execution has not arrived: wait for it.
	f.orders = []OrderState{{PermID: 9001, Status: "Cancelled", Filled: 1}}
	if r, err = b.Sync(context.Background(), d); err != nil || r.Cancelled != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	f.orders[0].Filled = 0
	if r, err = b.Sync(context.Background(), d); err != nil || r.Cancelled != 1 || len(load(t, d).Working) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

// The shape the spike saw: currencies appear among the positions.
func TestHoldingsIgnoreCurrencies(t *testing.T) {
	a := Account{Positions: []Position{
		{Symbol: "USD", SecType: "CASH", Currency: "CAD", Qty: 10000},
		{Symbol: "USD", SecType: "CASH", Currency: "CAD", Qty: 0},
		{Symbol: "IVV", SecType: "STK", Currency: "USD", Qty: 1},
		{Symbol: "AAPL", SecType: "STK", Currency: "USD", Qty: 3},
	}}
	if h := a.Holdings([]string{"IVV", "EFA", "IEF", "USD"}); len(h) != 1 || h["IVV"] != 1 {
		t.Fatalf("%v", h)
	}
}

func TestRedialsADeadSession(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	old, fresh := &fake{contract: ivv}, &fake{contract: ivv}
	next, dialErr := old, error(nil)
	b := &Broker{Now: func() time.Time { return now }, Dial: func(context.Context) (Conn, error) { return next, dialErr }}
	ctx := context.Background()
	if _, err := b.Submit(ctx, order); err != nil {
		t.Fatal(err)
	}
	old.dead, dialErr = true, errors.New("gateway restarting")
	now = now.Add(time.Minute)
	if _, err := b.Submit(ctx, order); !errors.Is(err, broker.ErrNotSent) {
		t.Fatalf("a failed dial sends nothing: %v", err)
	}
	next, dialErr = fresh, nil
	if _, err := b.Submit(ctx, order); !errors.Is(err, broker.ErrNotSent) {
		t.Fatalf("no dial inside the gap: %v", err)
	}
	now = now.Add(time.Minute)
	if _, err := b.Submit(ctx, order); err != nil || len(fresh.placed) != 1 || len(old.placed) != 1 {
		t.Fatalf("err=%v fresh=%d old=%d", err, len(fresh.placed), len(old.placed))
	}
}

func TestPlaceTimeoutStaysUnknown(t *testing.T) {
	_, err := over(&fake{contract: ivv, placeErr: context.DeadlineExceeded}).Submit(context.Background(), order)
	if err == nil || errors.Is(err, broker.ErrNotSent) {
		t.Fatalf("a timeout must not read as not sent: %v", err)
	}
}

func TestSoldMapsToSell(t *testing.T) {
	if e := toDesk(Execution{Symbol: "IVV", SecType: "STK", Currency: "USD", Side: "SLD"}); e.Side != "sell" || e.Symbol != "IVV" {
		t.Fatalf("%+v", e)
	}
}

// A margin account would borrow or go short; Tulip must not.
func TestSubmitNeverBorrowsOrShorts(t *testing.T) {
	sell := order
	sell.Side = "sell"
	for name, c := range map[string]struct {
		f *fake
		o broker.Order
	}{
		"not enough cash":     {&fake{contract: ivv, account: &Account{USDCash: 1479}}, order},
		"cash already spoken": {&fake{contract: ivv, account: &Account{USDCash: 2000}, orders: []OrderState{{Ref: "other", OpenBuy: 600}}}, order},
		"sell not held":       {&fake{contract: ivv, account: &Account{USDCash: 1e6, Positions: []Position{{Symbol: "IVV", SecType: "STK", Currency: "USD", Qty: 1}}}}, sell},
	} {
		_, err := over(c.f).Submit(context.Background(), c.o)
		if !errors.Is(err, broker.ErrNotSent) || len(c.f.placed) != 0 {
			t.Errorf("%s: err=%v placed=%d", name, err, len(c.f.placed))
		}
	}
}

func TestConnectedNeverWaitsForADial(t *testing.T) {
	dialing, release := make(chan struct{}), make(chan struct{})
	var bounded bool
	b := &Broker{Dial: func(ctx context.Context) (Conn, error) {
		_, bounded = ctx.Deadline()
		close(dialing)
		<-release
		return &fake{}, nil
	}}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = b.session(context.Background()) }()
	<-dialing
	if b.Connected() {
		t.Error("not connected while dialing")
	}
	close(release)
	<-done
	if !b.Connected() || !bounded {
		t.Errorf("connected=%v bounded=%v", b.Connected(), bounded)
	}
}

type flatMD struct{}

func (flatMD) Quote(_ context.Context, s string) (marketdata.Quote, error) {
	return marketdata.Quote{Symbol: s, Price: 10}, nil
}
func (flatMD) Daily(context.Context, string) ([]marketdata.Candle, error) { return nil, nil }

// One cycle's reads share an answer; an order or a later time reads again.
func TestSnapshotSharesOneReadUntilTheAccountMayChange(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 15, 5, 0, 0, time.UTC)
	f := &fake{contract: ivv}
	b := over(f)
	b.Now = func() time.Time { return now }
	s := &Source{B: b, Symbols: []string{"IVV"}, MD: flatMD{}}
	for i := 0; i < 3; i++ {
		snap, err := s.Snapshot(ctx)
		if err != nil || snap.Held["IVV"] != 100 {
			t.Fatalf("snapshot %+v %v", snap, err)
		}
		snap.Held["IVV"] = 0 // a caller's change must not reach the cache
	}
	if f.reads != 1 {
		t.Fatalf("reads = %d, want 1", f.reads)
	}
	if _, err := b.Submit(ctx, order); err != nil {
		t.Fatal(err)
	}
	reads := f.reads
	if _, err := s.Snapshot(ctx); err != nil || f.reads != reads+1 {
		t.Fatalf("after an order: reads %d -> %d, %v", reads, f.reads, err)
	}
	now = now.Add(snapshotTTL)
	if _, err := s.Snapshot(ctx); err != nil || f.reads != reads+2 {
		t.Fatalf("after the TTL: reads = %d", f.reads)
	}
}
