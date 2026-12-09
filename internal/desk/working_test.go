package desk

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/portfolio"
)

func state(t *testing.T, h *harness) *State {
	t.Helper()
	st, err := h.d.LoadState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func reconcile(t *testing.T, h *harness, want int, execs ...Execution) {
	t.Helper()
	if n, err := h.d.ReconcileOrders(context.Background(), execs); err != nil || n != want {
		t.Fatalf("ReconcileOrders = %d, %v; want %d", n, err, want)
	}
}

func TestWorkingOrderReservesCashAndBlocksItsSymbol(t *testing.T) {
	h := newHarness(t)
	s, _, err := approve(t, h, &fakeAsync{})
	if err != nil {
		t.Fatal(err)
	}
	st := state(t, h)
	if len(st.Working) != 1 || st.Working[0].ID != s.ID || st.Working[0].OrderID != "42" || st.Working[0].Limit != 50.5 {
		t.Fatalf("working = %+v", st.Working)
	}
	if st.Reserved() != 5*50.5 {
		t.Fatalf("reserved = %v", st.Reserved())
	}
	again, v, err := h.d.Propose(context.Background(), "c2", ProposeRequest{Rationale: testWhy, Symbol: "XIU.TO", Side: "buy", Qty: 1, Source: "claude-code"})
	if err != nil || again != nil || v.Allowed {
		t.Fatalf("a second order on a working symbol: %+v %+v %v", again, v, err)
	}
}

func TestExecutionsMatchByOrderRefOnceUntilFilled(t *testing.T) {
	h := newHarness(t)
	f := &fakeAsync{}
	s, _, err := approve(t, h, f)
	if err != nil {
		t.Fatal(err)
	}
	part := Execution{ID: "a.01.01", OrderRef: s.ID, Symbol: "XIU.TO", Side: "buy", Qty: 2, Price: 50.1, Fee: 1, At: *h.now}
	reconcile(t, h, 1, part, part)
	if st := state(t, h); len(st.Working) != 1 || st.Working[0].Filled != 2 || st.Reserved() != 3*50.5 {
		t.Fatalf("after a partial fill: %+v", st.Working)
	}
	// No order reference: the permanent id still identifies it.
	rest := Execution{ID: "b.01.01", PermID: "9001", Symbol: "XIU.TO", Side: "buy", Qty: 3, Price: 50.2, At: *h.now}
	reconcile(t, h, 1, part, rest)
	st := state(t, h)
	if len(st.Working) != 0 || st.Books[portfolio.Strategy].Held("XIU.TO") != 5 {
		t.Fatalf("after the full fill: %+v", st)
	}
	reconcile(t, h, 0, part, rest)
}

// Order ids restart with the Gateway, so one alone identifies nothing.
func TestOrderIDAloneNeverMatches(t *testing.T) {
	h := newHarness(t)
	if _, _, err := approve(t, h, &fakeAsync{}); err != nil {
		t.Fatal(err)
	}
	reconcile(t, h, 1, Execution{ID: "x.01.01", OrderID: "42", Symbol: "XIU.TO", Side: "buy", Qty: 5, Price: 50})
	if len(kinds(t, h, portfolio.KindFill)) != 0 || len(kinds(t, h, KindManualTrade)) != 1 {
		t.Fatal("must not be booked")
	}
}

// The spike's currency conversion, and any hand-placed trade, stay out of the book.
func TestForeignExecutionIsAManualTrade(t *testing.T) {
	h := newHarness(t)
	e := Execution{ID: "fx.01.01", OrderRef: "tulip-spike-fx", Symbol: "USD", Side: "buy", Qty: 10000, Price: 1.43}
	reconcile(t, h, 1, e)
	reconcile(t, h, 0, e)
	if len(kinds(t, h, KindManualTrade)) != 1 || len(kinds(t, h, portfolio.KindFill)) != 0 {
		t.Fatal("want one manual trade and no fill")
	}
}

func TestCorrectionIsJournaledNotBookedTwice(t *testing.T) {
	h := newHarness(t)
	s, _, err := approve(t, h, &fakeAsync{})
	if err != nil {
		t.Fatal(err)
	}
	e := Execution{ID: "a.01.01", OrderRef: s.ID, Symbol: "XIU.TO", Side: "buy", Qty: 5, Price: 50.1}
	reconcile(t, h, 1, e)
	e.ID, e.Price = "a.01.02", 50.2
	reconcile(t, h, 1, e)
	reconcile(t, h, 0, e)
	if len(kinds(t, h, portfolio.KindFill)) != 1 || len(kinds(t, h, KindExecutionCorrection)) != 1 {
		t.Fatal("a correction must not add a second fill")
	}
}

func TestCloseOrderReleasesAndALateFillIsStillBooked(t *testing.T) {
	h := newHarness(t)
	s, _, err := approve(t, h, &fakeAsync{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := h.d.CloseOrder(ctx, s.ID, portfolio.KindFill, ""); err == nil {
		t.Fatal("only closing kinds are allowed")
	}
	if err := h.d.CloseOrder(ctx, s.ID, KindOrderExpired, "session closed"); err != nil {
		t.Fatal(err)
	}
	if st := state(t, h); len(st.Working) != 0 || st.Reserved() != 0 {
		t.Fatalf("still working: %+v", st.Working)
	}
	reconcile(t, h, 1, Execution{ID: "late.01.01", OrderRef: s.ID, Symbol: "XIU.TO", Side: "buy", Qty: 1, Price: 50})
	if state(t, h).Books[portfolio.Strategy].Held("XIU.TO") != 1 {
		t.Fatal("a late fill happened and must be booked")
	}
}

func TestRealBuyMustFitTheCashAtItsLimit(t *testing.T) {
	h := newHarness(t)
	h.d.Cfg.InitialCash = 10000
	f := &fakeAsync{}
	h.d.Broker = f
	s := h.proposeBuy(t, 5) // 250 at the quote, 252.50 at the limit (1% through)
	if _, err := h.d.J.Append(context.Background(), portfolio.KindFill, "", portfolio.Fill{
		Book: portfolio.Strategy, Symbol: "ZAG.TO", Side: "buy", Qty: 1, Price: 9748}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.d.Approve(context.Background(), s.ID, s.Hash, pass, who); err == nil || len(f.orders) != 0 {
		t.Fatalf("err=%v orders=%d", err, len(f.orders))
	}
}

// ADR 0005 amendment 2026-12-08: broker-paper auto-executes the rules' own
// suggestions by sending one order to the broker; other sources still wait.
func TestBrokerPaperAutoExecutesRulesOnly(t *testing.T) {
	h := newHarness(t)
	f := &fakeAsync{}
	s := h.proposeBuy(t, 5)
	h.d.Broker, h.d.AutoPaper, h.d.Mode = f, true, ModeBrokerPaper
	h.d.Account = &fakeAccount{snap: &Snapshot{Cash: 1e6, Held: map[string]int{}}}
	if _, err := h.d.AutoExecute(context.Background(), s.ID); err != nil || len(f.orders) != 1 {
		t.Fatalf("err=%v orders=%d", err, len(f.orders))
	}
	if o := f.orders[0]; o.Symbol != "XIU.TO" || o.Side != "buy" || o.Qty != 5 || o.SuggestionID != s.ID {
		t.Fatalf("order %+v", o)
	}
	if len(kinds(t, h, KindAutoExecuted)) != 1 {
		t.Fatal("must journal order.auto_executed")
	}
	if _, err := h.d.AutoExecute(context.Background(), s.ID); err == nil || len(f.orders) != 1 {
		t.Fatalf("a second auto-execute must not send again: err=%v orders=%d", err, len(f.orders))
	}
	h.md.set("VFV.TO", 100, monday.Add(-15*time.Minute))
	other, _, err := h.d.Propose(context.Background(), "c2", ProposeRequest{Rationale: testWhy, Symbol: "VFV.TO", Side: "buy", Qty: 1, Source: "claude-code"})
	if err != nil || other == nil {
		t.Fatalf("propose: %v", err)
	}
	if _, err := h.d.AutoExecute(context.Background(), other.ID); !errors.Is(err, ErrAutoExecute) || len(f.orders) != 1 {
		t.Fatalf("an MCP proposal must never auto-execute: err=%v orders=%d", err, len(f.orders))
	}
	h.d.Mode, h.d.Account = ModePaper, nil
	if h.d.Validate() == nil {
		t.Fatal("paper mode must refuse a real broker")
	}
}

func TestBrokerPaperSizesFromTheAccountAndStopsOnMismatch(t *testing.T) {
	h := newHarness(t)
	acct := &fakeAccount{snap: &Snapshot{Cash: 200, Held: map[string]int{}}}
	h.d.Mode, h.d.Broker, h.d.Account = ModeBrokerPaper, &fakeAsync{}, acct
	b, _, err := h.d.SizingBook(context.Background(), "c")
	if err != nil || b.Cash != 200 {
		t.Fatalf("cash is the smaller of book and account: %+v %v", b, err)
	}
	acct.snap.Held = map[string]int{"XIU.TO": 2}
	if _, _, err := h.d.SizingBook(context.Background(), "c"); err == nil || len(kinds(t, h, KindMismatch)) != 1 {
		t.Fatalf("holdings the journal does not know: %v", err)
	}
}

// IBKR cancels a limit ~3% through the market: a real order goes at most 1%
// through the current quote, and never past the band Thorn approved.
func TestOrderLimitStaysCloseToTheMarket(t *testing.T) {
	for _, c := range []struct {
		side             string
		quote, ref, band float64
		want             float64
	}{
		{"buy", 91.15, 91.175, 0.03, 92.06},  // the 2026-12-09 IEF order: 1% over the quote, not 3%
		{"sell", 91.15, 91.175, 0.03, 90.24}, // 1% under
		{"buy", 92.5, 91.0, 0.02, 92.82},     // capped by Thorn's band around the reference
		{"sell", 89.5, 91.0, 0.02, 89.18},
		{"buy", 50, 50, 0.005, 50.25}, // a band tighter than 1% wins
	} {
		if got := orderLimit(c.side, c.quote, c.ref, c.band); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s quote %.2f ref %.2f band %.3f: limit %.2f, want %.2f", c.side, c.quote, c.ref, c.band, got, c.want)
		}
	}
}
