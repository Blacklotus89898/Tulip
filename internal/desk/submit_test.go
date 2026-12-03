package desk

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Blacklotus89898/Tulip/internal/broker"
	"github.com/Blacklotus89898/Tulip/internal/portfolio"
)

// fakeAsync acks an order and fills nothing, like a real broker.
type fakeAsync struct {
	err      error
	orders   []broker.Order
	deadline bool
	atSubmit func()
}

func (f *fakeAsync) Submit(ctx context.Context, o broker.Order) (broker.Ack, error) {
	_, f.deadline = ctx.Deadline()
	f.orders = append(f.orders, o)
	if f.atSubmit != nil {
		f.atSubmit()
	}
	return broker.Ack{OrderID: "42", PermID: "9001"}, f.err
}

func approve(t *testing.T, h *harness, f *fakeAsync) (*Suggestion, *portfolio.Fill, error) {
	t.Helper()
	h.d.Broker = f
	s := h.proposeBuy(t, 5)
	fill, err := h.d.Approve(context.Background(), s.ID, s.Hash, pass, who)
	return s, fill, err
}

func TestAsyncSubmitWritesAheadAndDoesNotFill(t *testing.T) {
	h := newHarness(t)
	f := &fakeAsync{}
	f.atSubmit = func() {
		if len(kinds(t, h, KindOrderSubmitting)) != 1 || len(kinds(t, h, KindOrderSubmitted)) != 0 {
			t.Error("order.submitting must be journaled before the broker is called")
		}
	}
	s, fill, err := approve(t, h, f)
	if err != nil || fill != nil {
		t.Fatalf("got fill=%+v err=%v", fill, err)
	}
	if len(f.orders) != 1 || f.orders[0].SuggestionID != s.ID || !f.deadline {
		t.Fatalf("orders=%+v deadline=%v", f.orders, f.deadline)
	}
	if len(kinds(t, h, KindOrderSubmitted)) != 1 || len(kinds(t, h, portfolio.KindFill)) != 0 {
		t.Fatal("want order.submitted and no fill")
	}
	if _, err := h.d.Approve(context.Background(), s.ID, s.Hash, pass, who); !errors.Is(err, ErrNotPending) {
		t.Fatalf("a submitted order must not be pending: %v", err)
	}
}

// A timeout says nothing about whether the broker got the order: never call it
// rejected, never resend.
func TestAsyncSubmitUnknownOutcomeStaysSubmitting(t *testing.T) {
	h := newHarness(t)
	_, _, err := approve(t, h, &fakeAsync{err: context.DeadlineExceeded})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	st, _ := h.d.LoadState(context.Background())
	if len(kinds(t, h, KindOrderRejected)) != 0 || len(kinds(t, h, KindOrderSubmitting)) != 1 || len(st.Pending) != 0 {
		t.Fatal("an unknown outcome must stay submitting")
	}
}

func TestAsyncSubmitNotSentIsRejected(t *testing.T) {
	h := newHarness(t)
	_, _, err := approve(t, h, &fakeAsync{err: fmt.Errorf("%w: not connected", broker.ErrNotSent)})
	if err == nil || len(kinds(t, h, KindOrderRejected)) != 1 {
		t.Fatalf("err=%v", err)
	}
}

func TestBenchmarkNeverReachesTheBroker(t *testing.T) {
	h := newHarness(t)
	f := &fakeAsync{}
	h.d.Broker = f
	fill, err := h.d.InitBenchmark(context.Background())
	if err != nil || fill == nil || len(f.orders) != 0 {
		t.Fatalf("fill=%v err=%v orders=%d", fill, err, len(f.orders))
	}
}

// A *Paper is still paper: it must fill, not be treated as a real broker.
func TestPointerPaperFills(t *testing.T) {
	h := newHarness(t)
	h.d.Broker = &broker.Paper{}
	s := h.proposeBuy(t, 5)
	fill, err := h.d.Approve(context.Background(), s.ID, s.Hash, pass, who)
	if err != nil || fill == nil || len(kinds(t, h, KindOrderSubmitting)) != 0 {
		t.Fatalf("fill=%v err=%v", fill, err)
	}
}
