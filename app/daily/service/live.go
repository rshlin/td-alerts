package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
	"td-alerts/app/daily/domain"
	mddomain "td-alerts/app/marketdata/domain"
	marketdata "td-alerts/app/marketdata/service"
	rulesdomain "td-alerts/app/rules/domain"
)

// LiveSource is the daily market data the live check reads; *marketdata.Daily implements it.
type LiveSource interface {
	// Frames returns one frame per closed candle for the last days candles, oldest first.
	Frames(ctx context.Context, symbol string, keys []condition.OperandKey, days int, prio mddomain.Priority) ([]marketdata.DailyFrame, error)
	// Expires is when the cached daily series of symbol is due for a refetch: no new candle can
	// appear before then. The zero time means nothing is cached.
	Expires(symbol string) time.Time
}

// LiveStore keeps the live daily rules' progress.
type LiveStore interface {
	// DailyRules returns every daily rule of every user.
	DailyRules(ctx context.Context) ([]rulesdomain.Rule, error)
	// Progress returns the stored progress of the rules on symbol; a rule with nothing stored is
	// missing from the map (the zero Progress: inactive, never checked).
	Progress(ctx context.Context, symbol string, ruleIDs []string) (map[string]domain.Progress, error)
	// Commit writes c in one transaction, skipping the rows of rules deleted meanwhile.
	Commit(ctx context.Context, c domain.Commit) error
}

// LiveRule is a daily rule ready to check: its parsed condition and the keys to load for it.
type LiveRule struct {
	ID, UserID string
	Cond       *condition.Condition
	Keys       []condition.OperandKey
}

// Checker checks live daily rules on the closed daily candles of a symbol.
type Checker struct {
	source LiveSource
	store  LiveStore
	parser *condition.Parser
	now    func() time.Time
	newID  func() string
}

// NewChecker returns the live daily check; now stamps detected_at and newID names alerts.
func NewChecker(source LiveSource, store LiveStore, parser *condition.Parser, now func() time.Time, newID func() string) *Checker {
	return &Checker{source: source, store: store, parser: parser, now: now, newID: newID}
}

// Rules returns the daily rules by symbol. A stored rule that no longer parses is left out and
// reported in the error, while the others are still returned.
func (c *Checker) Rules(ctx context.Context) (map[string][]LiveRule, error) {
	stored, err := c.store.DailyRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("daily rules: %w", err)
	}
	out := map[string][]LiveRule{}
	var errs []error
	for _, r := range stored {
		cond, err := c.parser.Parse(r.Condition)
		if err != nil {
			errs = append(errs, fmt.Errorf("stored rule %s does not parse: %w", r.ID, err))
			continue
		}
		keys, err := dailyKeys(c.parser, cond)
		if err != nil {
			errs = append(errs, fmt.Errorf("stored rule %s: %w", r.ID, err))
			continue
		}
		lr := LiveRule{ID: r.ID, UserID: r.UserID, Cond: cond, Keys: keys}
		for _, sym := range r.Symbols {
			// EVAL: symbols exist only on the tick stream; creation rejects them in daily rules.
			if !strings.HasPrefix(sym, "EVAL:") {
				out[sym] = append(out[sym], lr)
			}
		}
	}
	return out, errors.Join(errs...)
}

// maxCatchUp bounds the candles loaded for a rule that is far behind (the process was down long).
const maxCatchUp = domain.MaxDays + 2

// Check walks every rule of symbol over the closed candles after its cursor (a new rule: the latest
// closed candle only) and commits the alerts, states and cursors of the pass in one transaction. A
// failed load is an error and changes nothing, so no rule fires or re-arms on it. It returns when
// the symbol's daily data can next change, the zero time when that is not known.
func (c *Checker) Check(ctx context.Context, symbol string, rules []LiveRule) (time.Time, error) {
	ids := make([]string, len(rules))
	var keys []condition.OperandKey
	for i, r := range rules {
		ids[i] = r.ID
		for _, k := range r.Keys {
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	progress, err := c.store.Progress(ctx, symbol, ids)
	if err != nil {
		return time.Time{}, fmt.Errorf("daily check of %s: %w", symbol, err)
	}
	now := c.now()
	// Two candles for a new rule (the latest and the one before it, for crossings); for a rule with a
	// cursor, every calendar day since it (at least as many as trading days) plus the cursor candle.
	days := 2
	for _, id := range ids {
		if cur := progress[id].Cursor; !cur.IsZero() {
			days = max(days, int(now.Sub(cur)/(24*time.Hour))+2)
		}
	}
	frames, err := c.source.Frames(ctx, symbol, keys, min(days, maxCatchUp), mddomain.Daily)
	if err != nil {
		return time.Time{}, fmt.Errorf("daily check of %s: %w", symbol, err)
	}
	steps := make([]domain.Step, len(frames))
	for i, f := range frames {
		steps[i] = domain.Step{Date: f.Date, Frame: f.Frame}
	}

	detected := c.now()
	var commit domain.Commit
	for _, r := range rules {
		before := progress[r.ID]
		after, fired := domain.Live(r.Cond, symbol, before, steps)
		if after == before {
			continue
		}
		commit.Cursors = append(commit.Cursors, domain.Cursor{RuleID: r.ID, Symbol: symbol, Date: after.Cursor})
		if after.Active != before.Active {
			commit.States = append(commit.States, rulesdomain.RuleState{RuleID: r.ID, Symbol: symbol, Active: after.Active})
		}
		for _, a := range fired {
			commit.Alerts = append(commit.Alerts, alerts.Alert{
				ID: c.newID(), UserID: r.UserID, RuleID: r.ID, Symbol: symbol,
				TriggeredAt: a.Date, DetectedAt: detected, Values: a.Values,
			})
		}
	}
	if !commit.Empty() {
		if err := c.store.Commit(ctx, commit); err != nil {
			return time.Time{}, fmt.Errorf("daily check of %s: %w", symbol, err)
		}
	}
	return c.source.Expires(symbol), nil
}
