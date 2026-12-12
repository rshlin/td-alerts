package domain

// pairSeries is the part of a series that computes its values from two others, for
// the pair rules with the same operands. It is listed in pairs of its primary symbol,
// which is series.sym, and if the other symbol is a different one, in pairedBy there.
// It is a user of both operands.
type pairSeries struct {
	PairSpec
	primary, other *series
}

// value returns the value that follows from the latest ones of the operands.
func (p *pairSeries) value() (float64, bool) {
	a, ok := p.primary.index.Value()
	if !ok {
		return 0, false
	}
	b, ok := p.other.index.Value()
	if !ok {
		return 0, false
	}
	if p.Op == Diff {
		return finite(a - b)
	}
	return finite(a / b) // not finite if b is zero
}

// pairOf returns the running series of the values of r, a pair rule on sym, or starts
// one. A new one knows only the present values of its operands.
func (s *Shard) pairOf(sym *symbol, r *Rule) *series {
	for _, ser := range sym.pairs {
		if ser.spec == r.Series && ser.pair.PairSpec == *r.Pair {
			return ser
		}
	}
	otherSym := s.named(r.Pair.OtherSymbol)
	pair := &pairSeries{PairSpec: *r.Pair, primary: s.seriesOf(sym, r.Series), other: s.seriesOf(otherSym, r.Pair.Other)}
	pair.primary.users++
	pair.other.users++
	ser := &series{spec: r.Series, pair: pair, sym: sym}
	sym.pairs = append(sym.pairs, ser)
	if otherSym != sym {
		otherSym.pairedBy = append(otherSym.pairedBy, ser)
	}
	if v, ok := pair.value(); ok {
		ser.index.Move(v)
	}
	return ser
}

// evaluatePairs runs after the series of sym have got its latest tick. A pair whose
// operands have kept their values keeps its own, which fires nothing.
func (s *Shard) evaluatePairs(sym *symbol) {
	for _, ser := range sym.pairs {
		if v, ok := ser.pair.value(); ok {
			s.advance(ser, v, sym)
		}
	}
	if len(sym.pairedBy) == 0 {
		return
	}
	s.tail = s.tail[:0] // from here on it names sym
	for _, ser := range sym.pairedBy {
		if v, ok := ser.pair.value(); ok {
			s.advance(ser, v, sym)
		}
	}
}
