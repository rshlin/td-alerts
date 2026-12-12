// Package app connects the parts of the engine.
//
// The goroutine of every Ingest call reads, decodes and routes ticks to the shards.
// Each shard goroutine evaluates rules and hands firings to the one sequencer
// goroutine, which appends them to the journal. All hand-overs block when the
// receiver is behind, so nothing is dropped and the feed slows down instead.
package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

const (
	queueDepth    = 16 // batches and commands waiting per shard
	firingBatches = 8  // per shard, including the one it fills
	firingBytes   = 512
)

// ErrStopped is returned by calls that the engine's shutdown has overtaken.
var ErrStopped = errors.New("the engine has stopped")

var errRefused = errors.New("refused by a shard")

type Deps struct {
	Journal    ports.Journal
	Store      ports.RuleStore // only read, when Run starts
	NewDecoder func() ports.Decoder
	Renderer   domain.Renderer
}

type Engine struct {
	settings   Settings
	journal    ports.Journal
	store      ports.RuleStore
	newDecoder func() ports.Decoder
	shards     []*shard
	firings    chan *domain.FiringBatch

	ready   chan struct{} // closed when the stored rules are in effect
	stopped context.Context
	stop    context.CancelFunc
	callers sync.WaitGroup // those who send to the shards; see enter

	mu         sync.Mutex
	stopping   bool // no more callers
	rules      map[string]ruleKey
	dispatched chan struct{} // closed when the latest command is in all its shards

	_            [cacheLine]byte
	malformed    atomic.Uint64
	lastBadInput atomic.Int64
	_            [cacheLine]byte
	blockedNS    atomic.Int64
	_            [cacheLine]byte
	latency      sharedHDR
}

// ruleKey is what the engine knows of a live rule.
type ruleKey struct{ owner, symbol string }

func NewEngine(s Settings, d Deps) *Engine {
	e := &Engine{
		settings:   s,
		journal:    d.Journal,
		store:      d.Store,
		newDecoder: d.NewDecoder,
		// It has room for all batches, so sending never blocks: a shard waits for
		// the sequencer only when it takes an empty batch from free.
		firings:    make(chan *domain.FiringBatch, s.Shards*firingBatches),
		ready:      make(chan struct{}),
		rules:      map[string]ruleKey{},
		dispatched: make(chan struct{}),
	}
	close(e.dispatched)
	e.stopped, e.stop = context.WithCancel(context.Background())
	for i := range s.Shards {
		e.shards = append(e.shards, newShard(i, s, d.Renderer, e.firings))
	}
	return e
}

// Run loads the stored rules and works until ctx is done. It returns when the
// callers of Ingest have returned and all their firings are in the journal. Call it
// once.
func (e *Engine) Run(ctx context.Context) error {
	var shards, sequencer sync.WaitGroup
	sequencer.Go(e.sequence)
	for _, s := range e.shards {
		shards.Go(s.run)
	}
	err := e.load(ctx)
	if err == nil {
		close(e.ready)
		<-ctx.Done()
	}

	e.mu.Lock()
	e.stopping = true
	e.mu.Unlock()
	e.stop()
	e.callers.Wait()
	for _, s := range e.shards {
		close(s.in)
	}
	shards.Wait()
	close(e.firings)
	sequencer.Wait()
	return err
}

func (e *Engine) load(ctx context.Context) error {
	rules, err := e.store.List(ctx, "")
	if err == nil {
		_, err = e.create(ctx, rules)
	}
	if err != nil {
		return fmt.Errorf("load the stored rules: %w", err)
	}
	return nil
}

func (e *Engine) waitReady(ctx context.Context) error {
	select {
	case <-e.ready:
		return nil
	case <-e.stopped.Done():
		return ErrStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

// enter makes Run keep the shards going until callers.Done is called.
func (e *Engine) enter() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.enterLocked()
}

func (e *Engine) enterLocked() error {
	if e.stopping {
		return ErrStopped
	}
	e.callers.Add(1)
	return nil
}

// CreateRules adds rules or replaces those with the same ID, and returns one ack per
// rule, in any order. Either all rules are accepted or none. If ctx ends while the
// shards are busy, the rules take effect later.
func (e *Engine) CreateRules(ctx context.Context, rules []*domain.Rule) ([]domain.RuleAck, error) {
	if err := e.waitReady(ctx); err != nil {
		return nil, err
	}
	return e.create(ctx, rules)
}

func (e *Engine) create(ctx context.Context, rules []*domain.Rule) ([]domain.RuleAck, error) {
	// These checks, with the one on the symbol below, cover the known reasons for a
	// shard to refuse an add. Undoing one is worse: it also removes updated rules.
	ids := make(map[string]bool, len(rules))
	for _, r := range rules {
		if ids[r.ID] {
			return nil, fmt.Errorf("rule %s: given twice", r.ID)
		}
		ids[r.ID] = true
		if _, err := domain.NewSeries(r.Series); err != nil {
			return nil, fmt.Errorf("rule %s: %w", r.ID, err)
		}
	}
	cmds := make([]*domain.Command, len(e.shards))
	for _, given := range rules {
		r := *given // a shard reads the rule for as long as it lives
		r.OwnerIdx = e.journal.Owner(r.Owner)
		for i, to := shardsOf(r.Symbol, len(cmds)); i < to; i++ {
			if cmds[i] == nil {
				cmds[i] = &domain.Command{Kind: domain.CmdAdd}
			}
			cmds[i].Rules = append(cmds[i].Rules, &r)
		}
	}

	e.mu.Lock()
	for _, r := range rules {
		if live, ok := e.rules[r.ID]; ok && live.symbol != r.Symbol {
			e.mu.Unlock()
			return nil, fmt.Errorf("rule %s: the symbol cannot change from %s to %s", r.ID, live.symbol, r.Symbol)
		}
	}
	replies, err := e.dispatchLocked(cmds)
	if err == nil {
		for _, r := range rules {
			e.rules[r.ID] = ruleKey{r.Owner, r.Symbol}
		}
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	acks, err := e.wait(ctx, replies)
	if errors.Is(err, errRefused) {
		return nil, errors.Join(err, e.undo(ctx, rules))
	}
	return acks, err
}

// undo removes rules, which some shards have applied and others not.
func (e *Engine) undo(ctx context.Context, rules []*domain.Rule) error {
	symbols := make(map[string]string, len(rules))
	for _, r := range rules {
		symbols[r.ID] = r.Symbol
	}
	e.mu.Lock()
	replies, err := e.deleteLocked(symbols)
	e.mu.Unlock()
	if err == nil {
		_, err = e.wait(ctx, replies)
	}
	return err
}

// deleteLocked deletes rules, given as ID -> symbol. The caller holds e.mu.
func (e *Engine) deleteLocked(symbols map[string]string) (replies, error) {
	cmds := make([]*domain.Command, len(e.shards))
	for id, symbol := range symbols {
		for i, to := shardsOf(symbol, len(cmds)); i < to; i++ {
			if cmds[i] == nil {
				cmds[i] = &domain.Command{Kind: domain.CmdDelete}
			}
			cmds[i].RuleIDs = append(cmds[i].RuleIDs, id)
		}
	}
	r, err := e.dispatchLocked(cmds)
	if err == nil {
		for id := range symbols {
			delete(e.rules, id)
		}
	}
	return r, err
}

// DeleteRule returns ports.ErrRuleNotFound if owner has no rule with the ID. If ctx
// ends while the shards are busy, the deletion takes effect later.
func (e *Engine) DeleteRule(ctx context.Context, owner, id string) error {
	_, err := e.deleteRule(ctx, owner, id)
	return err
}

// deleteRule returns the ack, which names the last tick the rule could fire on.
func (e *Engine) deleteRule(ctx context.Context, owner, id string) (domain.RuleAck, error) {
	if err := e.waitReady(ctx); err != nil {
		return domain.RuleAck{}, err
	}
	e.mu.Lock()
	live, ok := e.rules[id]
	if !ok || live.owner != owner {
		e.mu.Unlock()
		return domain.RuleAck{}, ports.ErrRuleNotFound
	}
	replies, err := e.deleteLocked(map[string]string{id: live.symbol})
	e.mu.Unlock()
	if err != nil {
		return domain.RuleAck{}, err
	}
	acks, err := e.wait(ctx, replies)
	if err != nil {
		return domain.RuleAck{}, err
	}
	if len(acks) == 0 { // refused after the caller of CreateRules had given up
		return domain.RuleAck{}, ports.ErrRuleNotFound
	}
	return acks[0], nil
}

// replies receives one ack from each of n shards.
type replies struct {
	acks <-chan domain.Ack
	n    int
}

// dispatchLocked sends cmds, indexed by shard, in the background: the shards may be
// busy for long, and once accepted a command must reach all of them. All shards get
// the commands in the order of the calls. The caller holds e.mu.
func (e *Engine) dispatchLocked(cmds []*domain.Command) (replies, error) {
	if err := e.enterLocked(); err != nil {
		return replies{}, err
	}
	acks := make(chan domain.Ack, len(cmds)) // room for all, so no shard ever waits for the caller
	n := 0
	for _, cmd := range cmds {
		if cmd != nil {
			cmd.Reply = acks
			n++
		}
	}
	previous, done := e.dispatched, make(chan struct{})
	e.dispatched = done
	go func() {
		defer e.callers.Done()
		defer close(done)
		<-previous
		for i, cmd := range cmds {
			if cmd != nil {
				e.shards[i].in <- message{cmd: cmd}
			}
		}
	}()
	return replies{acks, n}, nil
}

func (e *Engine) wait(ctx context.Context, r replies) ([]domain.RuleAck, error) {
	acks := make([]domain.Ack, 0, r.n)
	for len(acks) < r.n {
		select {
		case ack := <-r.acks:
			if ack.Err != nil {
				return nil, fmt.Errorf("%w: shard %d: %w", errRefused, ack.Shard, ack.Err)
			}
			acks = append(acks, ack)
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.stopped.Done():
			return nil, ErrStopped
		}
	}
	return merge(acks), nil
}

// sequence gives the firings of all shards one order.
func (e *Engine) sequence() {
	for b := range e.firings {
		e.journal.Append(b, time.Now().UnixNano())
		b.Metas, b.Payload = b.Metas[:0], b.Payload[:0]
		e.shards[b.Shard].free <- b
	}
}

// shard is a domain.Shard with its goroutine, which owns everything but the atomics.
type shard struct {
	in      chan message
	core    *domain.Shard
	firings chan<- *domain.FiringBatch
	free    chan *domain.FiringBatch // has room for all batches of the shard

	_         [cacheLine]byte
	counters  shardCounters
	feedDelay HDR
	_         [cacheLine]byte
}

func newShard(id int, s Settings, renderer domain.Renderer, firings chan<- *domain.FiringBatch) *shard {
	sh := &shard{
		in:      make(chan message, queueDepth),
		firings: firings,
		free:    make(chan *domain.FiringBatch, firingBatches),
	}
	for range firingBatches {
		sh.free <- &domain.FiringBatch{
			Metas:   make([]domain.FiringMeta, 0, s.FiringCap),
			Payload: make([]byte, 0, s.FiringCap*firingBytes),
		}
	}
	sh.core = domain.NewShard(domain.ShardConfig{
		ID: id, Shards: s.Shards, MaxSymbols: s.MaxSymbols, FiringCap: s.FiringCap, Renderer: renderer,
		HistoryTicks: s.HistoryTicks, HistoryBudget: max(1, s.HistoryBudget/s.Shards), // 0 is no limit
	}, sh, <-sh.free)
	return sh
}

// Emit implements domain.FiringSink.
func (s *shard) Emit(full *domain.FiringBatch) (empty *domain.FiringBatch) {
	s.firings <- full
	return <-s.free
}

func (s *shard) run() {
	for m := range s.in {
		if m.cmd != nil {
			ack := s.core.Exec(*m.cmd)
			s.core.Flush()
			s.counters.publish(s.core.Stats())
			m.cmd.Reply <- ack
			continue
		}
		s.core.Apply(m.batch)
		s.core.Flush()
		for i := range m.batch.Ticks {
			t := &m.batch.Ticks[i]
			s.feedDelay.Record(t.Recv - t.TS)
		}
		m.pool.Put(m.batch)
		s.counters.publish(s.core.Stats())
	}
}
