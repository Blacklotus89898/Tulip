package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/Blacklotus89898/Tulip/internal/marketdata"
	"log"
	"strconv"
	"time"

	"github.com/scmhub/ibapi"
)

var fx = flag.Int("fx", 0, "buy this many USD with CAD (USD.CAD); preview unless -send")

// fxOrder converts CAD to USD on the paper account: a DAY limit 0.2% above the ask.
func fxOrder(c *ibapi.EClient, p *probe, nextID int64) {
	if *fx < 0 || *fx > 20000 {
		log.Fatal("-fx must be between 1 and 20000 USD")
	}
	pair := &ibapi.Contract{Symbol: "USD", SecType: "CASH", Exchange: "IDEALPRO", Currency: "CAD"}
	c.ReqMarketDataType(3)
	c.ReqMktData(31, pair, "", false, false, nil)
	var rate float64
	select {
	case t := <-p.price:
		rate = t.price
	case <-time.After(10 * time.Second):
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		q, err := (&marketdata.Yahoo{}).Quote(ctx, "USDCAD=X")
		if err != nil || q.Price <= 0 || time.Since(q.Time) > time.Hour {
			log.Fatal("no fresh USD.CAD price, no order: ", err)
		}
		fmt.Println("rate from Yahoo, as of", q.Time.Format(time.RFC3339))
		rate = q.Price
	}
	c.CancelMktData(31)
	o := ibapi.NewOrder()
	o.Action, o.OrderType, o.TIF = "BUY", "LMT", "DAY"
	o.TotalQuantity = ibapi.StringToDecimal(strconv.Itoa(*fx))
	o.LmtPrice = float64(int64(rate*1.002*10000+0.5)) / 10000
	o.OrderRef = "tulip-spike-fx-" + time.Now().UTC().Format("20060102T150405")
	o.WhatIf = !*send
	fmt.Printf("USD.CAD %.5f, limit %.4f: buy %d USD for about %.2f CAD\n", rate, o.LmtPrice, *fx, rate*float64(*fx))
	fmt.Printf("placing (whatIf=%t) ref=%s\n", o.WhatIf, o.OrderRef)
	c.PlaceOrder(nextID, pair, o)
	time.Sleep(15 * time.Second)
}
