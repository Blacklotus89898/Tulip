// Package ibkr places and reconciles orders on an IBKR PAPER account through
// IB Gateway (ADR 0006). Conn is the whole surface Tulip uses, so the library
// stays replaceable and tests use a fake.
package ibkr

import (
	"context"
	"time"
)

// ClientID is the desk's fixed API client id: a client sees its own orders and
// executions, so every session of the desk must use the same one.
const ClientID = 7

// Conn is one session with the Gateway. Errors from Place that wrap
// broker.ErrNotSent mean the order certainly is not at the broker.
type Conn interface {
	// Alive reports whether the session can still be used.
	Alive() bool
	Close() error
	Contract(ctx context.Context, symbol string) (Contract, error)
	Place(ctx context.Context, o LimitOrder) (orderID, permID int64, err error)
	// Orders returns open orders and today's completed ones.
	Orders(ctx context.Context) ([]OrderState, error)
	Executions(ctx context.Context) ([]Execution, error)
	Account(ctx context.Context) (Account, error)
}

// Contract is what the broker resolves a symbol to.
type Contract struct{ Symbol, Currency, PrimaryExchange string }

// LimitOrder is the only order Tulip sends: marketable limit, DAY, regular hours.
type LimitOrder struct {
	Ref, Symbol, Side string // side: buy | sell
	Qty               int
	Limit             float64
}

// OrderState is the broker's view of one order.
type OrderState struct {
	OrderID, PermID int64
	Ref, Status     string
	Filled          float64
	OpenBuy         float64 // value an unfinished buy may still spend, at its limit
	Reason          string  // the broker's last message about the order, e.g. why it was cancelled
}

// Execution is one fill as IBKR reports it.
type Execution struct {
	ID                             string
	OrderID, PermID                int64
	Ref, Symbol, SecType, Currency string
	Side                           string // BOT | SLD
	Shares, Price                  float64
	At                             time.Time
	Fee                            float64
	FeeCurrency                    string // empty until the commission report arrives
}

// Account is the USD side of the account. Cash is never buying power.
type Account struct {
	USDCash   float64
	Positions []Position
}

// Position is one holding.
type Position struct {
	Symbol, SecType, Currency string
	Qty                       float64
}
