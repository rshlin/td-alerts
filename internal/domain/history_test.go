package domain_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"td-alerts/internal/domain"
)

// covered says whether the last retained ticks of seen, which have TS set to the
// symbol clock, determine the latest value of the series.
func covered(spec domain.SeriesSpec, seen []domain.Tick, retained int) bool {
	if len(seen) <= retained {
		return true
	}
	var clocks []int64
	for _, t := range seen[len(seen)-retained:] {
		if spec.Kind != domain.KindVolumeSum || t.Flags&domain.FlagVolume != 0 {
			clocks = append(clocks, t.TS)
		}
	}
	switch spec.Kind {
	case domain.KindLast:
		return true
	case domain.KindSMA:
		return int(spec.N) <= retained
	case domain.KindEMA:
		return false
	default:
		return len(clocks) > 0 && clocks[0] <= clocks[len(clocks)-1]-spec.Window
	}
}

// Two shards get the same ticks and commands, but one of them has had a rule on the
// series from the start. The levels are values of the series, so a difference in the
// last bit changes the firings.
func TestLateRuleSeesSameValuesAsEarlyRule(t *testing.T) {
	const (
		historyTicks = 10
		streamTicks  = 60
		ms           = int64(time.Millisecond)
	)
	specs := make([]domain.SeriesSpec, 0, 14)
	specs = append(specs,
		domain.SeriesSpec{Kind: domain.KindLast},
		domain.SeriesSpec{Kind: domain.KindSMA, N: 3},
		domain.SeriesSpec{Kind: domain.KindSMA, N: historyTicks},
		domain.SeriesSpec{Kind: domain.KindEMA, N: 7},
	)
	for _, window := range []int64{20 * ms, 60 * ms} {
		specs = append(specs, domain.SeriesSpec{Kind: domain.KindVolumeSum, Window: window})
		for _, base := range []domain.BaseKind{domain.BaseMin, domain.BaseMax, domain.BaseFirst, domain.BaseExact} {
			specs = append(specs, domain.SeriesSpec{Kind: domain.KindPctChange, Base: base, Window: window})
		}
	}

	for _, spec := range specs {
		t.Run(fmt.Sprintf("%+v", spec), func(t *testing.T) {
			whole, partial, firings := 0, 0, 0
			for seed := range uint64(500) {
				rng := rand.New(rand.NewPCG(seed, 13))
				var b domain.Batch
				b.Ticks = domain.RandomTicks(rng, streamTicks)
				clocked := make([]domain.Tick, streamTicks)
				clock := int64(math.MinInt64)
				var values []float64
				reference, err := domain.NewSeries(spec)
				if err != nil {
					t.Fatal(err)
				}
				for i := range b.Ticks {
					tick := &b.Ticks[i]
					tick.N = uint64(i + 1)
					if rng.IntN(5) == 0 {
						tick.TS -= rng.Int64N(50 * ms)
					}
					b.SetSymbol(tick, []byte("AAPL"))
					clock = max(clock, tick.TS)
					clocked[i] = *tick
					clocked[i].TS = clock
					if v, ok := reference.Update(&clocked[i]); ok {
						values = append(values, v)
					}
				}

				at := 1 + rng.IntN(streamTicks/2)
				if !covered(spec, clocked[:at], historyTicks) {
					continue
				}
				if at <= historyTicks {
					whole++
				} else {
					partial++
				}
				late := make([]*domain.Rule, 5)
				for i := range late {
					late[i] = &domain.Rule{
						ID: fmt.Sprint(i), Symbol: "AAPL", Series: spec,
						Level: values[rng.IntN(len(values))], Rearm: domain.Every,
					}
				}
				run := func(early ...*domain.Rule) ([]string, domain.Ack) {
					rec := &recorder{t: t, cap: 8, slots: map[uint32]string{}}
					shard := domain.NewShard(domain.ShardConfig{
						ID: 3, FiringCap: 8, HistoryTicks: historyTicks, Renderer: plainText{},
					}, rec, &domain.FiringBatch{})
					shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: early})
					shard.Apply(&domain.Batch{Ticks: b.Ticks[:at]})
					ack := shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: late})
					shard.Apply(&domain.Batch{Ticks: b.Ticks[at:]})
					shard.Flush()
					return rec.got, ack
				}
				want, wantAck := run(&domain.Rule{ID: "early", Symbol: "AAPL", Series: spec, Level: math.MaxFloat64})
				got, gotAck := run()
				if !reflect.DeepEqual(gotAck, wantAck) {
					t.Fatalf("seed %d, after tick %d: ack %+v, want %+v", seed, at, gotAck, wantAck)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("seed %d, after tick %d:\ngot  %q\nwant %q", seed, at, got, want)
				}
				firings += len(got)
			}
			if whole == 0 || partial == 0 && spec.Kind != domain.KindEMA || firings == 0 {
				t.Errorf("compared %d runs with all ticks retained, %d with some, %d firings", whole, partial, firings)
			}
		})
	}
}

func TestHistoryBudgetStopsGrowthWithoutEviction(t *testing.T) {
	rec := &recorder{t: t, cap: 8, slots: map[uint32]string{}}
	shard := domain.NewShard(domain.ShardConfig{
		ID: 3, FiringCap: 8, HistoryTicks: 4096, HistoryBudget: 24, Renderer: plainText{},
	}, rec, &domain.FiringBatch{})
	prices := make([]float64, 100)
	for i := range prices {
		prices[i] = float64(i + 1)
	}
	// Room for 16 ticks goes to the first symbol, for 8 to the second, none to the third.
	symbols := []string{"FIRST", "SECOND", "THIRD"}
	for _, symbol := range symbols {
		shard.Apply(ticks(symbol, prices...))
	}
	if capped := shard.Stats().HistoryCapped; capped != len(symbols) {
		t.Errorf("%d symbols capped, want %d", capped, len(symbols))
	}
	for i, retained := range []int{17, 9, 1} {
		for _, n := range []int{retained, retained + 1} {
			ack := shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: []*domain.Rule{{
				ID: fmt.Sprint(symbols[i], n), Symbol: symbols[i], Series: domain.SeriesSpec{Kind: domain.KindSMA, N: int32(n)},
			}}}).Rules[0]
			mean := 100 - float64(n-1)/2
			if ack.HasBaseline != (n == retained) || ack.HasBaseline && ack.Baseline != mean {
				t.Errorf("%s: sma(%d) starts at %v, %v", symbols[i], n, ack.Baseline, ack.HasBaseline)
			}
		}
	}
}
