package loop

import (
	"context"
	"testing"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/broker"
	"github.com/Blacklotus89898/Tulip/internal/calendar"
	"github.com/Blacklotus89898/Tulip/internal/portfolio"
)

type workingBroker struct{ orders []broker.Order }

func (w *workingBroker) Submit(_ context.Context, o broker.Order) (broker.Ack, error) {
	w.orders = append(w.orders, o)
	return broker.Ack{OrderID: "1"}, nil
}

// A sell that is only submitted has freed no cash: the buys must wait.
func TestSubmittedSellHoldsTheBuysBack(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 2, 11, 0, 0, 0, calendar.Toronto)
	l, d := harness(t, &now)
	d.AutoPaper = true
	q, _ := l.MD.Quote(ctx, "XEF.TO")
	f, err := d.Paper.Fill(portfolio.Strategy, "buy", "XEF.TO", 100, q, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.J.Append(ctx, portfolio.KindFill, "", f); err != nil {
		t.Fatal(err)
	}
	w := &workingBroker{}
	d.Broker = w

	if _, err := l.Cycle(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if len(w.orders) != 1 || w.orders[0].Side != "sell" {
		t.Fatalf("want only the sell submitted, got %+v", w.orders)
	}
	// Still working next cycle: no resend, and the buys keep waiting.
	if _, err := l.Cycle(ctx, "test2"); err != nil {
		t.Fatal(err)
	}
	if len(w.orders) != 1 {
		t.Fatalf("a working sell must hold the next cycle too, got %+v", w.orders)
	}
}
