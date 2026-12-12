package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

// stuckLog does not append before release is closed.
type stuckLog struct {
	*firelog.Log
	release chan struct{}
}

func (l stuckLog) Append(b *domain.FiringBatch, emitNS int64) {
	<-l.release
	l.Log.Append(b, emitNS)
}

// stuckEngine returns an engine whose shards all wait for the journal. It must be
// called in a synctest bubble. release lets the journal go on.
func stuckEngine(t *testing.T, s Settings) (e *Engine, release, shutdown func()) {
	t.Helper()
	s.FiringCap = 1 // every firing takes one of the few batches
	log := stuckLog{firelog.New(firelog.Config{}), make(chan struct{})}
	e, shutdown = start(t, s, log, every("blocker", "*", 100))
	var feed strings.Builder
	stuck := map[int]bool{}
	for i := 0; len(stuck) < s.Shards; i++ {
		symbol := fmt.Sprintf("S%d", i)
		stuck[shardOf(domain.HashSymbol([]byte(symbol)), s.Shards)] = true
		for n := range 4 * firingBatches {
			feed.WriteString(price(symbol, n+1, 99+2*float64(n%2)) + "\n")
		}
	}
	ingest(t, e, strings.NewReader(feed.String()))
	return e, func() { close(log.release); synctest.Wait() }, shutdown
}

// abandon creates rules for a caller that gives up before the shards answer.
func abandon(t *testing.T, e *Engine, rules ...*domain.Rule) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := e.CreateRules(ctx, rules); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CreateRules with stuck shards: %v", err)
	}
}

func TestAbandonedRefusalUndoesOnlyItsOwnVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, release, shutdown := stuckEngine(t, testSettings())
		// The engine makes calls 1 and 2. The first shard to look at the command makes
		// call 3 and refuses it, the others apply it.
		refusedCalls.Store(0)
		refused, updated := every("refused", "*", 100), every("updated", "*", 100)
		refused.Series.Kind, updated.Series.Kind = kindRefused, kindRefused
		abandon(t, e, refused, updated)
		abandon(t, e, every("updated", "*", 100))
		release()
		if s := e.Stats(); s.Slots != 2*s.Symbols {
			t.Errorf("%d slots for %d symbols, want one of blocker and one of updated each", s.Slots, s.Symbols)
		}
		shutdown()
	})
}

func TestAbandonedChangesAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := testSettings()
		s.MaxPending = 2
		e, release, shutdown := stuckEngine(t, s)
		abandon(t, e, every("a", "AAPL", 100))
		abandon(t, e, every("b", "AAPL", 100))
		if _, err := e.CreateRules(t.Context(), []*domain.Rule{every("c", "AAPL", 100)}); !errors.Is(err, ports.ErrUnavailable) {
			t.Errorf("third change: %v", err)
		}
		if _, err := e.DeleteRule(t.Context(), "u1", "a"); !errors.Is(err, ports.ErrUnavailable) {
			t.Errorf("deletion above the limit: %v", err)
		}
		release()
		if _, err := e.DeleteRule(t.Context(), "u1", "c"); !errors.Is(err, ports.ErrRuleNotFound) {
			t.Errorf("a change above the limit was applied: %v", err)
		}
		for range s.MaxPending + 1 {
			if _, err := e.CreateRules(t.Context(), []*domain.Rule{every("a", "AAPL", 100)}); err != nil {
				t.Errorf("add after the shards went on: %v", err)
			}
			if _, err := e.DeleteRule(t.Context(), "u1", "a"); err != nil {
				t.Errorf("deletion after the shards went on: %v", err)
			}
		}
		shutdown()
	})
}
