package rulestore

import (
	"database/sql"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"testing"

	"td-alerts/internal/domain"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func expect(t *testing.T, s *Store, owner string, want ...*domain.Rule) {
	t.Helper()
	got, err := s.List(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("owner %q: %d rules, want %d", owner, len(got), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("got %+v, want %+v", got[i], want[i])
		}
	}
}

func TestStoreRoundTrip(t *testing.T) {
	var all []*domain.Rule
	byOwner := map[string][]*domain.Rule{}
	for mode := domain.CrossAny; mode <= domain.IsBelow; mode++ {
		for rearm := domain.Once; rearm <= domain.Cooldown; rearm++ {
			for _, series := range []domain.SeriesSpec{
				{Kind: domain.KindLast},
				{Kind: domain.KindPctChange, Base: domain.BaseExact, Window: math.MaxInt64},
				{Kind: domain.KindSMA, N: math.MaxInt32},
				{Kind: domain.KindEMA, N: 1},
				{Kind: domain.KindVolumeSum, Window: 1},
			} {
				r := &domain.Rule{
					ID: fmt.Sprintf("r%d", len(all)), Owner: fmt.Sprintf("u%d", len(all)%2), Version: 7,
					Symbol: "AAPL", Series: series, Mode: mode, Level: 0.1 + float64(len(all)), Rearm: rearm,
				}
				if rearm == domain.Cooldown {
					r.Cooldown = 1_500_000_000
				}
				all = append(all, r)
				byOwner[r.Owner] = append(byOwner[r.Owner], r)
			}
		}
	}
	pair := *all[0]
	pair.ID, pair.Owner = "pair", "u2"
	pair.Pair = &domain.PairSpec{
		Op: domain.Ratio, OtherSymbol: "a \"B\" é",
		Other: domain.SeriesSpec{Kind: domain.KindPctChange, Base: domain.BaseExact, Window: math.MaxInt64},
	}
	pair.All = []domain.Condition{
		{Series: domain.SeriesSpec{Kind: domain.KindSMA, N: 3}, Above: true, Level: 0.1},
		{Level: -math.MaxFloat64},
	}
	all = append(all, &pair)
	// The directory does not exist, and the name has characters special in a URI.
	path := filepath.Join(t.TempDir(), "var", "a?b%20#.db")
	s := open(t, path)
	if err := s.Put(t.Context(), all); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open(t, path)
	expect(t, s, "", all...)
	expect(t, s, "u1", byOwner["u1"]...)
}

// TestRulesOfAnOlderFileAreKept starts from the file that the first version left.
func TestRulesOfAnOlderFileAreKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schema + `INSERT INTO rules VALUES ('a', 'u1', 1, 'X', 2, 0, 5, 0, 3, 1.5, 1, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	old := &domain.Rule{
		ID: "a", Owner: "u1", Version: 1, Symbol: "X", Series: domain.SeriesSpec{Kind: domain.KindSMA, N: 5},
		Mode: domain.IsAbove, Level: 1.5, Rearm: domain.Every,
	}
	added := &domain.Rule{ID: "b", Owner: "u1", Symbol: "X", Pair: &domain.PairSpec{OtherSymbol: "Y"}}
	s := open(t, path)
	if err := s.Put(t.Context(), []*domain.Rule{added}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	expect(t, open(t, path), "", old, added)
}

func TestFailedPutStoresNothing(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "rules.db"))
	old := &domain.Rule{ID: "a", Owner: "u1", Symbol: "X"}
	if err := s.Put(t.Context(), []*domain.Rule{old}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(t.Context(), []*domain.Rule{{ID: "b", Owner: "u2"}, {ID: "a", Owner: "u2"}}); err == nil {
		t.Fatal("an ID was stored twice")
	}
	expect(t, s, "", old)
}
