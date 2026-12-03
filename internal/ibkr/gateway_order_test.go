//go:build ibkr

package ibkr

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/broker"
	"github.com/Blacklotus89898/Tulip/internal/desk"
	"github.com/Blacklotus89898/Tulip/internal/journal"
	"github.com/Blacklotus89898/Tulip/internal/marketdata"
	"github.com/Blacklotus89898/Tulip/internal/portfolio"
)

// BUYS 1 IVV on the paper account and syncs the fill into a temporary journal.
// Runs only when asked:
//
//	IBKR_PAPER_ORDER=1 go test -tags ibkr -run PaperOrder -v ./internal/ibkr
func TestIntegrationPaperOrder(t *testing.T) {
	if os.Getenv("IBKR_PAPER_ORDER") != "1" {
		t.Skip("set IBKR_PAPER_ORDER=1 to place a paper order")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	b := &Broker{Dial: func(ctx context.Context) (Conn, error) { return Dial(ctx, "127.0.0.1", 4002, 0) }}
	conn, err := b.session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	a, err := conn.Account(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := a.Holdings([]string{"IVV"})["IVV"]; n >= 5 {
		t.Fatalf("already holding %d IVV", n)
	}
	q, err := (&marketdata.Yahoo{}).Quote(ctx, "IVV")
	if err != nil || time.Since(q.Time) > 30*time.Minute {
		t.Fatalf("no fresh price: %v", err)
	}
	limit := math.Floor(q.Price*100.2) / 100

	j, err := journal.Open(ctx, filepath.Join(t.TempDir(), "j.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	d := &desk.Desk{J: j}
	if err := d.EnsureFunded(ctx); err != nil {
		t.Fatal(err)
	}
	ref := "tulip-test-" + time.Now().UTC().Format("20060102T150405")
	append := func(kind string, p any) {
		if _, err := j.Append(ctx, kind, "", p); err != nil {
			t.Fatal(err)
		}
	}
	// The same two entries the desk writes around a submit.
	append(desk.KindOrderSubmitting, map[string]any{"id": ref, "symbol": "IVV", "side": "buy", "qty": 1, "limit": limit})
	o := broker.Order{SuggestionID: ref, Symbol: "IVV", Side: "buy", Qty: 1, Limit: limit}
	ack, err := b.Submit(ctx, o)
	if err != nil {
		t.Fatal("submit:", err)
	}
	t.Logf("sent %s limit %.2f order=%s perm=%s", ref, limit, ack.OrderID, ack.PermID)
	append(desk.KindOrderSubmitted, map[string]string{"id": ref, "order_id": ack.OrderID, "perm_id": ack.PermID})

	again, err := b.Submit(ctx, o)
	if err != nil || again.PermID != ack.PermID {
		t.Errorf("a second submit must find the first order: perm=%s err=%v", again.PermID, err)
	}

	for i := 0; i < 12; i++ {
		r, err := b.Sync(ctx, d)
		if err != nil {
			t.Fatal("sync:", err)
		}
		st, err := d.LoadState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("sync: booked=%d cancelled=%d unfound=%d working=%d", r.Booked, r.Cancelled, len(r.Unfound), len(st.Working))
		if book := st.Books[portfolio.Strategy]; len(st.Working) == 0 {
			if book.Held("IVV") != 1 || book.Cash >= 10000-float64(book.Held("IVV"))*1 {
				t.Fatalf("held=%d", book.Held("IVV"))
			}
			t.Logf("booked 1 IVV, avg %.2f, journal cash %.2f", book.Positions["IVV"].AvgCost, book.Cash)
			return
		}
		time.Sleep(5 * time.Second)
	}
	t.Fatal("still working after a minute: check the order in IBKR")
}
