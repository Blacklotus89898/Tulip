package desk

import (
	"context"
	"errors"
	"testing"

	"github.com/Blacklotus89898/Tulip/internal/calendar"
)

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"": ModePaper, "paper": ModePaper, "copilot": ModeCoPilot, "broker-paper": ModeBrokerPaper} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"live", "broker", "COPILOT"} {
		if _, err := ParseMode(in); err == nil {
			t.Errorf("ParseMode(%q) must fail", in)
		}
	}
}

func TestValidateMode(t *testing.T) {
	acct := &fakeAccount{}
	cases := []struct {
		name string
		d    *Desk
		ok   bool
	}{
		{"paper", &Desk{}, true},
		{"copilot with account", &Desk{Mode: ModeCoPilot, Account: acct}, true},
		{"copilot without account", &Desk{Mode: ModeCoPilot}, false},
		{"paper with account", &Desk{Account: acct}, false},
		{"broker-paper without broker", &Desk{Mode: ModeBrokerPaper, Cal: calendar.NYSE, Account: acct}, false},
		{"broker-paper bare", &Desk{Mode: ModeBrokerPaper, Cal: calendar.NYSE}, false},
		{"broker-paper on NYSE", &Desk{Mode: ModeBrokerPaper, Cal: calendar.NYSE, Broker: &fakeAsync{}, Account: acct}, true},
		{"broker-paper on TSX", &Desk{Mode: ModeBrokerPaper, Cal: calendar.TSX, Broker: &fakeAsync{}, Account: acct}, false},
		{"broker-paper default calendar", &Desk{Mode: ModeBrokerPaper, Broker: &fakeAsync{}, Account: acct}, false},
	}
	for _, c := range cases {
		if err := c.d.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: Validate() = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

// A Questrade account never makes a desk fill or approve, whatever else is set.
func TestCoPilotRefusesApproveAndAutoExecute(t *testing.T) {
	h := newHarness(t)
	s := h.proposeBuy(t, 5)
	h.d.AutoPaper = true
	h.d.Mode, h.d.Account = ModeCoPilot, &fakeAccount{}
	ctx := context.Background()
	if _, err := h.d.AutoExecute(ctx, s.ID); !errors.Is(err, ErrAutoExecute) {
		t.Fatalf("AutoExecute: got %v", err)
	}
}
