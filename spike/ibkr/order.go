package main

import (
	"flag"
	"fmt"
	"time"

	"github.com/scmhub/ibapi"
)

// Order test: 1 share of IVV, limit DAY, paper account only (main checks that first).
var (
	limit = flag.Float64("limit", 0, "IVV limit price in USD; 0 = no order")
	send  = flag.Bool("send", false, "really send the paper order (default: what-if preview)")
	find  = flag.Bool("find", false, "list open, completed and executed orders with their orderRef")
)

func (p *probe) OpenOrder(id int64, c *ibapi.Contract, o *ibapi.Order, s *ibapi.OrderState) {
	fmt.Printf("  openOrder %d %s %s ref=%q permId=%d status=%s\n", id, o.Action, c.Symbol, o.OrderRef, o.PermID, s.Status)
	if o.WhatIf {
		fmt.Printf("    what-if: initMarginChange=%s warning=%q reject=%q\n", s.InitMarginChange, s.WarningText, s.RejectReason)
	}
}
func (p *probe) OrderStatus(id int64, status string, filled, remaining ibapi.Decimal, avg float64, _, _ int64, _ float64, _ int64, _ string, _ float64) {
	fmt.Printf("  orderStatus %d %s filled=%v remaining=%v avg=%.2f\n", id, status, filled, remaining, avg)
}
func (p *probe) ExecDetails(_ int64, c *ibapi.Contract, e *ibapi.Execution) {
	fmt.Printf("  execDetails %s %v @ %.2f ref=%q permId=%d\n", c.Symbol, e.Shares, e.Price, e.OrderRef, e.PermID)
}
func (p *probe) CommissionAndFeesReport(r ibapi.CommissionAndFeesReport) {
	fmt.Printf("  commission %+v\n", r)
}
func (p *probe) CompletedOrder(c *ibapi.Contract, o *ibapi.Order, s *ibapi.OrderState) {
	fmt.Printf("  completedOrder %s %s ref=%q status=%s\n", o.Action, c.Symbol, o.OrderRef, s.Status)
}

func orderTest(c *ibapi.EClient, nextID int64) {
	if *find {
		c.ReqAllOpenOrders()
		c.ReqCompletedOrders(false)
		c.ReqExecutions(20, ibapi.NewExecutionFilter())
		time.Sleep(10 * time.Second)
		return
	}
	if *limit <= 0 {
		return
	}
	o := ibapi.NewOrder()
	o.Action, o.OrderType, o.TIF = "BUY", "LMT", "DAY"
	o.TotalQuantity = ibapi.StringToDecimal("1")
	o.LmtPrice = *limit
	o.OrderRef = "tulip-spike-" + time.Now().UTC().Format("20060102T150405")
	o.WhatIf = !*send
	fmt.Printf("placing (whatIf=%t) ref=%s\n", o.WhatIf, o.OrderRef)
	c.PlaceOrder(nextID, &ibapi.Contract{Symbol: "IVV", SecType: "STK", Exchange: "SMART", Currency: "USD"}, o)
	time.Sleep(15 * time.Second)
}
