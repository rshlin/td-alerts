package domain_test

import (
	"errors"
	"fmt"
	"testing"

	"td-alerts/app/cluster/domain"
	"td-alerts/app/platform/apperr"
)

func TestShard(t *testing.T) {
	for symbol, want := range map[string]string{
		"AAPL": "AAPL", "BTC/USD": "BTC/USD", "EVAL:X": "EVAL", "EVAL:": "EVAL", "EVAL": "EVAL", "EVALX": "EVALX",
	} {
		if got := domain.Shard(symbol); got != want {
			t.Errorf("Shard(%q) = %q, want %q", symbol, got, want)
		}
	}
}

func TestOwner(t *testing.T) {
	if _, ok := domain.Owner(nil, "AAPL"); ok {
		t.Fatal("Owner of no members reported ok")
	}
	// The choice does not depend on the order of the live list, and a member that leaves
	// moves only its own shards.
	three := []string{"a", "b", "c"}
	counts := map[string]int{}
	moved := 0
	for i := range 3000 {
		shard := fmt.Sprintf("S%d", i)
		o1, _ := domain.Owner(three, shard)
		o2, _ := domain.Owner([]string{"c", "a", "b"}, shard)
		if o1 != o2 {
			t.Fatalf("%s: owner depends on order: %s vs %s", shard, o1, o2)
		}
		counts[o1]++
		o3, _ := domain.Owner([]string{"a", "b"}, shard)
		if o1 != "c" && o3 != o1 {
			t.Fatalf("%s moved from %s to %s though its owner stayed", shard, o1, o3)
		}
		if o1 != o3 {
			moved++
		}
	}
	for m, n := range counts {
		if n < 800 || n > 1200 {
			t.Errorf("member %s owns %d of 3000 shards, want about 1000", m, n)
		}
	}
	if moved != counts["c"] {
		t.Errorf("moved %d shards, want exactly c's %d", moved, counts["c"])
	}
}

func TestErrors(t *testing.T) {
	err := fmt.Errorf("commit: %w", domain.ErrFenced{Symbols: []string{"AAPL", "EVAL:X"}})
	var fenced domain.ErrFenced
	if !errors.As(err, &fenced) || len(fenced.Symbols) != 2 {
		t.Fatalf("errors.As(ErrFenced) = %v, %v", fenced, err)
	}
	if want := "commit: cluster: lease lost for AAPL, EVAL:X; their writes were dropped"; err.Error() != want {
		t.Errorf("message %q, want %q", err.Error(), want)
	}
	if kind, _ := apperr.KindOf(domain.ErrNoOwner); kind != apperr.Unavailable {
		t.Error("ErrNoOwner is not apperr.Unavailable")
	}
}

// TestOwnerSplitsTwoSimilarMembers guards the mixing of Score: ids that differ in one byte,
// as pod names do, must still split the shards about evenly.
func TestOwnerSplitsTwoSimilarMembers(t *testing.T) {
	for _, pair := range [][]string{{"a", "b"}, {"td-alerts-0", "td-alerts-1"}} {
		for _, format := range []string{"S%03d", "SYM%d/USD"} {
			first := 0
			for i := range 1000 {
				if o, _ := domain.Owner(pair, fmt.Sprintf(format, i)); o == pair[0] {
					first++
				}
			}
			if first < 400 || first > 600 {
				t.Errorf("%v over %s: %s owns %d of 1000, want about 500", pair, format, pair[0], first)
			}
		}
	}
}
