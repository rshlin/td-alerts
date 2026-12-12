package service

import (
	"td-alerts/app/indicator"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
)

// Snapshot is the stored state the engine starts from after a restart.
type Snapshot struct {
	// Rules are every rule; daily ones are ignored.
	Rules []rules.Rule
	// States are the stored rule states (active, held).
	States []rules.RuleState
	// Symbols are the stored last ticks, the previous steps of the rules.
	Symbols []domain.SymbolState
	// Bars are the stored candles, oldest first within each (symbol, interval);
	// the newest one of each series is its open candle.
	Bars []domain.Candle
}

// Restore loads a snapshot into a new engine, before the first Apply. Indicators
// are rebuilt by replaying the closed bars, and the open candle continues. Each
// symbol's previous step is its stored last tick with the indicator values after
// the last closed bar. Live pairs start warming, as after any gap, so their
// indicators are unknown in that step: a live rule's previous step across a
// restart is only its stored Held (nothing about warm-up is stored, since another
// instance may own the symbol next). Without Held, crosses_* is false on the
// first complete step.
//
// A stored rule that no longer compiles (the catalog or parser changed) is
// skipped and returned, so the service still starts: the rule stays stored and
// listed, it is just not evaluated. Its states are ignored.
//
// With WithOwnership the engine owns no shard yet: every rule is compiled, but
// symbols are restored only by RestoreSymbol once they are gained.
func (e *Engine) Restore(snap Snapshot) (skipped []SkippedRule) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, def := range snap.Rules {
		r, err := e.compile(def)
		if err != nil {
			skipped = append(skipped, SkippedRule{RuleID: def.ID, UserID: def.UserID, Err: err})
			continue
		}
		if r != nil {
			e.add(r)
		}
	}
	e.restoreSymbols(snap, e.mine)
	return skipped
}

// restoreSymbols loads the last ticks, bars and rule states of the symbols
// match accepts, then sets their previous steps, in Restore's order. The rules'
// pairs on those symbols exist already.
func (e *Engine) restoreSymbols(snap Snapshot, match func(string) bool) {
	for _, st := range snap.Symbols {
		if !match(st.Symbol) {
			continue
		}
		s := e.symbol(st.Symbol, false, st.LastTick)
		s.last, s.hasLast, s.price = st.LastTick, true, st.LastPrice
	}
	var bars []domain.Candle
	for _, c := range snap.Bars {
		if match(c.Symbol) {
			bars = append(bars, c)
		}
	}
	e.restoreBars(bars)
	for _, st := range snap.States {
		r, ok := e.rules[st.RuleID]
		if !ok || !match(st.Symbol) {
			continue
		}
		if ps, ok := r.pairs[st.Symbol]; ok {
			ps.active, ps.held = st.Active, cloneFrame(st.Held)
		}
	}
	for _, s := range e.syms {
		if s.hasLast && match(s.name) {
			s.prev = e.frame(s)
		}
	}
}

// SkippedRule is a stored rule that Restore could not compile.
type SkippedRule struct {
	RuleID, UserID string
	Err            error
}

func (e *Engine) restoreBars(candles []domain.Candle) {
	type series struct{ symbol, interval string }
	var order []series
	grouped := map[series][]indicator.Bar{}
	for _, c := range candles {
		k := series{c.Symbol, c.Interval}
		if _, ok := grouped[k]; !ok {
			order = append(order, k)
		}
		grouped[k] = append(grouped[k], c.Bar)
	}
	for _, k := range order {
		iv, ok := domain.ParseInterval(k.interval)
		if !ok {
			continue
		}
		// A symbol the symbols loop evicted (more idle symbols stored than
		// MaxIdleSymbols now allows) stays evicted: its bars are dropped.
		s, ok := e.syms[k.symbol]
		if !ok {
			continue
		}
		ser := s.sym.Track(iv)
		// Every Step stores the open candle last, so the newest bar is open.
		bars := grouped[k]
		ser.Restore(bars[:len(bars)-1])
		ser.RestoreOpen(bars[len(bars)-1])
		// Attach replays every restored bar into fresh indicators, as close to
		// an engine that never stopped as the stored bars allow; memory then
		// keeps only the retention a running series keeps, so a rule created or
		// a correction applied later replays the same bars.
		for _, u := range s.keys {
			if u.op.iv.Name == iv.Name {
				e.attach(ser, u.op)
			}
		}
		ser.Trim()
	}
}
