// Spike for ADR 0006 step 1. Never merged, never deployed.
// Connects to a PAPER Gateway: prints cash, positions and contracts; with
// -limit previews (what-if) or, with -send, places one test order.
package main

import (
	"flag"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/scmhub/ibapi"
)

type probe struct {
	ibapi.Wrapper
	nextID    chan int64
	accounts  chan []string
	summary   chan struct{}
	positions chan struct{}
	details   chan struct{}
	price     chan tick
}

func (p *probe) NextValidID(id int64)          { p.nextID <- id }
func (p *probe) ManagedAccounts(list []string) { p.accounts <- list }
func (p *probe) AccountSummaryEnd(int64)       { p.summary <- struct{}{} }
func (p *probe) PositionEnd()                  { p.positions <- struct{}{} }
func (p *probe) ContractDetailsEnd(int64)      { p.details <- struct{}{} }
func (p *probe) AccountSummary(_ int64, _, tag, value, currency string) {
	fmt.Printf("  summary %-20s %s %s\n", tag, value, currency)
}
func (p *probe) Position(_ string, c *ibapi.Contract, qty ibapi.Decimal, avg float64) {
	fmt.Printf("  position %s %v @ %.2f\n", c.Symbol, qty, avg)
}
func (p *probe) ContractDetails(_ int64, d *ibapi.ContractDetails) {
	c := d.Contract
	fmt.Printf("  contract %s conId=%d %s primary=%s %s\n", c.Symbol, c.ConID, c.SecType, c.PrimaryExchange, c.Currency)
}
func (p *probe) Error(id, _, code int64, msg, _ string) {
	fmt.Printf("  ib %d (req %d): %s\n", code, id, msg)
}

func wait[T any](ch chan T, what string) T {
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		log.Fatalf("timeout waiting for %s", what)
		panic("unreachable")
	}
}

func main() {
	flag.Parse()
	ibapi.SetLogLevel(3) // errors only: debug logs carry account data
	p := &probe{
		nextID: make(chan int64, 4), accounts: make(chan []string, 4),
		summary: make(chan struct{}, 4), positions: make(chan struct{}, 4), details: make(chan struct{}, 4),
		price: make(chan tick, 1),
	}
	c := ibapi.NewEClient(p)
	if err := c.Connect("127.0.0.1", 4002, 7); err != nil {
		log.Fatal(err)
	}
	defer c.Disconnect()

	nextID := wait(p.nextID, "nextValidId")
	fmt.Println("connected, nextValidId", nextID)
	accts := wait(p.accounts, "managedAccounts")
	for _, a := range accts {
		if a != "" && !strings.HasPrefix(a, "D") {
			log.Fatal("not a paper account (no D prefix): stopping")
		}
	}
	fmt.Println("paper account confirmed")

	c.ReqAccountSummary(1, "All", "AccountType,NetLiquidation,TotalCashValue,SettledCash,BuyingPower")
	wait(p.summary, "accountSummaryEnd")
	c.ReqPositions()
	wait(p.positions, "positionEnd")

	for i, sym := range []string{"IVV", "EFA", "IEF"} {
		c.ReqContractDetails(int64(10+i), &ibapi.Contract{Symbol: sym, SecType: "STK", Exchange: "SMART", Currency: "USD"})
		wait(p.details, "contractDetailsEnd "+sym)
	}
	if *quoteFlag && !*find {
		price, source, err := ivvPrice(c, p)
		if err != nil {
			log.Fatal("no price, no order: ", err)
		}
		fmt.Printf("IVV %.2f from %s\n", price, source)
		if *limit == 0 { // an explicit -limit wins
			*limit = limitAbove(price)
		}
		fmt.Printf("limit %.2f\n", *limit)
	}
	if *fx != 0 && !*find {
		fxOrder(c, p, nextID)
		return
	}
	orderTest(c, nextID)
}
