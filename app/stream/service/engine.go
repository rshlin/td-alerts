package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/platform/apperr"
	"td-alerts/app/platform/timefmt"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
)

// EvalPrefix starts the symbols that get ticks only from /eval/ticks. Their
// candles are built on every interval, so a rule created later has history.
const EvalPrefix = "EVAL:"

// FeedTimeKey is the alert value that carries the timestamp of the firing tick
// as the source gave it, in unix milliseconds: for a live symbol the minute the
// price belongs to, while triggered_at is when the tick arrived (ADR 0009).
const FeedTimeKey condition.OperandKey = "feed_time"

const priceKey condition.OperandKey = "price"

// Deps are the injected functions of the engine; nil ones take a default.
type Deps struct {
	// Now gives detected_at; default time.Now.
	Now func() time.Time
	// NewID gives alert ids; default 16 random bytes in hex.
	NewID func() string
	// CorrectionIgnored counts a live correction that changed nothing (its
	// candle is no longer kept, or its interval is not tracked); default none.
	// It runs under the engine lock.
	CorrectionIgnored func()
}

// OrderError reports a tick older than the previous tick of its symbol. Index is
// the position of the tick in the batch given to Apply. It wraps
// domain.ErrOutOfOrder and has the apperr.Invalid kind.
type OrderError struct {
	Index  int
	Symbol string
	TS     time.Time
	Prev   time.Time
}

func (e *OrderError) Error() string {
	return fmt.Sprintf("ticks[%d]: %s timestamp %s is before the previous tick %s",
		e.Index, e.Symbol, timefmt.Milli(e.TS), timefmt.Milli(e.Prev))
}

// Unwrap returns domain.ErrOutOfOrder.
func (e *OrderError) Unwrap() error { return domain.ErrOutOfOrder }

// Engine is the stream engine: candles, indicators and the rules of each symbol,
// in memory behind one mutex. Apply processes ticks and returns the Step to commit;
// Change adds and removes rules (it implements the rules Engine port).
type Engine struct {
	mu      sync.Mutex
	parser  *condition.Parser
	now     func() time.Time
	newID   func() string
	ignored func()
	book    *domain.Book
	syms    map[string]*symState
	rules   map[string]*rule
	// warming holds the live pairs whose indicators are unknown until warm-up
	// merges the API's bars (warm.go).
	warming map[pairKey]*warmState
	warmGen uint64
	warmCh  chan struct{}
	settle  time.Duration
	// evict holds symbols evicted since the last Step; the next Step carries them.
	evict []string
}

type pairKey struct{ symbol, interval string }

// operand is a keyed operand of a stream rule: the price or a local indicator.
type operand struct {
	key    condition.OperandKey
	price  bool
	ind    condition.Indicator
	iv     domain.Interval
	period int
}

type rule struct {
	def   rules.Rule
	cond  *condition.Condition
	ops   []operand
	pairs map[string]*pairState
}

// pairState is the state of a rule on one symbol.
type pairState struct {
	active bool
	// held is the last complete step, kept as the previous step while the
	// current one is incomplete; nil when nothing is held.
	held condition.Frame
}

type keyUse struct {
	op operand
	n  int
}

type symState struct {
	name    string
	sym     *domain.Symbol
	eval    bool
	last    time.Time
	hasLast bool
	price   float64
	// prev is the frame of the previous tick, the previous step of the rules;
	// nil when there is none (new symbol, or forgotten on unsubscribe).
	prev  condition.Frame
	rules []*rule
	keys  map[condition.OperandKey]*keyUse
	ivs   map[string]int
	// resumed is set when the feed subscribed the symbol again (Resume); its
	// next tick checks which pairs the gap crossed an interval boundary of.
	resumed bool
}

// New returns an empty engine. parser must use the same catalog the rules were
// validated with.
func New(cfg Config, parser *condition.Parser, deps Deps) *Engine {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.NewID == nil {
		deps.NewID = randomID
	}
	if deps.CorrectionIgnored == nil {
		deps.CorrectionIgnored = func() {}
	}
	if cfg.WarmupSettle <= 0 {
		cfg.WarmupSettle = DefaultConfig().WarmupSettle
	}
	return &Engine{
		parser:  parser,
		now:     deps.Now,
		newID:   deps.NewID,
		ignored: deps.CorrectionIgnored,
		book:    domain.NewBook(cfg.MaxIdleSymbols),
		syms:    map[string]*symState{},
		rules:   map[string]*rule{},
		warming: map[pairKey]*warmState{},
		warmCh:  make(chan struct{}, 1),
		settle:  cfg.WarmupSettle,
	}
}

func randomID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Apply processes a batch of ticks in order: for each tick it closes candles,
// updates indicators and evaluates the rules of the tick's symbol only. It is
// all or nothing: an EVAL: tick older than the previous tick of its symbol
// (equal is fine) returns an *OrderError and nothing is applied. An evicted
// symbol without rules starts over: it has no previous tick and no order floor.
//
// A live tick is never out of order (ADR 0009). One whose minute is older than
// the minute of its symbol's last tick is a correction: it sets the close of
// that closed candle (see domain.Symbol.Correct), and the indicators of the
// corrected series are recomputed from the kept bars. A correction is not a
// price moment: no rule is evaluated, and active, held and the last tick stay;
// the previous step's indicator values are corrected too, so the correction
// alone cannot make a crossing. A correction that changes nothing is counted by
// Deps.CorrectionIgnored. A live tick older than the last one within the same
// minute is the minute's newest price and is applied at the last tick's time.
//
// The returned Step holds the alerts, the rule states whose active flag or held
// step changed, the last tick of every symbol touched, the candles closed in the
// batch and the corrected ones followed by the open candle of every series
// touched (store them upserted by start), and the evicted symbols whose stored
// tick and bars go. The caller commits it.
func (e *Engine) Apply(_ context.Context, ticks []domain.Tick) (domain.Step, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.checkOrder(ticks); err != nil {
		return domain.Step{}, err
	}
	b := newStepBuilder()
	for _, t := range ticks {
		if s, ok := e.correction(t); ok {
			e.correct(s, t, b)
			continue
		}
		if err := e.apply(t, b); err != nil {
			// checkOrder accepted the batch, so this is a broken invariant; the
			// caller treats memory as ahead of the disk.
			return domain.Step{}, err
		}
	}
	return b.build(e), nil
}

func (e *Engine) checkOrder(ticks []domain.Tick) error {
	last := map[string]time.Time{}
	for i, t := range ticks {
		if !strings.HasPrefix(t.Symbol, EvalPrefix) {
			continue
		}
		prev, ok := last[t.Symbol]
		if !ok {
			if s, known := e.syms[t.Symbol]; known && s.hasLast {
				prev, ok = s.last, true
			}
		}
		if ok && t.TS.Before(prev) {
			return apperr.Errorf(apperr.Invalid, "%w", &OrderError{Index: i, Symbol: t.Symbol, TS: t.TS, Prev: prev})
		}
		last[t.Symbol] = t.TS
	}
	return nil
}

func (e *Engine) apply(t domain.Tick, b *stepBuilder) error {
	s := e.symbol(t.Symbol, false, time.Time{})
	at := t
	if !s.eval && s.hasLast && t.TS.Before(s.last) {
		// Same minute as the last tick (an older one is a correction): the
		// newest price of the minute, kept at the last tick's time.
		at.TS = s.last
	}
	e.gapCrossed(s, at.TS)
	closed, err := s.sym.Apply(at)
	if err != nil {
		return fmt.Errorf("apply tick of %s at %s: %w", t.Symbol, timefmt.Milli(t.TS), err)
	}
	e.firstTick(s, at.TS)
	for _, c := range closed {
		b.bars = append(b.bars, pendingBar{owner: s, candle: c})
	}
	s.last, s.hasLast, s.price = at.TS, true, t.Price
	b.touch(s.name)

	cur := e.frame(s)
	for _, r := range s.rules {
		e.evaluate(r, s, cur, t, b)
	}
	s.prev = cur
	return nil
}

// correction returns the symbol of t when t is a live correction: its minute is
// older than the minute of the symbol's last tick.
func (e *Engine) correction(t domain.Tick) (*symState, bool) {
	if strings.HasPrefix(t.Symbol, EvalPrefix) {
		return nil, false
	}
	s, ok := e.syms[t.Symbol]
	if !ok || !s.hasLast || !domain.Min1.Start(t.TS).Before(domain.Min1.Start(s.last)) {
		return nil, false
	}
	return s, true
}

// correct applies a live correction: it sets the close of the candles that the
// tick's minute ends, recomputes the indicators of their series from the kept
// bars and puts the candles in the Step. The previous step's values of those
// indicators are corrected as well, so the next tick compares corrected values
// on both sides; unknown ones (warming) stay unknown.
func (e *Engine) correct(s *symState, t domain.Tick, b *stepBuilder) {
	corrected := s.sym.Correct(t)
	if len(corrected) == 0 {
		e.ignored()
		return
	}
	for _, c := range corrected {
		b.bars = append(b.bars, pendingBar{owner: s, candle: c})
		iv, _ := domain.ParseInterval(c.Interval)
		ser, _ := s.sym.Series(iv)
		for _, u := range s.keys {
			if u.op.iv.Name != iv.Name {
				continue
			}
			e.attach(ser, u.op)
			if v, ok := s.prev[u.op.key]; ok && v.State != condition.Unknown {
				s.prev[u.op.key] = e.computed(s, u.op)
			}
		}
	}
}

// frame returns the current values of every operand the symbol's rules read.
func (e *Engine) frame(s *symState) condition.Frame {
	f := make(condition.Frame, len(s.keys)+1)
	f[priceKey] = condition.Of(s.price)
	for k, u := range s.keys {
		f[k] = e.value(s, u.op)
	}
	return f
}

// value is the operand on the symbol now: unknown while its pair warms up,
// absent while the indicator has no value.
func (e *Engine) value(s *symState, op operand) condition.Value {
	if _, warming := e.warming[pairKey{s.name, op.iv.Name}]; warming && !op.price {
		return condition.Value{}
	}
	return e.computed(s, op)
}

// computed is the operand from the kept bars, whether or not its pair warms up.
func (e *Engine) computed(s *symState, op operand) condition.Value {
	if op.price {
		return condition.Of(s.price)
	}
	ser, ok := s.sym.Series(op.iv)
	if !ok {
		return condition.None()
	}
	ind, ok := ser.Indicator(string(op.key))
	if !ok {
		return condition.None()
	}
	v, ok := ind.Value(op.ind.Output)
	if !ok {
		return condition.None()
	}
	return condition.Of(v)
}

// evaluate checks one rule on one symbol's tick. A step is complete when every
// operand is present or absent. While the step is incomplete the rule compares
// against its held step: the last complete one, taken from the symbol's previous
// tick when warm-up starts. The first complete step clears it.
func (e *Engine) evaluate(r *rule, s *symState, cur condition.Frame, t domain.Tick, b *stepBuilder) {
	ps := r.pairs[s.name]
	wasActive, wasHeld := ps.active, ps.held != nil
	complete := r.complete(cur)
	if !complete && ps.held == nil && s.prev != nil && r.complete(s.prev) {
		ps.held = r.restrict(s.prev)
	}
	prev := s.prev
	if ps.held != nil {
		prev = ps.held
	}
	switch r.cond.Eval(prev, cur) {
	case condition.True:
		if !ps.active {
			ps.active = true
			b.alerts = append(b.alerts, e.alert(r, s.name, cur, t))
		}
	case condition.False:
		ps.active = false
	case condition.Undecided:
		// Neither fires nor rearms.
	}
	if complete {
		ps.held = nil
	}
	if ps.active != wasActive || (ps.held != nil) != wasHeld {
		b.state(rules.RuleState{RuleID: r.def.ID, Symbol: s.name, Active: ps.active, Held: cloneFrame(ps.held)})
	}
}

func (r *rule) complete(f condition.Frame) bool {
	for _, op := range r.ops {
		if f[op.key].State == condition.Unknown {
			return false
		}
	}
	return true
}

func (r *rule) restrict(f condition.Frame) condition.Frame {
	out := make(condition.Frame, len(r.ops))
	for _, op := range r.ops {
		out[op.key] = f[op.key]
	}
	return out
}

func (e *Engine) alert(r *rule, symbol string, cur condition.Frame, t domain.Tick) alerts.Alert {
	values := make(map[condition.OperandKey]float64, len(r.ops)+1)
	for _, op := range r.ops {
		if v := cur[op.key]; v.State == condition.Present {
			values[op.key] = v.Number
		}
	}
	values[FeedTimeKey] = float64(t.TS.UnixMilli())
	// A live price's moment is its arrival; the feed stamps only its minute
	// (ADR 0009). EVAL: time is the tick timestamp (README "Eval ticks").
	triggered := t.TS
	if !strings.HasPrefix(symbol, EvalPrefix) && !t.ReceivedAt.IsZero() {
		triggered = t.ReceivedAt
	}
	return alerts.Alert{
		ID:          e.newID(),
		UserID:      r.def.UserID,
		RuleID:      r.def.ID,
		Symbol:      symbol,
		TriggeredAt: triggered,
		DetectedAt:  e.now(),
		Values:      values,
	}
}

// Change creates or deletes a rule: under the engine lock it calls persist and,
// only when persist succeeds, changes the index. A stream rule is evaluated from
// the next tick of its symbols; a daily rule is only persisted. It implements the
// rules service Engine port.
func (e *Engine) Change(ctx context.Context, change rules.Change, persist func(context.Context) error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch change.Kind {
	case rules.ChangeCreate:
		if _, exists := e.rules[change.Rule.ID]; exists {
			return apperr.Errorf(apperr.Invalid, "rule %s already exists", change.Rule.ID)
		}
		r, err := e.compile(change.Rule)
		if err != nil {
			return err
		}
		if err := persist(ctx); err != nil {
			return err
		}
		if r != nil {
			e.add(r)
		}
	case rules.ChangeDelete:
		if err := persist(ctx); err != nil {
			return err
		}
		if r, ok := e.rules[change.Rule.ID]; ok {
			e.remove(r)
		}
	default:
		return apperr.Errorf(apperr.Invalid, "unknown rule change kind %d", change.Kind)
	}
	return nil
}

// compile parses a rule; it returns nil for a rule that is not a stream rule.
func (e *Engine) compile(def rules.Rule) (*rule, error) {
	cond, err := e.parser.Parse(def.Condition)
	if err != nil {
		return nil, apperr.Errorf(apperr.Invalid, "rule %s: %w", def.ID, err)
	}
	if cond.Class() != condition.ClassStream {
		return nil, nil
	}
	r := &rule{def: def, cond: cond, pairs: map[string]*pairState{}}
	for _, key := range cond.Operands() {
		desc, err := e.parser.ParseKey(key)
		if err != nil {
			return nil, apperr.Errorf(apperr.Invalid, "rule %s: %w", def.ID, err)
		}
		op := operand{key: key}
		switch desc.Kind {
		case condition.KindPrice:
			op.price = true
		case condition.KindIndicator:
			iv, ok := domain.ParseInterval(desc.Indicator.Interval)
			if !ok {
				return nil, apperr.Errorf(apperr.Invalid, "rule %s: %s is not a stream interval", def.ID, desc.Indicator.Interval)
			}
			if _, err := indicator.New(desc.Indicator.Name, desc.Indicator.Params); err != nil {
				return nil, apperr.Errorf(apperr.Invalid, "rule %s: %w", def.ID, err)
			}
			op.ind, op.iv, op.period = desc.Indicator, iv, period(desc.Indicator)
		default:
			return nil, apperr.Errorf(apperr.Invalid, "rule %s: %s is not a stream operand", def.ID, key)
		}
		r.ops = append(r.ops, op)
	}
	return r, nil
}

// period is the largest look-back of an indicator, which sizes the retention.
func period(ind condition.Indicator) int {
	num := func(k string) int { f, _ := ind.Params[k].(float64); return int(f) }
	p := 0
	for k := range ind.Params {
		if strings.HasSuffix(k, "_period") {
			p = max(p, num(k))
		}
	}
	if ind.Name == "macd" {
		p = max(p, num("slow_period")+num("signal_period"))
	}
	return p
}

// add indexes a compiled rule on its symbols. A symbol that has a previous tick
// gets the rule's operands on it, so the rule's first tick compares against it.
func (e *Engine) add(r *rule) {
	e.rules[r.def.ID] = r
	for _, name := range r.def.Symbols {
		s := e.symbol(name, true, time.Time{})
		r.pairs[name] = &pairState{}
		s.rules = append(s.rules, r)
		for _, op := range r.ops {
			e.use(s, op)
		}
		if s.prev != nil {
			for _, op := range r.ops {
				if _, ok := s.prev[op.key]; !ok {
					s.prev[op.key] = e.value(s, op)
				}
			}
		}
	}
}

func (e *Engine) remove(r *rule) {
	delete(e.rules, r.def.ID)
	for _, name := range r.def.Symbols {
		s, ok := e.syms[name]
		if !ok {
			continue
		}
		s.rules = slices.DeleteFunc(s.rules, func(x *rule) bool { return x == r })
		for _, op := range r.ops {
			e.unuse(s, op)
		}
		e.evicted(e.book.Unpin(name))
	}
}

// use counts an operand on a symbol and attaches its indicator on first use.
func (e *Engine) use(s *symState, op operand) {
	if op.price {
		return
	}
	if u, ok := s.keys[op.key]; ok {
		u.n++
		return
	}
	s.keys[op.key] = &keyUse{op: op, n: 1}
	if s.ivs[op.iv.Name]++; s.ivs[op.iv.Name] == 1 && !s.eval {
		// A live pair has no history yet (new rule) or a gap since the stored
		// bars (restart): it is unknown until warm-up merges the API's bars.
		e.startWarming(pairKey{s.name, op.iv.Name})
	}
	e.attach(s.sym.Track(op.iv), op)
}

func (e *Engine) attach(ser *domain.Series, op operand) {
	ind, err := indicator.New(op.ind.Name, op.ind.Params)
	if err != nil {
		// compile built the same indicator already.
		return
	}
	ser.Attach(string(op.key), ind, op.period)
}

func (e *Engine) unuse(s *symState, op operand) {
	u, ok := s.keys[op.key]
	if !ok {
		return
	}
	if u.n--; u.n > 0 {
		return
	}
	delete(s.keys, op.key)
	if ser, ok := s.sym.Series(op.iv); ok {
		ser.Detach(string(op.key))
	}
	if s.ivs[op.iv.Name]--; s.ivs[op.iv.Name] <= 0 {
		delete(s.ivs, op.iv.Name)
		if !s.eval {
			s.sym.Untrack(op.iv)
			e.stopWarming(pairKey{s.name, op.iv.Name})
		}
	}
}

// symbol returns the state of a symbol, creating it when new; pin adds a rule.
// last is the stored last tick of a restored symbol (zero for none).
func (e *Engine) symbol(name string, pin bool, last time.Time) *symState {
	var sym *domain.Symbol
	var evicted []string
	if pin {
		sym, evicted = e.book.Pin(name, last)
	} else {
		sym, evicted = e.book.Get(name, last)
	}
	e.evicted(evicted)
	if s, ok := e.syms[name]; ok && s.sym == sym {
		return s
	}
	s := &symState{
		name: name, sym: sym, eval: strings.HasPrefix(name, EvalPrefix),
		keys: map[condition.OperandKey]*keyUse{}, ivs: map[string]int{},
	}
	if s.eval {
		for _, iv := range domain.Intervals() {
			sym.Track(iv)
		}
	}
	e.syms[name] = s
	return s
}

func (e *Engine) evicted(names []string) {
	for _, n := range names {
		delete(e.syms, n)
		e.evict = append(e.evict, n)
	}
}

// Forget erases the previous tick of the symbols, for example live symbols on
// unsubscribe, so that their next tick has no previous step and no crossing is
// computed across the gap. Candles and held steps of rules stay. The returned
// Step lists the symbols in Forget (and carries pending evictions); the caller
// commits it.
func (e *Engine) Forget(symbols []string) domain.Step {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range symbols {
		if s, ok := e.syms[n]; ok {
			s.prev = nil
		}
	}
	return domain.Step{Evict: e.drainEvict(), Forget: unique(symbols)}
}

// drainEvict returns the symbols evicted since the last Step and clears the list.
func (e *Engine) drainEvict() []string {
	out := unique(e.evict)
	e.evict = nil
	return out
}

func unique(names []string) []string {
	var out []string
	for _, n := range names {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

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

// Wanted returns the live (not EVAL:) symbols that have stream rules, with the
// number of rules on each: the desired WebSocket subscriptions.
func (e *Engine) Wanted() map[string]int {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]int{}
	for name, s := range e.syms {
		if !s.eval && len(s.rules) > 0 {
			out[name] = len(s.rules)
		}
	}
	return out
}

func cloneFrame(f condition.Frame) condition.Frame {
	if f == nil {
		return nil
	}
	out := make(condition.Frame, len(f))
	for k, v := range f {
		out[k] = v
	}
	return out
}

// stepBuilder collects what one Apply changed.
type stepBuilder struct {
	alerts   []alerts.Alert
	states   []rules.RuleState
	stateIdx map[[2]string]int
	touched  []string
	seen     map[string]bool
	bars     []pendingBar
}

// pendingBar is a closed candle with the symbol state that built it, so a
// symbol evicted and recreated in one batch does not mix its two histories.
type pendingBar struct {
	owner  *symState
	candle domain.Candle
}

func newStepBuilder() *stepBuilder {
	return &stepBuilder{stateIdx: map[[2]string]int{}, seen: map[string]bool{}}
}

// state records the latest state of a (rule, symbol); one entry per pair.
func (b *stepBuilder) state(st rules.RuleState) {
	k := [2]string{st.RuleID, st.Symbol}
	if i, ok := b.stateIdx[k]; ok {
		b.states[i] = st
		return
	}
	b.stateIdx[k] = len(b.states)
	b.states = append(b.states, st)
}

func (b *stepBuilder) touch(name string) {
	if !b.seen[name] {
		b.seen[name] = true
		b.touched = append(b.touched, name)
	}
}

func (b *stepBuilder) build(e *Engine) domain.Step {
	step := domain.Step{Evict: e.drainEvict(), Alerts: b.alerts, RuleStates: b.states}
	for _, n := range b.touched {
		if s, ok := e.syms[n]; ok {
			step.Symbols = append(step.Symbols, domain.SymbolState{Symbol: n, LastTick: s.last, LastPrice: s.price})
		}
	}
	for _, p := range b.bars {
		if e.syms[p.candle.Symbol] == p.owner {
			step.Bars = append(step.Bars, p.candle)
		}
	}
	// The open candles go last, so a store that upserts by start keeps them; a
	// restart then continues them instead of losing their ticks.
	for _, n := range b.touched {
		s, ok := e.syms[n]
		if !ok {
			continue
		}
		for _, iv := range domain.Intervals() {
			if ser, ok := s.sym.Series(iv); ok {
				if bar, open := ser.Open(); open {
					step.Bars = append(step.Bars, domain.Candle{Symbol: n, Interval: iv.Name, Bar: bar})
				}
			}
		}
	}
	return step
}
