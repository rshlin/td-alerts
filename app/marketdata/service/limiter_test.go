package service_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"td-alerts/app/marketdata/domain"
	"td-alerts/app/marketdata/service"
)

func mustAcquire(t *testing.T, l *service.Limiter, p domain.Priority) service.Ticket {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	tk, err := l.Acquire(ctx, "", p, 1)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	return tk
}

// start runs Acquire in the background and reports when it is granted.
func start(l *service.Limiter, ctx context.Context, p domain.Priority) (granted *atomic.Bool, errc chan error) {
	granted = new(atomic.Bool)
	errc = make(chan error, 1)
	go func() {
		_, err := l.Acquire(ctx, "", p, 1)
		if err == nil {
			granted.Store(true)
		}
		errc <- err
	}()
	return granted, errc
}

func TestNeverMoreThanTheBudgetPerMinute(t *testing.T) {
	for _, budget := range []int{8, 200} {
		fc := newFakeClock()
		l := service.NewLimiter(budget, 0, fc.clock())
		var grants atomic.Int64
		const callers = 500
		var wg sync.WaitGroup
		for range callers {
			wg.Go(func() {
				if _, err := l.Acquire(context.Background(), "", domain.Backtest, 1); err == nil {
					grants.Add(1)
				}
			})
		}
		for minute := 1; ; minute++ {
			want := int64(min(budget*minute, callers))
			eventually(t, "grants of the minute", func() bool { return grants.Load() >= want })
			time.Sleep(5 * time.Millisecond) // a grant over the budget would show up here
			if got := grants.Load(); got != want {
				t.Fatalf("budget %d, minute %d: %d grants, want %d", budget, minute, got, want)
			}
			if want == callers {
				break
			}
			fc.NextMinute()
		}
		wg.Wait()
	}
}

func TestPriorityOrder(t *testing.T) {
	fc := newFakeClock()
	l := service.NewLimiter(2, 0, fc.clock())
	mustAcquire(t, l, domain.News)
	mustAcquire(t, l, domain.News) // the minute is spent
	ctx := context.Background()
	order := []domain.Priority{domain.News, domain.Daily, domain.Warmup, domain.Backtest}
	got := map[domain.Priority]*atomic.Bool{}
	for i, p := range order {
		got[p], _ = start(l, ctx, p)
		eventually(t, "waiter", func() bool { return l.Waiting() == i+1 })
	}
	fc.NextMinute()
	eventually(t, "two grants", func() bool { return l.Remaining() == 0 })
	time.Sleep(5 * time.Millisecond)
	if !got[domain.Backtest].Load() || !got[domain.Warmup].Load() {
		t.Fatalf("backtest %v, warmup %v: both should go first", got[domain.Backtest].Load(), got[domain.Warmup].Load())
	}
	if got[domain.Daily].Load() || got[domain.News].Load() {
		t.Fatal("daily or news overtook a higher priority")
	}
	fc.NextMinute()
	eventually(t, "daily", func() bool { return got[domain.Daily].Load() && got[domain.News].Load() })
}

func TestFirstComeWithinAPriority(t *testing.T) {
	fc := newFakeClock()
	l := service.NewLimiter(1, 0, fc.clock())
	mustAcquire(t, l, domain.Daily)
	first, _ := start(l, context.Background(), domain.Daily)
	eventually(t, "first waiter", func() bool { return l.Waiting() == 1 })
	second, _ := start(l, context.Background(), domain.Daily)
	eventually(t, "second waiter", func() bool { return l.Waiting() == 2 })
	fc.NextMinute()
	eventually(t, "first granted", first.Load)
	time.Sleep(5 * time.Millisecond)
	if second.Load() {
		t.Fatal("the later request was served in the same minute")
	}
}

func TestBackgroundKeepsTheReserve(t *testing.T) {
	for _, budget := range []int{10, 5000} {
		fc := newFakeClock()
		reserve := budget / 5
		l := service.NewLimiter(budget, reserve, fc.clock())
		for range budget - reserve {
			mustAcquire(t, l, domain.Daily)
		}
		blocked, _ := start(l, context.Background(), domain.News)
		eventually(t, "background waits", func() bool { return l.Waiting() == 1 })
		for range reserve {
			mustAcquire(t, l, domain.Warmup) // the foreground may spend the reserve
		}
		if l.Remaining() != 0 || blocked.Load() {
			t.Fatalf("budget %d: remaining %d, blocked news granted %v", budget, l.Remaining(), blocked.Load())
		}
	}
}

func TestRateLimitStopsEveryoneUntilTheNextMinute(t *testing.T) {
	fc := newFakeClock()
	l := service.NewLimiter(8, 0, fc.clock())
	tk := mustAcquire(t, l, domain.Backtest)
	l.Done(tk, service.Feedback{Credits: domain.NoCredits, RateLimited: true})
	if l.Remaining() == 0 {
		t.Fatal("test needs credits left on our side")
	}
	g, _ := start(l, context.Background(), domain.Backtest)
	eventually(t, "waiter", func() bool { return l.Waiting() == 1 })
	fc.Advance(30 * time.Second) // still 10:00:50
	time.Sleep(5 * time.Millisecond)
	if g.Load() {
		t.Fatal("served during the pause")
	}
	fc.NextMinute()
	eventually(t, "served in the next minute", g.Load)
}

func TestHeadersOnlyLowerTheRemainder(t *testing.T) {
	fc := newFakeClock()
	l := service.NewLimiter(10, 0, fc.clock())
	a, b, c := mustAcquire(t, l, domain.Warmup), mustAcquire(t, l, domain.Warmup), mustAcquire(t, l, domain.Warmup)
	if l.Remaining() != 7 {
		t.Fatalf("remaining %d, want 7", l.Remaining())
	}
	// Another process spent credits: left 4 with two requests still in flight leaves 2.
	l.Done(a, service.Feedback{Credits: domain.Credits{Used: 6, Left: 4}})
	if got := l.Remaining(); got != 2 {
		t.Fatalf("remaining %d, want min(7, 4-2)=2", got)
	}
	// An answer that arrives late with a higher "left" never raises it.
	l.Done(b, service.Feedback{Credits: domain.Credits{Used: 2, Left: 8}})
	if got := l.Remaining(); got != 2 {
		t.Fatalf("remaining %d after a stale higher header, want 2", got)
	}
	// Used alone works too: used 9 means one left, none in flight after c.
	l.Done(c, service.Feedback{Credits: domain.Credits{Used: 9, Left: -1}})
	if got := l.Remaining(); got != 1 {
		t.Fatalf("remaining %d, want 1", got)
	}
}

func TestAnswerFromTheEarlierMinuteIsIgnored(t *testing.T) {
	fc := newFakeClock()
	l := service.NewLimiter(10, 0, fc.clock())
	old := mustAcquire(t, l, domain.Backtest)
	fc.NextMinute()
	l.Done(old, service.Feedback{Credits: domain.Credits{Used: 10, Left: 0}, RateLimited: true})
	if got := l.Remaining(); got != 10 {
		t.Fatalf("remaining %d, want a full new minute", got)
	}
	mustAcquire(t, l, domain.Backtest) // the 429 of the old minute does not pause the new one
}

func TestCancelStopsWaiting(t *testing.T) {
	fc := newFakeClock()
	l := service.NewLimiter(1, 0, fc.clock())
	mustAcquire(t, l, domain.Backtest)
	ctx, cancel := context.WithCancel(context.Background())
	_, errc := start(l, ctx, domain.Daily)
	eventually(t, "waiter", func() bool { return l.Waiting() == 1 })
	cancel()
	if err := <-errc; err != context.Canceled {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	if l.Waiting() != 0 {
		t.Fatal("cancelled waiter stays in the queue")
	}
	fc.NextMinute()
	if got := l.Remaining(); got != 1 {
		t.Fatalf("remaining %d", got)
	}
}
