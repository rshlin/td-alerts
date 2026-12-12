package service

import (
	"context"
	"log/slog"
	"time"

	cluster "td-alerts/app/cluster/domain"
)

// SymbolLoader reads the stored state of one shard: the stream repository's
// LoadSymbol (cluster.EvalShard loads every EVAL: symbol).
type SymbolLoader interface {
	LoadSymbol(ctx context.Context, symbol string) (Snapshot, error)
}

// gainRetry is the wait before loading a gained shard again after an error.
const gainRetry = time.Second

// Follow moves shards in and out of the engine as the engine's Ownership
// reports, until ctx is done; without Ownership it only waits. For each change,
// Lost shards go first, in the voluntary order: ticks of a lost shard stop at
// once (Engine.Accepts), the pending Steps are flushed while the lease is still
// held, so the next owner restores everything this instance applied, and only
// then is the shard dropped from memory (writing nothing). Each Gained shard is
// loaded from the store and restored (Engine.RestoreSymbol); a failed load is
// retried while the shard stays owned. changed, if not nil, runs after each
// change, for example to refresh the feed's subscriptions. Follow returns the
// error of a failed commit.
func (s *Stream) Follow(ctx context.Context, loader SymbolLoader, changed func(), log *slog.Logger) error {
	own := s.engine.own
	if own == nil {
		<-ctx.Done()
		return nil
	}
	if log == nil {
		log = slog.Default()
	}
	changes := own.Changes()
	for {
		select {
		case <-ctx.Done():
			return nil
		case c, ok := <-changes:
			if !ok {
				<-ctx.Done()
				return nil
			}
			if err := s.lose(ctx, c.Lost); err != nil {
				return err
			}
			for _, shard := range c.Gained {
				s.gain(ctx, loader, cluster.Shard(shard), log)
			}
			// The cluster deletes a released lease only after Done.
			c.Done()
			if changed != nil {
				changed()
			}
		}
	}
}

// lose flushes the pending Steps, then drops the shards from memory.
func (s *Stream) lose(ctx context.Context, shards []string) error {
	if len(shards) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if _, err := s.flush(ctx); err != nil {
		return err
	}
	for _, shard := range shards {
		s.dropShard(cluster.Shard(shard))
	}
	return nil
}

// gain loads a shard and restores it. Nothing of the shard is applied or
// committed here before RestoreSymbol (Engine.Accepts is false until then), so
// the load needs no stream lock.
func (s *Stream) gain(ctx context.Context, loader SymbolLoader, shard string, log *slog.Logger) {
	for {
		if !s.engine.own.Owns(shard) {
			return
		}
		snap, err := loader.LoadSymbol(ctx, shard)
		if err == nil {
			s.mu.Lock()
			s.engine.RestoreSymbol(shard, snap)
			s.mu.Unlock()
			return
		}
		log.Error("gained shard not loaded; retrying", "shard", shard, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(gainRetry):
		}
	}
}
