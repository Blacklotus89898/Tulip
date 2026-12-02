package shadow

import "testing"

func TestBenchmarkName(t *testing.T) {
	for _, tc := range []struct {
		card *Card
		want string
	}{
		{nil, "benchmark"},
		{&Card{}, "benchmark"},              // before the benchmark book's first fill
		{&Card{Benchmark: "XIU.TO"}, "XIU"}, // TSX desk
		{&Card{Benchmark: "IVV"}, "IVV"},    // US desk (ADR 0006)
	} {
		if got := tc.card.BenchmarkName(); got != tc.want {
			t.Errorf("BenchmarkName(%+v) = %q, want %q", tc.card, got, tc.want)
		}
	}
}
