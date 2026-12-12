package service

import (
	"time"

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
	// Bars are the stored candles, oldest first within each (symbol, interval).
	// The last one is the open candle when it holds the symbol's last tick.
	Bars []domain.Candle
}

// Restore loads a snapshot into a new engine, before the first Apply. Indicators
// are rebuilt by replaying the closed bars and the open candle continues; each symbol's previous step is its stored
// last tick with the indicator values after the last bar. A rule that fails to
// compile is an error.
func (e *Engine) Restore(snap Snapshot) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, def := range snap.Rules {
		r, err := e.compile(def)
		if err != nil {
			return err
		}
		if r != nil {
			e.add(r)
		}
	}
	for _, st := range snap.Symbols {
		s := e.symbol(st.Symbol, false, st.LastTick)
		s.last, s.hasLast, s.price = st.LastTick, true, st.LastPrice
	}
	e.restoreBars(snap.Bars)
	for _, st := range snap.States {
		r, ok := e.rules[st.RuleID]
		if !ok {
			continue
		}
		if ps, ok := r.pairs[st.Symbol]; ok {
			ps.active, ps.held = st.Active, cloneFrame(st.Held)
		}
	}
	for _, s := range e.syms {
		if s.hasLast {
			s.prev = e.frame(s)
		}
	}
	return nil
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
		s := e.symbol(k.symbol, false, time.Time{})
		ser := s.sym.Track(iv)
		bars := grouped[k]
		last := bars[len(bars)-1]
		open := s.hasLast && !last.Start.Before(iv.Start(s.last))
		if open {
			bars = bars[:len(bars)-1]
		}
		ser.Restore(bars)
		if open {
			ser.RestoreOpen(last)
		}
		// Attach replays the restored bars into fresh indicators.
		for _, u := range s.keys {
			if u.op.iv.Name == iv.Name {
				e.attach(ser, u.op)
			}
		}
	}
}
