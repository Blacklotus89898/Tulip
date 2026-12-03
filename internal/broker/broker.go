package broker

import (
	"context"
	"errors"

	"github.com/Blacklotus89898/Tulip/internal/marketdata"
	"github.com/Blacklotus89898/Tulip/internal/portfolio"
)

// Order is one order for the strategy book.
type Order struct {
	Book, Side, Symbol string
	Qty                int
	SuggestionID       string           // the broker's order reference
	Quote              marketdata.Quote // the quote that passed the execution checks
	Limit              float64          // worst acceptable price; Paper ignores it
}

// Ack is a broker's acceptance of an order.
type Ack struct {
	OrderID string
	PermID  string          // the broker's lasting id, if it has one (order ids may repeat)
	Fill    *portfolio.Fill // set only by Paper; real fills arrive by reconciliation
}

// ErrNotSent marks a failure where the order certainly never reached the
// broker. Any other Submit error from a real broker means "unknown".
var ErrNotSent = errors.New("order not sent")

// Broker accepts orders (ADR 0006 A5).
type Broker interface {
	Submit(ctx context.Context, o Order) (Ack, error)
}

// Submit fills at once: paper is a broker whose orders never stay working.
func (p Paper) Submit(_ context.Context, o Order) (Ack, error) {
	f, err := p.Fill(o.Book, o.Side, o.Symbol, o.Qty, o.Quote, o.SuggestionID)
	if err != nil {
		return Ack{}, err
	}
	return Ack{Fill: &f}, nil
}
