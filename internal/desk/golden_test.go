package desk

import (
	"context"
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite golden files")

// Suggestion ids are random, and the proposal hash depends on them.
var (
	idRE   = regexp.MustCompile(`sug_[0-9a-f]{16}`)
	hashRE = regexp.MustCompile(`"hash":"[0-9a-f]{32}"`)
)

// Pins every paper-mode journal kind and payload, so a broker refactor cannot
// change what paper trading records (ADR 0006 plan step 3).
func TestPaperJournalGolden(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	if _, err := h.d.InitBenchmark(ctx); err != nil {
		t.Fatal(err)
	}
	s := h.proposeBuy(t, 10) // approved
	if _, err := h.d.Approve(ctx, s.ID, s.Hash, pass, who); err != nil {
		t.Fatal(err)
	}
	h.d.AutoPaper = true
	s = h.proposeBuy(t, 5) // auto-executed
	if _, err := h.d.AutoExecute(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	s = h.proposeBuy(t, 5) // rejected at execution: stale quote
	h.md.set("XIU.TO", 50, h.now.Add(-2*time.Hour))
	if _, err := h.d.AutoExecute(ctx, s.ID); err == nil {
		t.Fatal("a stale quote must be rejected")
	}

	evs, err := h.d.J.ByKinds(ctx, "portfolio.funded", "order.filled", "suggestion.created",
		"approval.accepted", "order.auto_executed", "order.rejected",
		"order.submitting", "order.submitted", "order.cancelled", "order.expired", "order.lost")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range evs {
		b.WriteString(e.Kind + " " + string(e.Payload) + "\n")
	}
	ids := map[string]string{}
	got := idRE.ReplaceAllStringFunc(b.String(), func(id string) string {
		if ids[id] == "" {
			ids[id] = "sug_" + string(rune('A'+len(ids)))
		}
		return ids[id]
	})
	got = hashRE.ReplaceAllString(got, `"hash":"HASH"`)

	const path = "testdata/paper_journal.golden"
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
		t.Errorf("paper journal changed.\n--- want\n%s\n--- got\n%s", want, got)
	}
}
