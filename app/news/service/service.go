// Package service checks news rules on the press releases of their symbols.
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
	mddomain "td-alerts/app/marketdata/domain"
	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/news/domain"
	rulesdomain "td-alerts/app/rules/domain"
)

// Releases lists press releases; *marketdata.Service implements it.
type Releases interface {
	// PressReleases returns every release of the query, or an error: never a partial list.
	PressReleases(ctx context.Context, q marketdata.PressReleaseQuery) ([]marketdata.PressRelease, error)
}

// Candles loads daily operand values; *marketdata.Daily implements it.
type Candles interface {
	// Frames returns one frame per closed candle for the last days candles, oldest first.
	Frames(ctx context.Context, symbol string, keys []condition.OperandKey, days int, prio mddomain.Priority) ([]marketdata.DailyFrame, error)
}

// Store keeps the news rules' progress.
type Store interface {
	// DailyRules returns every daily rule of every user; news rules are among them.
	DailyRules(ctx context.Context) ([]rulesdomain.Rule, error)
	// Progress returns the stored progress of the rules on symbol; a rule with nothing stored is
	// missing from the map (no baseline yet).
	Progress(ctx context.Context, symbol string, ruleIDs []string) (map[string]domain.Progress, error)
	// Commit writes c in one transaction, skipping the rows of rules deleted meanwhile.
	Commit(ctx context.Context, c domain.Commit) error
}

// Paging is how the press release list is read.
type Paging struct {
	// PageSize is the outputsize of each page.
	PageSize int
	// MaxPages bounds the pages of one list; a longer list fails the step.
	MaxPages int
}

// Text keys of a news alert's values.
const (
	TextID    = "news_id"
	TextTitle = "title"
	TextURL   = "url"
)

// Checker checks news rules.
type Checker struct {
	releases Releases
	candles  Candles
	store    Store
	parser   *condition.Parser
	paging   Paging
	now      func() time.Time
	newID    func() string
}

// NewChecker returns the news check; now stamps detected_at and newID names alerts.
func NewChecker(releases Releases, candles Candles, store Store, parser *condition.Parser, paging Paging, now func() time.Time, newID func() string) *Checker {
	return &Checker{releases: releases, candles: candles, store: store, parser: parser, paging: paging, now: now, newID: newID}
}

// Rules returns the rules with a news leaf by symbol. A stored rule that no longer parses is left out
// and reported in the error, while the others are still returned.
func (c *Checker) Rules(ctx context.Context) (map[string][]domain.Rule, error) {
	stored, err := c.store.DailyRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("news rules: %w", err)
	}
	out := map[string][]domain.Rule{}
	var errs []error
	for _, r := range stored {
		rule, ok, err := c.rule(r)
		if err != nil {
			errs = append(errs, fmt.Errorf("stored rule %s: %w", r.ID, err))
			continue
		}
		if !ok {
			continue
		}
		for _, sym := range r.Symbols {
			// EVAL: symbols exist only on the tick stream; creation rejects them in daily rules.
			if !strings.HasPrefix(sym, "EVAL:") {
				out[sym] = append(out[sym], rule)
			}
		}
	}
	return out, errors.Join(errs...)
}

// rule reads a stored rule; ok is false when it has no news leaf.
func (c *Checker) rule(r rulesdomain.Rule) (domain.Rule, bool, error) {
	cond, err := c.parser.Parse(r.Condition)
	if err != nil {
		return domain.Rule{}, false, fmt.Errorf("does not parse: %w", err)
	}
	rule := domain.Rule{ID: r.ID, UserID: r.UserID, Cond: cond, Created: r.CreatedAt}
	for _, k := range cond.Operands() {
		op, err := c.parser.ParseKey(k)
		if err != nil {
			return domain.Rule{}, false, err
		}
		if op.Kind == condition.KindNews {
			rule.Leaves = append(rule.Leaves, domain.Leaf{Key: k, MaxAge: time.Duration(op.MaxAgeHours * float64(time.Hour))})
		} else {
			rule.Keys = append(rule.Keys, k)
		}
	}
	return rule, len(rule.Leaves) > 0, nil
}

// candleDays is how many closed candles a news step reads: the latest and the one before (crossings).
const candleDays = 2

// Check reads the symbol's press releases once for all its rules (every page, since the earliest
// start of the rules), decides each rule's news step and commits the alerts, baselines and decided ids
// in one transaction. A failed list changes nothing. When the rules' other operands cannot be loaded,
// the rules that need them stay undecided (their ids are not marked), the others are committed, and
// the load error is returned so that the step is retried.
func (c *Checker) Check(ctx context.Context, symbol string, rules []domain.Rule) error {
	if len(rules) == 0 {
		return nil
	}
	ids := make([]string, len(rules))
	start := rules[0].Start()
	for i, r := range rules {
		ids[i] = r.ID
		if s := r.Start(); s.Before(start) {
			start = s
		}
	}
	progress, err := c.store.Progress(ctx, symbol, ids)
	if err != nil {
		return fmt.Errorf("news check of %s: %w", symbol, err)
	}
	list, err := c.releases.PressReleases(ctx, marketdata.PressReleaseQuery{
		Symbol: symbol, Start: start, PageSize: c.paging.PageSize, MaxPages: c.paging.MaxPages,
	})
	if err != nil {
		return fmt.Errorf("news check of %s: %w", symbol, err)
	}
	items := make([]domain.Item, 0, len(list))
	for _, p := range list {
		if domain.English(p.Languages) {
			items = append(items, domain.Item{ID: p.ID, Title: p.Title, URL: p.URL, Time: p.Time})
		}
	}

	// The other operands are loaded only when a rule that has some may fire on this step.
	var keys []condition.OperandKey
	for _, r := range rules {
		if len(r.Keys) == 0 {
			continue
		}
		if domain.Pending(r, progress[r.ID], items) {
			for _, k := range r.Keys {
				if !slices.Contains(keys, k) {
					keys = append(keys, k)
				}
			}
		}
	}
	var prev, cur condition.Frame
	var loadErr error
	if len(keys) > 0 {
		frames, err := c.candles.Frames(ctx, symbol, keys, candleDays, mddomain.News)
		switch {
		case err != nil:
			loadErr = fmt.Errorf("news check of %s: daily values: %w", symbol, err)
		case len(frames) == 0:
			// No closed candle: the values are absent, not unknown.
			cur = condition.Frame{}
			for _, k := range keys {
				cur[k] = condition.None()
			}
		default:
			cur = frames[len(frames)-1].Frame
			if len(frames) > 1 {
				prev = frames[len(frames)-2].Frame
			}
		}
	}

	detected := c.now()
	var commit domain.Commit
	for _, r := range rules {
		out := domain.Step(r, progress[r.ID], items, prev, cur)
		if out.TakeBaseline {
			commit.Baselines = append(commit.Baselines, domain.Baseline{RuleID: r.ID, Symbol: symbol, IDs: out.Baseline})
		}
		for _, id := range out.Seen {
			commit.Seen = append(commit.Seen, domain.Mark{RuleID: r.ID, Symbol: symbol, ID: id})
		}
		for _, f := range out.Fired {
			text := map[string]string{TextID: f.Item.ID, TextTitle: f.Item.Title}
			if f.Item.URL != "" {
				text[TextURL] = f.Item.URL
			}
			commit.Alerts = append(commit.Alerts, alerts.Alert{
				ID: c.newID(), UserID: r.UserID, RuleID: r.ID, Symbol: symbol,
				TriggeredAt: f.Item.Time, DetectedAt: detected, Values: f.Values, Text: text,
			})
		}
	}
	if !commit.Empty() {
		if err := c.store.Commit(ctx, commit); err != nil {
			return fmt.Errorf("news check of %s: %w", symbol, err)
		}
	}
	return loadErr
}
