package desk

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/broker"
	"github.com/Blacklotus89898/Tulip/internal/marketdata"
	"github.com/Blacklotus89898/Tulip/internal/portfolio"
)

// Order lifecycle at a real broker (ADR 0006 A5). Paper orders write none of
// these: they fill at once and journal only order.filled. Cancelled, expired
// and lost are written by reconciliation, which arrives with the IBKR broker.
const (
	KindOrderSubmitting = "order.submitting" // written before the broker is called
	KindOrderSubmitted  = "order.submitted"
	KindOrderCancelled  = "order.cancelled"
	KindOrderExpired    = "order.expired"
	KindOrderLost       = "order.lost"
)

// ioTimeout bounds every network call made while d.mu is held.
const ioTimeout = 15 * time.Second

func (d *Desk) quote(ctx context.Context, symbol string) (marketdata.Quote, error) {
	ctx, cancel := context.WithTimeout(ctx, ioTimeout)
	defer cancel()
	return d.MD.Quote(ctx, symbol)
}

// paperBroker reports whether the strategy book fills synthetically.
func (d *Desk) paperBroker() bool {
	switch d.Broker.(type) {
	case nil, broker.Paper, *broker.Paper:
		return true
	}
	return false
}

// submit sends a checked order to the strategy book's broker. A nil fill with
// a nil error means the order is working. The caller holds d.mu and has
// claimed the suggestion.
func (d *Desk) submit(ctx context.Context, o broker.Order) (*portfolio.Fill, error) {
	var b broker.Broker = d.Paper
	if d.Broker != nil {
		b = d.Broker
	}
	paper := d.paperBroker()
	// Once the order may be out, a cancelled request must not stop the journal.
	jctx := context.WithoutCancel(ctx)
	if !paper { // write-ahead: a crash after this is found by reconciliation
		if _, err := d.J.Append(ctx, KindOrderSubmitting, "", map[string]any{
			"id": o.SuggestionID, "symbol": o.Symbol, "side": o.Side, "qty": o.Qty, "limit": o.Limit,
		}); err != nil {
			return nil, err // not journaled, so not sent
		}
	}
	sctx, cancel := context.WithTimeout(ctx, ioTimeout)
	defer cancel()
	ack, err := b.Submit(sctx, o)
	if err != nil {
		if paper || errors.Is(err, broker.ErrNotSent) {
			_, _ = d.J.Append(jctx, KindOrderRejected, "", map[string]any{"id": o.SuggestionID, "reasons": []string{err.Error()}})
			return nil, fmt.Errorf("order rejected at execution: %w", err)
		}
		// Unknown outcome: stays order.submitting and is never resent.
		return nil, fmt.Errorf("order outcome unknown, check the broker: %w", err)
	}
	if !paper {
		if _, err := d.J.Append(jctx, KindOrderSubmitted, "", map[string]string{"id": o.SuggestionID, "order_id": ack.OrderID, "perm_id": ack.PermID}); err != nil {
			return nil, err
		}
		if ack.Fill != nil { // never drop a fill silently
			return nil, fmt.Errorf("order %s: a broker fill must arrive by reconciliation", ack.OrderID)
		}
		return nil, nil
	}
	if _, err := d.J.Append(ctx, portfolio.KindFill, "", ack.Fill); err != nil {
		return nil, err
	}
	return ack.Fill, nil
}
