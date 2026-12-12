package domain

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestValidateRejectsUnevaluableRules(t *testing.T) {
	const resolution, maxN, maxWindow = int64(time.Second), 500, int64(time.Hour)
	limits := Limits{TSResolution: resolution, MaxSeriesN: maxN, MaxWindow: maxWindow}
	valid := func() Rule {
		return Rule{Owner: "u1", Symbol: "AAPL", Level: 100}
	}
	tests := []struct {
		name  string
		field string // "" = accepted
		edit  func(*Rule)
	}{
		{"last", "", func(*Rule) {}},
		{"shortest window and cooldown", "", func(r *Rule) {
			r.Series = SeriesSpec{Kind: KindVolumeSum, Window: resolution}
			r.Rearm, r.Cooldown = Cooldown, resolution
		}},
		{"NaN level", "level", func(r *Rule) { r.Level = math.NaN() }},
		{"infinite level", "level", func(r *Rule) { r.Level = math.Inf(-1) }},
		{"no owner", "owner", func(r *Rule) { r.Owner = "" }},
		{"no symbol", "symbol", func(r *Rule) { r.Symbol = "" }},
		{"sma of nothing", "series.n", func(r *Rule) { r.Series.Kind = KindSMA }},
		{"ema of a negative count", "series.n", func(r *Rule) { r.Series = SeriesSpec{Kind: KindEMA, N: -1} }},
		{"pct_change window", "series.window", func(r *Rule) {
			r.Series = SeriesSpec{Kind: KindPctChange, Window: resolution - 1}
		}},
		{"volume_sum window", "series.window", func(r *Rule) {
			r.Series = SeriesSpec{Kind: KindVolumeSum, Window: resolution - 1}
		}},
		{"longest series", "", func(r *Rule) {
			r.Series = SeriesSpec{Kind: KindSMA, N: maxN}
			r.All = []Condition{{Series: SeriesSpec{Kind: KindVolumeSum, Window: maxWindow}}}
		}},
		{"sma of too many", "series.n", func(r *Rule) { r.Series = SeriesSpec{Kind: KindSMA, N: maxN + 1} }},
		{"pct_change window too long", "series.window", func(r *Rule) {
			r.Series = SeriesSpec{Kind: KindPctChange, Window: maxWindow + 1}
		}},
		{"pair with an ema of too many", "pair.series.n", func(r *Rule) {
			r.Pair = &PairSpec{OtherSymbol: "AAPL", Other: SeriesSpec{Kind: KindEMA, N: maxN + 1}}
		}},
		{"condition with a window too long", "all[0].series.window", func(r *Rule) {
			r.All = []Condition{{Series: SeriesSpec{Kind: KindVolumeSum, Window: maxWindow + 1}}}
		}},
		{"pair", "", func(r *Rule) { r.Pair = &PairSpec{OtherSymbol: "MSFT"} }},
		{"pair without a symbol", "pair.symbol", func(r *Rule) { r.Pair = &PairSpec{} }},
		{"pair with every symbol", "pair.symbol", func(r *Rule) { r.Pair = &PairSpec{OtherSymbol: "*"} }},
		{"pair on every symbol", "symbol", func(r *Rule) { r.Symbol, r.Pair = "*", &PairSpec{OtherSymbol: "MSFT"} }},
		{"pair with an sma of nothing", "pair.series.n", func(r *Rule) {
			r.Pair = &PairSpec{OtherSymbol: "AAPL", Other: SeriesSpec{Kind: KindSMA}}
		}},
		{"most conditions", "", func(r *Rule) { r.All = make([]Condition, 8) }},
		{"too many conditions", "all", func(r *Rule) { r.All = make([]Condition, 9) }},
		{"condition with a NaN level", "all[1].level", func(r *Rule) { r.All = []Condition{{}, {Level: math.NaN()}} }},
		{"condition on an ema of nothing", "all[0].series.n", func(r *Rule) {
			r.All = []Condition{{Series: SeriesSpec{Kind: KindEMA}}}
		}},
		{"unknown mode", "mode", func(r *Rule) { r.Mode = modeCount }},
		{"unknown rearm", "rearm", func(r *Rule) { r.Rearm = rearmCount }},
		{"unknown kind", "series.kind", func(r *Rule) { r.Series.Kind = kindCount }},
		{"unknown base", "series.base", func(r *Rule) {
			r.Series = SeriesSpec{Kind: KindPctChange, Window: resolution, Base: baseCount}
		}},
		{"pair with an unknown op", "pair.op", func(r *Rule) { r.Pair = &PairSpec{OtherSymbol: "MSFT", Op: opCount} }},
		{"condition on an unknown kind", "all[0].series.kind", func(r *Rule) {
			r.All = []Condition{{Series: SeriesSpec{Kind: kindCount}}}
		}},
		{"cooldown", "cooldown", func(r *Rule) { r.Rearm, r.Cooldown = Cooldown, resolution-1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := valid()
			tt.edit(&r)
			err := r.Validate(limits)
			if tt.field == "" {
				if err != nil {
					t.Fatalf("rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tt.field+":") {
				t.Fatalf("error %v, want one naming %q", err, tt.field)
			}
		})
	}
}
