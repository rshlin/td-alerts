package service

// SetWarming marks a (symbol, interval) pair as warming up, or as warm again.
// While a pair warms up its indicators are unknown: rules on them neither fire
// nor rearm and hold their last complete step. A live pair starts warming when a
// rule first needs it (Change or Restore) and after a gap (see Resume); Merge
// ends it. EVAL: symbols never warm up. Marking a pair that already warms up
// keeps its warm-up.
func (e *Engine) SetWarming(symbol, interval string, warming bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	k := pairKey{symbol, interval}
	if warming {
		e.startWarming(k)
	} else {
		e.stopWarming(k)
	}
}
