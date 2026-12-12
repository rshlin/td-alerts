// Package app connects the parts of the engine.
//
// The goroutine of every Ingest call reads, decodes and routes ticks to the shards.
// Each shard evaluates rules and hands firings to the one sequencer, which appends them
// to the journal. All hand-overs block when the receiver is behind, so nothing is dropped
// and the feed slows down instead. The shards and the sequencer have goroutines, but a
// small piece of work is done by the goroutine that hands it over: see workQueue.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
var ErrStopped = fmt.Errorf("%w: the engine has stopped", ports.ErrUnavailable)

var errBusy = fmt.Errorf("%w: too many rule changes are waiting for the shards", ports.ErrUnavailable)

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
	placement  placement
	sequencer  *workQueue[*domain.FiringBatch]

	ready   chan struct{} // closed when the stored rules are in effect
	stopped context.Context
	stop    context.CancelFunc
	callers sync.WaitGroup // those who send to the shards; see enter
	pending chan struct{}  // holds one element per unfinished CreateRules or DeleteRule

	mu            sync.Mutex
	stopping      bool // no more callers
	rules         map[string]ruleKey
	generation    uint64        // of the latest add
	dispatched    chan struct{} // closed when the latest command is in all its shards
	subscriptions subscriptions

	_            [cacheLine]byte
	malformed    atomic.Uint64
	other        atomic.Uint64
	malformedLog malformedLog
	_            [cacheLine]byte
	blockedNS    atomic.Int64
	_            [cacheLine]byte
	latency      sharedHDR
	feed         feedCounters
}

// ruleKey is what the engine knows of a live rule.
type ruleKey struct {
	owner, symbol string
	generation    uint64
	subscription  *subscription // nil = none
}

func NewEngine(s Settings, d Deps) *Engine {
	e := &Engine{
		settings:      s,
		journal:       d.Journal,
		store:         d.Store,
		newDecoder:    d.NewDecoder,
		ready:         make(chan struct{}),
		pending:       make(chan struct{}, s.MaxPending),
		rules:         map[string]ruleKey{},
		dispatched:    make(chan struct{}),
		subscriptions: subscriptions{rules: map[subscription]int{}},
	}
	e.placement.shards, e.placement.byHash = s.Shards, s.ShardBy == "hash"
	// It has room for all batches, so put never blocks: a shard waits for the sequencer only
	// when it takes an empty batch from free.
	e.sequencer = newWorkQueue(s.Shards*firingBatches, e.appendFirings)
	e.feed.init(&s)
	close(e.dispatched)
	e.stopped, e.stop = context.WithCancel(context.Background())
	warnRefused := sync.OnceFunc(func() {
		slog.Warn("wildcard rules do not evaluate all symbols: MAX_WILDCARD_SLOTS is reached", "limit", s.MaxWildcardSlots)
	})
	for i := range s.Shards {
		sh := newShard(i, s, d.Renderer, e.sequencer)
		sh.warnRefused = warnRefused
		e.shards = append(e.shards, sh)
	}
	return e
}

// Run loads the stored rules and works until ctx is done. It returns when the
// callers of Ingest have returned and all their firings are in the journal. Call it
// once.
func (e *Engine) Run(ctx context.Context) error {
	var shards, sequencer sync.WaitGroup
	sequencer.Go(e.sequencer.run)
	for _, s := range e.shards {
		shards.Go(s.queue.run)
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
		s.queue.close()
	}
	shards.Wait()
	e.sequencer.close()
	sequencer.Wait()
	return err
}

func (e *Engine) load(ctx context.Context) error {
	rules, err := e.store.List(ctx, "")
	if err == nil {
		var finish func() ([]domain.RuleAck, error)
		if finish, err = e.create(rules); err == nil {
			_, err = await(ctx, finish)
		}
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

// admit waits until changes are possible and counts the caller's change as pending until
// release is called.
func (e *Engine) admit(ctx context.Context) error {
	select {
	case e.pending <- struct{}{}:
	default:
		return errBusy
	}
	if err := e.waitReady(ctx); err != nil {
		e.release()
		return err
	}
	return nil
}

func (e *Engine) release() { <-e.pending }

// await returns the result of finish, which goes on in the background if ctx ends first.
func await(ctx context.Context, finish func() ([]domain.RuleAck, error)) ([]domain.RuleAck, error) {
	done := make(chan struct{})
	var result []domain.RuleAck
	var failure error
	go func() {
		defer close(done)
		result, failure = finish()
	}()
	select {
	case <-done:
		return result, failure
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Ready waits until the stored rules are loaded. It returns an error that wraps
// ports.ErrUnavailable if a change would be refused now.
func (e *Engine) Ready(ctx context.Context) error {
	if err := e.admit(ctx); err != nil {
		return err
	}
	e.release()
	return nil
}

// CreateRules adds rules or replaces those with the same ID, and returns one ack per
// rule, in any order. Either all rules are accepted or none. If ctx ends while the
// shards are busy, the rules take effect later.
func (e *Engine) CreateRules(ctx context.Context, rules []*domain.Rule) ([]domain.RuleAck, error) {
	if err := e.admit(ctx); err != nil {
		return nil, err
	}
	finish, err := e.create(rules)
	if err != nil {
		e.release()
		return nil, err
	}
	return await(ctx, func() ([]domain.RuleAck, error) {
		defer e.release()
		return finish()
	})
}

// create sends rules to the shards. finish waits for the acks and undoes the add if a
// shard has refused it; it must be called.
func (e *Engine) create(rules []*domain.Rule) (finish func() ([]domain.RuleAck, error), err error) {
	// These checks, with the one on the symbol below, cover the known reasons for a
	// shard to refuse an add. Undoing one is worse: it also removes updated rules.
	ids := make(map[string]bool, len(rules))
	for _, r := range rules {
		if ids[r.ID] {
			return nil, fmt.Errorf("rule %s: given twice", r.ID)
		}
		ids[r.ID] = true
		if !r.Mode.Known() {
			return nil, fmt.Errorf("rule %s: mode %d is not implemented", r.ID, r.Mode)
		}
		if domain.RearmNames.Of(r.Rearm) == "" || r.Pair != nil && domain.OpNames.Of(r.Pair.Op) == "" {
			return nil, fmt.Errorf("rule %s: its rearm or its pair.op is not implemented", r.ID)
		}
		for spec := range r.AllSeries() {
			if _, err := domain.NewSeries(spec); err != nil {
				return nil, fmt.Errorf("rule %s: %w", r.ID, err)
			}
		}
	}
	cmds := make([]*domain.Command, len(e.shards))
	for _, given := range rules {
		r := *given // a shard reads the rule for as long as it lives
		r.OwnerIdx = e.journal.Owner(r.Owner)
		for i, to := e.placement.ofRules(r.Symbol); i < to; i++ {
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
	e.generation++
	generation := e.generation
	var needed, replaced []subscription // the latter by rules that this add updates
	keys := make([]ruleKey, len(rules))
	for i, r := range rules {
		keys[i] = ruleKey{owner: r.Owner, symbol: r.Symbol, generation: generation}
		if sub, ok := subscriptionOf(r, &e.placement); ok {
			keys[i].subscription = &sub
			needed = append(needed, sub)
		}
		if old := e.rules[r.ID].subscription; old != nil {
			replaced = append(replaced, *old)
		}
	}
	e.subscriptions.add(needed)
	replies, err := e.dispatchLocked(cmds)
	if err == nil {
		for i, r := range rules {
			e.rules[r.ID] = keys[i]
		}
	} else {
		e.subscriptions.remove(needed)
	}
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return func() ([]domain.RuleAck, error) {
		defer e.unsubscribe(replaced)
		acks, err := replies.wait()
		if err != nil {
			return nil, errors.Join(err, e.undo(rules, generation))
		}
		return acks, nil
	}, nil
}

func (e *Engine) unsubscribe(subs []subscription) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.subscriptions.remove(subs)
}

// undo removes the rules of one add, which some shards have applied and others not. It
// leaves out those that have been replaced since.
func (e *Engine) undo(rules []*domain.Rule, generation uint64) error {
	symbols := make(map[string]string, len(rules))
	e.mu.Lock()
	for _, r := range rules {
		if e.rules[r.ID].generation == generation {
			symbols[r.ID] = r.Symbol
		}
	}
	finish, err := e.deleteLocked(symbols)
	e.mu.Unlock()
	if err == nil {
		_, err = finish()
	}
	return err
}

// deleteLocked deletes rules, given as ID -> symbol. The caller holds e.mu. finish waits
// for the acks without e.mu; it must be called.
func (e *Engine) deleteLocked(symbols map[string]string) (finish func() ([]domain.RuleAck, error), err error) {
	cmds := make([]*domain.Command, len(e.shards))
	for id, symbol := range symbols {
		for i, to := e.placement.ofRules(symbol); i < to; i++ {
			if cmds[i] == nil {
				cmds[i] = &domain.Command{Kind: domain.CmdDelete}
			}
			cmds[i].RuleIDs = append(cmds[i].RuleIDs, id)
		}
	}
	replies, err := e.dispatchLocked(cmds)
	if err != nil {
		return nil, err
	}
	var unneeded []subscription
	for id := range symbols {
		if sub := e.rules[id].subscription; sub != nil {
			unneeded = append(unneeded, *sub)
		}
		delete(e.rules, id)
	}
	return func() ([]domain.RuleAck, error) {
		defer e.unsubscribe(unneeded)
		return replies.wait()
	}, nil
}

// DeleteRule returns the ack, which names the last tick the rule could fire on, or
// ports.ErrRuleNotFound if owner has no rule with the ID. If ctx ends while the shards
// are busy, the deletion takes effect later, but the rule is already unknown here.
func (e *Engine) DeleteRule(ctx context.Context, owner, id string) (domain.RuleAck, error) {
	if err := e.admit(ctx); err != nil {
		return domain.RuleAck{}, err
	}
	e.mu.Lock()
	live, ok := e.rules[id]
	if !ok || live.owner != owner {
		e.mu.Unlock()
		e.release()
		return domain.RuleAck{}, ports.ErrRuleNotFound
	}
	finish, err := e.deleteLocked(map[string]string{id: live.symbol})
	e.mu.Unlock()
	if err != nil {
		e.release()
		return domain.RuleAck{}, err
	}
	acks, err := await(ctx, func() ([]domain.RuleAck, error) {
		defer e.release()
		return finish()
	})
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
				e.shards[i].queue.put(message{cmd: cmd}, false)
			}
		}
	}()
	return replies{acks, n}, nil
}

// wait always ends when the shards move on: Run lets them finish every command.
func (r replies) wait() ([]domain.RuleAck, error) {
	acks := make([]domain.Ack, 0, r.n)
	for range r.n {
		ack := <-r.acks
		if ack.Err != nil {
			return nil, fmt.Errorf("shard %d: %w", ack.Shard, ack.Err)
		}
		acks = append(acks, ack)
	}
	return merge(acks), nil
}

// appendFirings is the work of the sequencer, which gives the firings of all shards one
// order.
func (e *Engine) appendFirings(b *domain.FiringBatch) {
	e.journal.Append(b, time.Now().UnixNano())
	b.Metas, b.Payload = b.Metas[:0], b.Payload[:0]
	e.shards[b.Shard].free <- b
}

// shard is a domain.Shard with its queue. Everything but the atomics belongs to whoever
// processes the queue.
type shard struct {
	queue       *workQueue[message]
	core        *domain.Shard
	sequencer   *workQueue[*domain.FiringBatch]
	free        chan *domain.FiringBatch // has room for all batches of the shard
	inlineLimit int

	warnRefused func() // warns once for all shards
	outliers    uint64 // TimeOutliers as of the latest publish
	warnOutlier limit

	_         [cacheLine]byte
	counters  shardCounters
	feedDelay HDR
	_         [cacheLine]byte
}

func newShard(id int, s Settings, renderer domain.Renderer, sequencer *workQueue[*domain.FiringBatch]) *shard {
	sh := &shard{
		sequencer:   sequencer,
		free:        make(chan *domain.FiringBatch, firingBatches),
		inlineLimit: s.InlineLimit,
	}
	sh.queue = newWorkQueue(queueDepth, sh.process)
	for range firingBatches {
		sh.free <- &domain.FiringBatch{
			Metas:   make([]domain.FiringMeta, 0, s.FiringCap),
			Payload: make([]byte, 0, s.FiringCap*firingBytes),
		}
	}
	sh.core = domain.NewShard(domain.ShardConfig{
		ID: id, Shards: s.Shards, MaxSymbols: s.MaxSymbols, FiringCap: s.FiringCap, Renderer: renderer,
		HistoryTicks: s.HistoryTicks, HistoryBudget: max(1, s.HistoryBudget/s.Shards), // 0 is no limit
		MaxWildcardSlots: max(1, s.MaxWildcardSlots/s.Shards), // 0 is no limit
		MaxTimeJump:      int64(s.MaxTimeJump),
		DropStale:        s.DropStale, DropDuplicates: s.DropDuplicates,
	}, sh, <-sh.free)
	return sh
}

// Emit implements domain.FiringSink.
func (s *shard) Emit(full *domain.FiringBatch) (empty *domain.FiringBatch) {
	s.sequencer.put(full, len(full.Metas) <= s.inlineLimit)
	return <-s.free
}

// publish makes the counters of core visible.
func (s *shard) publish() {
	stats := s.core.Stats()
	s.counters.publish(stats)
	if stats.WildcardRefused > 0 {
		s.warnRefused()
	}
	if stats.TimeOutliers > s.outliers {
		s.outliers = stats.TimeOutliers
		if s.warnOutlier.allow(time.Now().UnixNano(), 1, 10*time.Second) {
			slog.Warn("ticks skipped: their time is more than MAX_TIME_JUMP in the future",
				"total_of_shard", stats.TimeOutliers)
		}
	}
}

func (s *shard) process(m message) {
	if m.cmd != nil {
		ack := s.core.Exec(*m.cmd)
		s.core.Flush()
		s.publish()
		m.cmd.Reply <- ack
		return
	}
	s.core.Apply(m.batch)
	s.core.Flush()
	for i := range m.batch.Ticks {
		if t := &m.batch.Ticks[i]; t.Flags&domain.FlagForeign == 0 {
			s.feedDelay.Record(t.Recv - t.TS)
		}
	}
	m.pool.Put(m.batch)
	s.publish()
}
