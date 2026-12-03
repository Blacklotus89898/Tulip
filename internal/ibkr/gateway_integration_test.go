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
	g, err := Dial(ctx, "127.0.0.1", 4002, 8, 0)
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
	if _, err := g.Executions(ctx); err != nil {
		t.Fatal("executions:", err)
	}
	if _, err := g.Account(ctx); err != nil {
		t.Fatal("account:", err)
	}
}
