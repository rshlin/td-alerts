package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/marketdata/domain"
)

// DailyConfig configures the daily candle and fundamentals cache. Every field comes from the environment
// (see the env tags) and has a default.
type DailyConfig struct {
	// ShortCache is how long an answer lasts while the expected latest closed bar is missing or has just
	// closed.
	ShortCache time.Duration `env:"DAILY_SHORT_CACHE" envDefault:"2m"`
	// ShortRetries is how many short-cache refetches one expected bar gets; then Recheck applies.
	ShortRetries int `env:"DAILY_SHORT_RETRIES" envDefault:"3"`
	// Recheck is how often a bar that did not come (an exchange holiday) is looked for again.
	Recheck time.Duration `env:"DAILY_RECHECK" envDefault:"1h"`
	// Settle is how long after its close a bar may still change; an answer fetched earlier is short-cached.
	Settle time.Duration `env:"DAILY_SETTLE" envDefault:"5m"`
	// FundamentalsTTL is how long a fundamentals answer is used.
	FundamentalsTTL time.Duration `env:"FUNDAMENTALS_TTL" envDefault:"20h"`
}

// DefaultDailyConfig is the configuration of an environment without overrides.
func DefaultDailyConfig() DailyConfig {
	return DailyConfig{
		ShortCache:      2 * time.Minute,
		ShortRetries:    3,
		Recheck:         time.Hour,
		Settle:          5 * time.Minute,
		FundamentalsTTL: 20 * time.Hour,
	}
}

// Validate returns every problem of the configuration.
func (c DailyConfig) Validate() error {
	var errs []error
	if c.ShortCache <= 0 {
		errs = append(errs, errors.New("TWELVEDATA_DAILY_SHORT_CACHE must be positive"))
	}
	if c.ShortRetries < 0 {
		errs = append(errs, errors.New("TWELVEDATA_DAILY_SHORT_RETRIES is negative"))
	}
	if c.Recheck <= 0 {
		errs = append(errs, errors.New("TWELVEDATA_DAILY_RECHECK must be positive"))
	}
	if c.Settle < 0 {
		errs = append(errs, errors.New("TWELVEDATA_DAILY_SETTLE is negative"))
	}
	if c.FundamentalsTTL <= 0 {
		errs = append(errs, errors.New("TWELVEDATA_FUNDAMENTALS_TTL must be positive"))
	}
	return errors.Join(errs...)
}

// Daily serves daily rules and backtests: closed daily candles, indicators on them and fundamentals
// fields, through the credit-limited Service and a cache that refetches only when new data is due.
type Daily struct {
	md   *Service
	cfg  DailyConfig
	now  func() time.Time
	keys *condition.Parser

	mu          sync.Mutex
	tables      map[string]tableEntry
	funds       map[string]fundamentalsEntry
	sweepTables int
	sweepFunds  int
}

// NewDaily builds the daily cache on top of md; it uses md's clock.
func NewDaily(md *Service, cfg DailyConfig) (*Daily, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cat, err := indicator.LoadCatalog()
	if err != nil {
		return nil, err
	}
	return &Daily{md: md, cfg: cfg, now: md.now, keys: condition.NewParser(cat),
		tables: map[string]tableEntry{}, funds: map[string]fundamentalsEntry{}}, nil
}

// DailyFrame is the operand values at the close of one daily candle.
type DailyFrame struct {
	// Date is the candle's date (UTC midnight).
	Date  time.Time
	Frame condition.Frame
}

// minHistory is the fewest bars loaded before the window, so indicators are warm.
const minHistory = 500

// historySize is the outputsize of the daily series for a window of days and indicators with periods
// up to period, rounded up to a hundred so nearby windows share one cached answer (a cached answer with
// more rows serves a smaller window too).
func historySize(days, period int) int {
	return roundUp(days + max(minHistory, 10*period))
}

// roundUp rounds an outputsize up to a hundred, capped at what the API returns in one call.
func roundUp(n int) int { return min((n+99)/100*100, maxOutputsize) }

// DailySeries returns the last days closed daily candles of symbol, oldest first. The open bar of today
// is never included. A symbol the API does not know has no candles.
func (d *Daily) DailySeries(ctx context.Context, symbol string, days int, prio domain.Priority) ([]indicator.Bar, error) {
	bars, _, err := d.series(ctx, symbol, days, 0, prio)
	if err != nil {
		return nil, err
	}
	return bars[max(0, len(bars)-days):], nil
}

// series returns every closed bar of the cached daily series of symbol and its meta.type.
func (d *Daily) series(ctx context.Context, symbol string, days, period int, prio domain.Priority) ([]indicator.Bar, string, error) {
	t, err := d.dailyTable(ctx, prio, symbol, "time_series", nil, historySize(days, period), time.Time{})
	if err != nil {
		return nil, "", err
	}
	s, now := sessionOf(symbol, t.meta.ExchangeTimezone), d.now()
	bars := make([]indicator.Bar, 0, len(t.dates))
	for i, date := range t.dates {
		o, ok1 := t.col("open", i)
		h, ok2 := t.col("high", i)
		l, ok3 := t.col("low", i)
		c, ok4 := t.col("close", i)
		if !s.closed(date, now) || !ok1 || !ok2 || !ok3 || !ok4 {
			continue
		}
		bars = append(bars, indicator.Bar{Start: date, Open: o, High: h, Low: l, Close: c})
	}
	return bars, t.meta.Type, nil
}

// Frames returns, for each of the last days closed candles of symbol (oldest first), the value of every
// key at that candle's close: price is the close, indicators are their value on that candle, a field is
// today's value on every candle. Keys of news are left out (unknown): news is not daily data. A failed
// request is an error, never a false value; data the API does not have is absent.
func (d *Daily) Frames(ctx context.Context, symbol string, keys []condition.OperandKey, days int, prio domain.Priority) ([]DailyFrame, error) {
	frames, _, err := d.frames(ctx, symbol, keys, days, prio)
	return frames, err
}

// Load returns the values of keys at the close of the latest closed candle of symbol dated on or before
// asOf (the zero asOf means the latest closed candle), at the daily priority. When there is no such candle,
// price and indicators are absent and fields still carry their value.
func (d *Daily) Load(ctx context.Context, symbol string, keys []condition.OperandKey, asOf time.Time) (condition.Frame, error) {
	days := 1
	if !asOf.IsZero() {
		days = max(1, int(d.now().Sub(asOf)/(24*time.Hour))+2)
	}
	frames, empty, err := d.frames(ctx, symbol, keys, days, domain.Daily)
	if err != nil {
		return nil, err
	}
	for i := len(frames) - 1; i >= 0; i-- {
		if asOf.IsZero() || !frames[i].Date.After(asOf) {
			return frames[i].Frame, nil
		}
	}
	return empty, nil
}

// frames builds the frames and also the frame of a step without a candle: bar values absent, fields set.
func (d *Daily) frames(ctx context.Context, symbol string, keys []condition.OperandKey, days int, prio domain.Priority) ([]DailyFrame, condition.Frame, error) {
	if days < 1 {
		return nil, nil, fmt.Errorf("daily frames of %s: days %d, want at least 1", symbol, days)
	}
	ops := make([]dailyOperand, 0, len(keys))
	period := 0
	for _, k := range keys {
		op, err := parseOperand(d.keys, k)
		if err != nil {
			return nil, nil, err
		}
		if op.Kind == condition.KindIndicator && op.Indicator.Local {
			period = max(period, op.period)
		}
		ops = append(ops, op)
	}
	bars, typ, err := d.series(ctx, symbol, days, period, prio)
	if err != nil {
		return nil, nil, err
	}
	start := max(0, len(bars)-days)
	frames := make([]DailyFrame, len(bars)-start)
	for i := range frames {
		frames[i] = DailyFrame{Date: bars[start+i].Start, Frame: condition.Frame{}}
	}
	empty := condition.Frame{}
	for _, op := range ops {
		switch {
		case op.Kind == condition.KindNews:
			continue
		case op.Kind == condition.KindField:
			v, err := d.field(ctx, prio, symbol, op.Field, typ)
			if err != nil {
				return nil, nil, err
			}
			empty[op.key] = v
			for i := range frames {
				frames[i].Frame[op.key] = v
			}
			continue
		case op.Kind == condition.KindPrice:
			for i := range frames {
				frames[i].Frame[op.key] = condition.Of(bars[start+i].Close)
			}
		case op.Indicator.Local:
			if err := d.localValues(op, bars, start, frames); err != nil {
				return nil, nil, err
			}
		default:
			if err := d.remoteValues(ctx, prio, symbol, op, days, frames); err != nil {
				return nil, nil, err
			}
		}
		empty[op.key] = condition.None()
	}
	return frames, empty, nil
}

// localValues feeds every closed bar into the indicator and records its value on the window's bars.
func (d *Daily) localValues(op dailyOperand, bars []indicator.Bar, start int, frames []DailyFrame) error {
	ind, err := op.newIndicator()
	if err != nil {
		return fmt.Errorf("operand key %q: %w", op.key, err)
	}
	for i, b := range bars {
		ind.Update(b)
		if i < start {
			continue
		}
		v, ok := ind.Value(op.Indicator.Output)
		frames[i-start].Frame[op.key] = valueOf(v, ok)
	}
	return nil
}

// remoteValues takes the indicator from its API endpoint and matches its rows to the frames by date.
// The API's leading zeros (its warm-up) and dates it does not have are absent.
func (d *Daily) remoteValues(ctx context.Context, prio domain.Priority, symbol string, op dailyOperand, days int, frames []DailyFrame) error {
	if len(frames) == 0 {
		return nil
	}
	// The API answer includes the open bar; one more row is spare. It must reach the series' last candle.
	t, err := d.dailyTable(ctx, prio, symbol, op.Indicator.Name, op.apiParams(), roundUp(days+2), frames[len(frames)-1].Date)
	if err != nil {
		return err
	}
	byDate := make(map[time.Time]condition.Value, len(t.dates))
	output := op.Indicator.Output
	if output == "" {
		output = t.first
	}
	warm := false
	for i, date := range t.dates {
		v, ok := t.col(output, i)
		warm = warm || ok && v != 0
		byDate[date] = valueOf(v, ok && warm)
	}
	for i := range frames {
		v, ok := byDate[frames[i].Date]
		if !ok {
			v = condition.None()
		}
		frames[i].Frame[op.key] = v
	}
	return nil
}

func valueOf(v float64, ok bool) condition.Value {
	if !ok {
		return condition.None()
	}
	return condition.Of(v)
}
