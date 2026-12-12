package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"td-alerts/internal/app"
	"td-alerts/internal/domain"
	"td-alerts/internal/flood"
	"td-alerts/internal/oracle"
)

const (
	window     = 60 * time.Second // of the series with a time window
	meanVolume = 512              // that a tick of the flood adds to day_volume

	silentOwner = "silent"
	silentRules = 100
)

// benchRule is a rule and its life.
type benchRule struct {
	oracle.Rule
	addAt, deleteAt int           // ticks of the flood; addAt 0 = before it, deleteAt 0 = never
	added           chan struct{} // closed when the rule has its ID
	unseen          bool          // deleted before the first tick of its symbol
}

// planner invents the rules of a run.
type planner struct {
	options
	rng     *rand.Rand
	symbols []flood.Symbol
	rules   []*benchRule
}

func planRules(o options, symbols []flood.Symbol) []*benchRule {
	p := &planner{options: o, rng: rand.New(rand.NewPCG(o.seed, 1)), symbols: symbols}
	for range o.rules {
		p.add(p.named(true), 0)
	}
	for i := range o.churn {
		added := p.add(p.named(false), p.tick(0))
		// Half of the deletions are of rules that were there from the start.
		if i%2 == 0 && i/2 < o.rules {
			p.rules[i/2].deleteAt = p.tick(0)
		} else {
			added.deleteAt = p.tick(added.addAt)
		}
	}
	for i := range o.wildcard {
		addAt := 0
		if o.churn > 0 && i%2 == 1 {
			addAt = p.tick(0)
		}
		w := p.add(p.anySymbol(addAt == 0 && i%4 == 0), addAt)
		if o.churn > 0 && i%4 >= 2 {
			w.deleteAt = p.tick(addAt)
		}
	}
	for i := range o.pairs {
		r := p.add(p.pair(i), 0)
		if o.churn > 0 && i%2 == 0 {
			r.deleteAt = p.tick(0)
		}
	}
	if o.silentClient {
		for range silentRules {
			s := &symbols[p.rng.IntN(len(symbols))]
			p.add(domain.Rule{
				Symbol: s.Name, Level: s.Price(2 * flood.Steps), Mode: domain.CrossAny, Rearm: domain.Every,
			}, 0).Owner = silentOwner
		}
	}
	return p.rules
}

// tick returns a random tick between after and the last twentieth of the flood.
func (p *planner) tick(after int) int {
	return after + 1 + p.rng.IntN(max(p.ticks*19/20-after, 1))
}

func (p *planner) add(r domain.Rule, at int) *benchRule {
	r.Owner = owner(len(p.rules) % p.clients)
	b := &benchRule{Rule: oracle.Rule{Rule: r, SeriesFromStart: at == 0}, addAt: at, added: make(chan struct{})}
	p.rules = append(p.rules, b)
	return b
}

func owner(client int) string { return fmt.Sprintf("u%d", client) }

// rule returns a rule without symbol, series and level.
func (p *planner) rule() domain.Rule {
	if p.storm {
		return domain.Rule{Mode: domain.CrossAny, Rearm: domain.Every}
	}
	r := domain.Rule{Mode: domain.Mode(p.rng.IntN(5)), Rearm: domain.Rearm(p.rng.IntN(3))}
	if r.Rearm == domain.Cooldown {
		r.Cooldown = int64(1+p.rng.IntN(60)) * int64(time.Second)
	}
	return r
}

// named returns a rule on one symbol, chosen as often as the flood chooses it. The
// oracle can predict a series other than last only from the first tick on.
func (p *planner) named(fromStart bool) domain.Rule {
	r := p.rule()
	i, share := p.rng.IntN(len(p.symbols)), 1/float64(len(p.symbols))
	if p.skew > 0 && len(p.symbols) > 1 {
		i, share = 0, p.skew
		if p.rng.Float64() >= p.skew {
			i, share = 1+p.rng.IntN(len(p.symbols)-1), (1-p.skew)/float64(len(p.symbols)-1)
		}
	}
	s := &p.symbols[i]
	reachable := p.rng.Float64() < p.reachable
	step := p.rng.IntN(flood.Steps)
	if !reachable {
		step += flood.Steps
	}
	r.Symbol, r.Level = s.Name, s.Price(step)
	if p.storm || !fromStart {
		return r
	}
	switch p.rng.IntN(10) {
	case 0:
		r.Series = domain.SeriesSpec{Kind: domain.KindSMA, N: 5}
	case 1:
		r.Series = domain.SeriesSpec{Kind: domain.KindEMA, N: 20}
	case 2:
		r.Series, r.Level = p.change()
		if !reachable {
			r.Level += 1000
		}
	case 3:
		r.Series = domain.SeriesSpec{Kind: domain.KindVolumeSum, Window: int64(window)}
		mean := share * float64(window/tsStep) * meanVolume
		r.Level = mean * (0.9 + 0.2*p.rng.Float64())
		if !reachable {
			r.Level = mean * 100
		}
	}
	return r
}

// pair returns a rule over two series whose level the prices can reach.
func (p *planner) pair(i int) domain.Rule {
	series := func() domain.SeriesSpec {
		return [...]domain.SeriesSpec{{}, {Kind: domain.KindSMA, N: 5}, {Kind: domain.KindEMA, N: 20}}[p.rng.IntN(3)]
	}
	a, b := &p.symbols[p.rng.IntN(len(p.symbols))], &p.symbols[p.rng.IntN(len(p.symbols))]
	stepA, stepB := p.rng.IntN(flood.Steps), p.rng.IntN(flood.Steps)
	if i%4 == 0 {
		b, stepB = a, stepA
	}
	r := p.rule()
	r.Symbol, r.Series, r.Level = a.Name, series(), a.Price(stepA)-b.Price(stepB)
	r.Pair = &domain.PairSpec{Op: domain.PairOp(p.rng.IntN(2)), OtherSymbol: b.Name, Other: series()}
	if r.Pair.Op == domain.Ratio {
		r.Level = a.Price(stepA) / b.Price(stepB)
	}
	if i%3 == 0 {
		r.All = []domain.Condition{{Series: series(), Above: p.rng.IntN(2) == 0, Level: a.Price(p.rng.IntN(flood.Steps))}}
	}
	return r
}

// anySymbol returns a wildcard rule. A price level is within reach of few symbols, a
// change in per cent of all.
func (p *planner) anySymbol(change bool) domain.Rule {
	r := p.rule()
	r.Symbol = "*"
	if change {
		r.Series, r.Level = p.change()
	} else {
		r.Level = p.symbols[p.rng.IntN(len(p.symbols))].Price(p.rng.IntN(flood.Steps))
	}
	return r
}

func (p *planner) change() (domain.SeriesSpec, float64) {
	base := domain.BaseKind(p.rng.IntN(4))
	return domain.SeriesSpec{Kind: domain.KindPctChange, Base: base, Window: int64(window)}, 2*p.rng.Float64() - 1
}

// api is the client side of the HTTP API.
type api struct {
	base   string
	client *http.Client
	// feedEnded is set by the feed; changes counts those that took effect before.
	feedEnded atomic.Bool
	changes   atomic.Int64
	// wanted is the number of rules to create plus those to delete, done how many of
	// them have been acknowledged.
	wanted int
	done   atomic.Int64
}

type ack struct {
	ID      string
	N       uint64
	OtherN  uint64            `json:"other_n"`
	SymbolN map[string]uint64 `json:"symbol_n"`
}

func (a *api) call(ctx context.Context, method, path string, body []byte, reply any) error {
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: %s %.300s", method, path, resp.Status, got)
	}
	return json.Unmarshal(got, reply)
}

func (a *api) stats(ctx context.Context) (s app.Stats, err error) {
	err = a.call(ctx, http.MethodGet, "/stats", nil, &s)
	return s, err
}

func (a *api) create(ctx context.Context, rules ...*benchRule) error {
	body, err := encodeRules(rules)
	if err != nil {
		return err
	}
	var reply struct{ Rules []ack }
	if err := a.call(ctx, http.MethodPost, "/rules?symbol_n=1", body, &reply); err != nil {
		return err
	}
	if len(reply.Rules) != len(rules) {
		return fmt.Errorf("%d acks for %d rules", len(reply.Rules), len(rules))
	}
	for i, r := range rules {
		ack := &reply.Rules[i]
		r.ID, r.From, r.FromBySymbol = ack.ID, ack.N, ack.SymbolN
		close(r.added)
	}
	a.done.Add(int64(len(rules)))
	return nil
}

func (a *api) delete(ctx context.Context, r *benchRule) error {
	select {
	case <-r.added:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	var reply struct{ Rules []ack }
	if err := a.call(ctx, http.MethodDelete, "/rules/"+r.ID+"?symbol_n=1&owner="+r.Owner, nil, &reply); err != nil {
		return err
	}
	if len(reply.Rules) != 1 || reply.Rules[0].ID != r.ID {
		return fmt.Errorf("delete %s: acks %+v", r.ID, reply.Rules)
	}
	ack := &reply.Rules[0]
	if ack.N < r.From {
		return fmt.Errorf("rule %s was created after tick %d of %s and deleted after tick %d", r.ID, r.From, r.Symbol, ack.N)
	}
	if r.Symbol != "*" {
		r.Until, r.OtherUntil, r.unseen = ack.N, ack.OtherN, ack.N+ack.OtherN == 0
	} else if r.UntilBySymbol = ack.SymbolN; r.UntilBySymbol == nil { // to the oracle nil means never deleted
		r.UntilBySymbol = map[string]uint64{}
	}
	a.done.Add(1)
	return nil
}

// createInitial creates the rules that are there before the flood.
func (a *api) createInitial(ctx context.Context, rules []*benchRule) error {
	var initial []*benchRule
	for _, r := range rules {
		if r.addAt == 0 {
			initial = append(initial, r)
		}
	}
	for batch := range slices.Chunk(initial, 10_000) {
		if err := a.create(ctx, batch...); err != nil {
			return err
		}
	}
	return nil
}

// changeOps returns what happens to the rules during the flood.
func (a *api) changeOps(rules []*benchRule) []op {
	var ops []op
	change := func(at int, do func(context.Context) error) {
		ops = append(ops, op{at, func(ctx context.Context) error {
			if err := do(ctx); err != nil {
				return err
			}
			if !a.feedEnded.Load() {
				a.changes.Add(1)
			}
			return nil
		}})
	}
	a.wanted = len(rules)
	for _, r := range rules {
		if r.deleteAt > 0 {
			a.wanted++
		}
		if r.addAt > 0 {
			change(r.addAt, func(ctx context.Context) error { return a.create(ctx, r) })
		}
		if r.deleteAt > 0 {
			change(r.deleteAt, func(ctx context.Context) error { return a.delete(ctx, r) })
		}
	}
	return ops
}

func sortOps(ops []op) {
	slices.SortStableFunc(ops, func(a, b op) int { return cmp.Compare(a.at, b.at) })
}

type object = map[string]any

func encodeSeries(s domain.SeriesSpec) object {
	series := object{"kind": [...]string{"last", "pct_change", "sma", "ema", "volume_sum"}[s.Kind]}
	switch s.Kind {
	case domain.KindSMA, domain.KindEMA:
		series["n"] = s.N
	case domain.KindPctChange:
		series["window_ms"] = s.Window / int64(time.Millisecond)
		series["base"] = [...]string{"min", "max", "first", "exact"}[s.Base]
	case domain.KindVolumeSum:
		series["window_ms"] = s.Window / int64(time.Millisecond)
	}
	return series
}

func encodeRules(rules []*benchRule) ([]byte, error) {
	body := make([]object, len(rules))
	for i, r := range rules {
		body[i] = object{
			"owner": r.Owner, "symbol": r.Symbol, "series": encodeSeries(r.Series), "level": r.Level,
			"mode":        [...]string{"crosses", "crosses_up", "crosses_down", "is_above", "is_below"}[r.Mode],
			"rearm":       [...]string{"once", "every", "cooldown"}[r.Rearm],
			"cooldown_ms": r.Cooldown / int64(time.Millisecond),
		}
		if r.Pair != nil {
			body[i]["pair"] = object{
				"op": [...]string{"diff", "ratio"}[r.Pair.Op], "symbol": r.Pair.OtherSymbol, "series": encodeSeries(r.Pair.Other),
			}
		}
		conditions := make([]object, len(r.All))
		for k, c := range r.All {
			conditions[k] = object{"series": encodeSeries(c.Series), "mode": map[bool]string{true: "above", false: "below"}[c.Above], "level": c.Level}
		}
		body[i]["all"] = conditions
	}
	return json.Marshal(body)
}
