package main

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/Blacklotus89898/Tulip/internal/calendar"
	"github.com/Blacklotus89898/Tulip/internal/desk"
	"github.com/Blacklotus89898/Tulip/internal/ibkr"
	"github.com/Blacklotus89898/Tulip/internal/marketdata"
)

// downAfter is how long the broker may be unreachable in market hours before
// one page.
const downAfter = 15 * time.Minute

// lostAfter is the youngest order that may be declared lost.
const lostAfter = 10 * time.Minute

// wireIBKR makes d an order-placing desk on an IBKR paper account (ADR 0006).
// The Gateway is only ever on this host: its API has no authentication.
func wireIBKR(logger *slog.Logger, e *deskEnv, d *desk.Desk, md marketdata.Source, sp deskSpec) error {
	port, err := strconv.Atoi(envOr("TULIP_US_IBKR_PORT", "4002"))
	if err != nil {
		return fmt.Errorf("TULIP_US_IBKR_PORT: %w", err)
	}
	b := &ibkr.Broker{Dial: func(ctx context.Context) (ibkr.Conn, error) {
		top, err := d.MaxOrderID(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		g, err := ibkr.Dial(ctx, "127.0.0.1", port, top+1)
		if err != nil {
			return nil, err // never return a typed nil as a Conn
		}
		return g, nil
	}}
	d.Mode, d.Broker = desk.ModeBrokerPaper, b
	d.Account = &ibkr.Source{B: b, Symbols: sp.Symbols, MD: md}
	e.IBKR = b
	e.ibkrSync = &ibkrSync{d: d, sync: func(ctx context.Context) (ibkr.SyncResult, error) { return b.Sync(ctx, d) },
		page: func(ctx context.Context, title, body string) error {
			return sp.Pager.Message(ctx, "[US] "+title, body, "/scorecard")
		}}
	return nil
}

// ibkrSync reconciles one desk with its broker and pages about what needs the
// operator, once each.
type ibkrSync struct {
	d    *desk.Desk
	sync func(context.Context) (ibkr.SyncResult, error)
	page func(ctx context.Context, title, body string) error
	now  func() time.Time

	mu          sync.Mutex
	downSince   time.Time
	downPaged   bool
	corrections int
	primed      bool
}

func (s *ibkrSync) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *ibkrSync) notify(ctx context.Context, title, body string) {
	if err := s.page(ctx, title, body); err != nil {
		_, _ = s.d.J.Append(ctx, "notify.error", "", map[string]string{"error": err.Error()})
	}
}

func (s *ibkrSync) run(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	now := s.clock()
	if !s.primed { // corrections journaled before this start were already paged
		n, err := s.countCorrections(ctx)
		if err != nil {
			return err
		}
		s.corrections, s.primed = n, true
	}
	r, err := s.sync(ctx)
	if err != nil {
		open, _ := s.d.Cal.IsOpen(now)
		switch {
		case !open:
			s.downSince = time.Time{}
		case s.downSince.IsZero():
			s.downSince = now
		case !s.downPaged && now.Sub(s.downSince) >= downAfter:
			s.downPaged = true
			_, _ = s.d.J.Append(ctx, desk.KindBrokerUnavailable, "", map[string]string{"error": err.Error()})
			s.notify(ctx, "IBKR unreachable", "No broker session for "+downAfter.String()+" in market hours. Nothing is proposed meanwhile.")
		}
		return err
	}
	s.downSince, s.downPaged = time.Time{}, false
	if err := s.closeLost(ctx, now, r.Unfound); err != nil {
		return err
	}
	n, err := s.countCorrections(ctx)
	if err != nil {
		return err
	}
	if n > s.corrections {
		s.notify(ctx, "IBKR corrected a fill", "A correction is journaled and NOT applied to the book. Check it against IBKR.")
	}
	s.corrections = n
	return nil
}

func (s *ibkrSync) countCorrections(ctx context.Context) (int, error) {
	evs, err := s.d.J.ByKinds(ctx, desk.KindExecutionCorrection)
	return len(evs), err
}

// closeLost ends orders the broker no longer shows once their session is over.
// If one did fill, the account and the book disagree and the desk stops
// proposing (broker.mismatch).
func (s *ibkrSync) closeLost(ctx context.Context, now time.Time, unfound []string) error {
	if len(unfound) == 0 {
		return nil
	}
	sent, err := s.d.SentAt(ctx)
	if err != nil {
		return err
	}
	for _, id := range unfound {
		at, ok := sent[id]
		if !ok || now.Sub(at) < lostAfter || !sessionOver(s.d.Cal, at, now) {
			continue
		}
		if err := s.d.CloseOrder(ctx, id, desk.KindOrderLost, "not found at the broker after its session"); err != nil {
			return err
		}
		s.notify(ctx, "IBKR order lost", "Order "+id+" is not at the broker. Check the account.")
	}
	return nil
}

// sessionOver reports whether the session an order sent at "at" could trade in
// has ended.
func sessionOver(x *calendar.Exchange, at, now time.Time) bool {
	day := at.In(calendar.Toronto)
	_, end := x.SessionBounds(day)
	return now.After(end)
}

// ibkrLoop syncs at start and then on every tick, so late fills and fees are
// booked before the Gateway's nightly restart forgets them.
func ibkrLoop(ctx context.Context, s *ibkrSync, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := s.run(ctx); err != nil && ctx.Err() == nil {
			log.Warn("broker sync failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
