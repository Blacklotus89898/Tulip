package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/calendar"
	"github.com/Blacklotus89898/Tulip/internal/desk"
	"github.com/Blacklotus89898/Tulip/internal/ibkr"
	"github.com/Blacklotus89898/Tulip/internal/marketdata"
	"github.com/Blacklotus89898/Tulip/internal/notify"
)

func TestUSDeskStaysSyntheticByDefault(t *testing.T) {
	us := testDesks(t)[1]
	if us.D.Broker != nil || us.D.Account != nil || us.IBKR != nil || us.LP.Sync != nil {
		t.Fatal("without TULIP_US_MODE the US desk must not touch a broker")
	}
}

func TestBrokerPaperWiring(t *testing.T) {
	t.Setenv("TULIP_US_MODE", "broker-paper")
	sp := usSpec(quiet, filepath.Join(t.TempDir(), "tulip.db"), "", notify.Ntfy{})
	if filepath.Base(sp.DBPath) != "tulip-us-ibkr.db" {
		t.Fatalf("db %s", sp.DBPath)
	}
	e, err := buildDesk(context.Background(), quiet, &marketdata.Yahoo{}, sp)
	if err != nil {
		t.Fatal(err)
	}
	defer e.J.Close()
	if e.D.Mode != desk.ModeBrokerPaper || e.IBKR == nil || e.LP.Sync == nil || e.D.AutoPaper {
		t.Fatalf("mode %q", e.D.Mode)
	}
	sp.AutoExecute = "paper" // ADR 0005 amendment 2026-12-08
	e2, err := buildDesk(context.Background(), quiet, &marketdata.Yahoo{}, sp)
	if err != nil || !e2.D.AutoPaper {
		t.Fatalf("auto-execute must be allowed in broker-paper: %v", err)
	}
	e2.J.Close()
	sp.Mode = "copilot"
	if _, err := buildDesk(context.Background(), quiet, &marketdata.Yahoo{}, sp); err == nil {
		t.Fatal("auto-execute must refuse copilot")
	}
	sp.Mode = "broker-paper"
	sp.AutoExecute, sp.Name = "", "tsx"
	if _, err := buildDesk(context.Background(), quiet, &marketdata.Yahoo{}, sp); err == nil {
		t.Fatal("the TSX desk can never place orders")
	}
}

func TestSyncPagesOnceWhenDownAndClosesLostAfterTheSession(t *testing.T) {
	ctx := context.Background()
	e := testDesks(t)[1]
	now := time.Date(2026, 12, 3, 11, 0, 0, 0, calendar.Toronto)
	var pages []string
	var result ibkr.SyncResult
	failure := errors.New("down")
	s := &ibkrSync{d: e.D, now: func() time.Time { return now },
		sync: func(context.Context) (ibkr.SyncResult, error) { return result, failure },
		page: func(_ context.Context, title, _ string) error { pages = append(pages, title); return nil }}
	for i := 0; i < 40; i++ {
		_ = s.run(ctx)
		now = now.Add(time.Minute)
	}
	if len(pages) != 1 {
		t.Fatalf("pages %v", pages)
	}
	if _, err := e.J.Append(ctx, desk.KindOrderSubmitting, "", map[string]any{"id": "sug_x", "symbol": "IVV", "side": "buy", "qty": 1, "limit": 700}); err != nil {
		t.Fatal(err)
	}
	working := func() int {
		st, err := e.D.LoadState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(st.Working)
	}
	failure, result.Unfound = nil, []string{"sug_x"}
	// The journal stamps real time, so the clock here must follow it.
	now = time.Now()
	if err := s.run(ctx); err != nil || working() != 1 {
		t.Fatalf("a fresh order is not lost: %v", err)
	}
	now = time.Now().Add(96 * time.Hour)
	if err := s.run(ctx); err != nil || working() != 0 || len(pages) != 2 {
		t.Fatalf("err=%v working=%d pages=%v", err, working(), pages)
	}
}
