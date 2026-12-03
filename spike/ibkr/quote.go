package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/marketdata"
	"github.com/scmhub/ibapi"
)

var quoteFlag = flag.Bool("quote", false, "fetch the IVV price and set the limit 0.2% above it")

// Tick types: live ask/last, then their delayed twins.
const (
	tickAsk, tickLast               = 2, 4
	tickDelayedAsk, tickDelayedLast = 67, 68
)

func (p *probe) TickPrice(_ int64, t ibapi.TickType, price float64, _ ibapi.TickAttrib) {
	switch int64(t) {
	case tickAsk, tickLast, tickDelayedAsk, tickDelayedLast:
		if price > 0 {
			select {
			case p.price <- tick{int64(t), price}:
			default:
			}
		}
	}
}

type tick struct {
	kind  int64
	price float64
}

// ivvPrice asks IBKR (live if subscribed, else delayed) and falls back to
// Yahoo, which Tulip already uses.
func ivvPrice(c *ibapi.EClient, p *probe) (float64, string, error) {
	c.ReqMarketDataType(3)
	c.ReqMktData(30, &ibapi.Contract{Symbol: "IVV", SecType: "STK", Exchange: "SMART", Currency: "USD"}, "", false, false, nil)
	defer c.CancelMktData(30)
	select {
	case t := <-p.price:
		return t.price, fmt.Sprintf("IBKR tick type %d (66-68 = delayed)", t.kind), nil
	case <-time.After(10 * time.Second):
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	q, err := (&marketdata.Yahoo{}).Quote(ctx, "IVV")
	if err != nil {
		return 0, "", err
	}
	return q.Price, "Yahoo, as of " + q.Time.Format(time.RFC3339), nil
}

// limitAbove is a buy limit 0.2% above the price, in cents.
func limitAbove(price float64) float64 { return math.Round(price*100.2) / 100 }
