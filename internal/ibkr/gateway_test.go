package ibkr

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/broker"
	"github.com/scmhub/ibapi"
)

func idle() *Gateway {
	return &Gateway{done: make(chan error, 1), waiting: 7, placedID: 7, orders: map[int64]*OrderState{}}
}

func result(g *Gateway) (error, bool) {
	select {
	case err := <-g.done:
		return err, true
	default:
		return nil, false
	}
}

// Reading a working order as "not sent" would free its symbol for a duplicate.
func TestOnlyRefusalsMeanNotSent(t *testing.T) {
	for code, want := range map[int64]bool{103: true, 110: true, 200: true, 201: true, 203: true, 202: false, 504: false, 9999: false} {
		g := idle()
		g.Error(7, 0, code, "x", "")
		if err, done := result(g); !done || errors.Is(err, broker.ErrNotSent) != want {
			t.Errorf("code %d: done=%v err=%v", code, done, err)
		}
	}
	for _, code := range []int64{399, 2104, 10089, 10167} {
		g := idle()
		g.Error(7, 0, code, "notice", "")
		if _, done := result(g); done {
			t.Errorf("notice %d ended the request", code)
		}
	}
}

func TestConnectivityCodes(t *testing.T) {
	g := idle()
	g.Error(-1, 0, 1100, "", "")
	if !g.offline {
		t.Fatal("1100 must stop submitting")
	}
	g.Error(-1, 0, 1101, "", "")
	if g.offline {
		t.Fatal("1101 restores")
	}
}

func TestCallbacksResolveTheirRequest(t *testing.T) {
	g := idle()
	g.OpenOrder(7, nil, &ibapi.Order{PermID: 9001, OrderRef: "sug_1"}, &ibapi.OrderState{Status: "Submitted"})
	if err, done := result(g); !done || err != nil || g.placed != 9001 {
		t.Fatalf("done=%v err=%v perm=%d", done, err, g.placed)
	}
	g.AccountSummary(7, "", "$LEDGER-CashBalance", "10", "CAD")
	g.AccountSummary(7, "", "BuyingPower", "30", "USD")
	g.AccountSummary(8, "", "$LEDGER-CashBalance", "20", "USD")
	if g.hasCash {
		t.Fatal("only this request's USD ledger cash counts")
	}
	g.AccountSummary(7, "", "$LEDGER-CashBalance", "9260.5", "USD")
	if !g.hasCash || g.account.USDCash != 9260.5 {
		t.Fatalf("%+v", g.account)
	}
}

func TestPaperOnly(t *testing.T) {
	for accts, ok := range map[string]bool{
		"DU1234567": true, "DU1,DU2": true, "": false,
		"U1234567": false, "DF123": false, "DU1,U2": false,
	} {
		var list []string
		if accts != "" {
			list = strings.Split(accts, ",")
		}
		if err := paperOnly(list); (err == nil) != ok {
			t.Errorf("%q: err=%v, want ok=%v", accts, err, ok)
		}
	}
}

// Code 322 clears by itself: the account read waits and asks again, a few times.
func TestBusyIsRetriedAndOtherErrorsAreNot(t *testing.T) {
	g := idle()
	g.Error(7, 0, 322, "Maximum number of account summary requests exceeded", "")
	if err, _ := result(g); !errors.Is(err, errBusy) || errors.Is(err, broker.ErrNotSent) {
		t.Fatalf("322 = %v", err)
	}
	ctx := context.Background()
	calls := 0
	v, err := retryBusy(ctx, 4, time.Millisecond, func() (int, error) {
		calls++
		if calls < 3 {
			return 0, errBusy
		}
		return 5, nil
	})
	if v != 5 || err != nil || calls != 3 {
		t.Errorf("v=%d err=%v calls=%d", v, err, calls)
	}
	calls = 0
	_, err = retryBusy(ctx, 3, time.Millisecond, func() (int, error) { calls++; return 0, errBusy })
	if !errors.Is(err, errBusy) || calls != 3 {
		t.Errorf("gave up wrongly: err=%v calls=%d", err, calls)
	}
	calls = 0
	_, err = retryBusy(ctx, 3, time.Millisecond, func() (int, error) { calls++; return 0, errDead })
	if !errors.Is(err, errDead) || calls != 1 {
		t.Errorf("a different error must not retry: err=%v calls=%d", err, calls)
	}
}
