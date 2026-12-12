package cli

import (
	"crypto/rand"
	"errors"
	"time"

	newspg "td-alerts/app/news/repository/postgres"
	newslite "td-alerts/app/news/repository/sqlite"
	"td-alerts/app/news/service"
	newsworker "td-alerts/app/news/worker"
)

// newsConfig holds the news module settings, read from NEWS_* variables: the worker's POLL_INTERVAL,
// RETRY_AFTER and CONCURRENCY, and how the press release list is paged.
type newsConfig struct {
	Worker newsworker.Config
	// PageSize is the outputsize of each /press_releases page.
	PageSize int `env:"PAGE_SIZE" envDefault:"50"`
	// MaxPages bounds the pages of one symbol's list; a longer list fails the step.
	MaxPages int `env:"MAX_PAGES" envDefault:"20"`
}

// Validate checks the worker and paging settings.
func (c newsConfig) Validate() error {
	var errs []error
	if c.PageSize < 1 {
		errs = append(errs, errors.New("NEWS_PAGE_SIZE must be at least 1"))
	}
	if c.MaxPages < 1 {
		errs = append(errs, errors.New("NEWS_MAX_PAGES must be at least 1"))
	}
	return errors.Join(c.Worker.Validate(), errors.Join(errs...))
}

// wireNews builds the news worker over the market data (press releases at the news priority, the
// latest closed daily candle for the other operands); it wakes on every rule change. It runs after
// wireMarketData.
func wireNews(w *wiring) error {
	live := newNewsWorker(w, time.Now)
	w.onRuleChange = append(w.onRuleChange, live.Wake)
	w.workers = append(w.workers, worker{name: "news", run: live.Run})
	return nil
}

// newNewsWorker builds the news worker on the clock now (detected_at and the poll times).
func newNewsWorker(w *wiring, now func() time.Time) *newsworker.Worker {
	cfg := w.cfg.News
	var store service.Store
	if w.store.pg {
		// The fence is nil (no fencing) with Solo.
		store = newspg.NewStore(w.store.write, w.store.read, newspg.WithFence(w.fence))
	} else {
		store = newslite.NewStore(w.store.write, w.store.read)
	}
	checker := service.NewChecker(w.marketData, w.dailyData, store, w.parser,
		service.Paging{PageSize: cfg.PageSize, MaxPages: cfg.MaxPages}, now, rand.Text)
	var opts []newsworker.Option
	if w.ownership != nil {
		// Only the owned symbols are checked; the worker calls Change.Done after handling Lost.
		opts = append(opts, newsworker.WithOwnership(w.ownership))
	}
	return newsworker.New(checker, cfg.Worker, now, w.logger, opts...)
}
