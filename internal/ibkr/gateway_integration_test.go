//go:build ibkr

package ibkr

import (
	"context"
	"testing"
	"time"
)

// Read-only checks against a paper Gateway on 127.0.0.1:4002. Places nothing.
//
//	go test -tags ibkr -run Integration ./internal/ibkr
func TestIntegrationReadOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	g, err := Dial(ctx, "127.0.0.1", 4002, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	c, err := g.Contract(ctx, "IVV")
	if err != nil || c.Currency != "USD" || !usExchanges[c.PrimaryExchange] {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := g.Orders(ctx); err != nil {
		t.Fatal("orders:", err)
	}
	execs, err := g.Executions(ctx)
	if err != nil {
		t.Fatal("executions:", err)
	}
	t.Logf("%d executions today", len(execs)) // 0 proves nothing about parsing
	for _, e := range execs {
		if e.At.IsZero() || e.FeeCurrency == "" {
			t.Errorf("execution without a parsed time or a fee")
		}
	}
	a, err := g.Account(ctx)
	if err != nil {
		t.Fatal("account:", err)
	}
	h := a.Holdings([]string{"IVV", "EFA", "IEF", "USD"})
	// As the spike left the account: USD cash, some IVV, currency "positions".
	if a.USDCash <= 0 || h["IVV"] < 1 || h["USD"] != 0 {
		t.Errorf("unexpected account shape: cash>0=%v positions=%d holdings=%d", a.USDCash > 0, len(a.Positions), len(h))
	}
}
