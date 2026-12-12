package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"td-alerts/app/condition"
	"td-alerts/app/daily/domain"
	mddomain "td-alerts/app/marketdata/domain"
	"td-alerts/app/platform/apperr"
	rules "td-alerts/app/rules/service"
)

// dailyInterval is the only indicator interval a backtest can compute.
const dailyInterval = "1day"

// Backtester answers what a rule would have fired over the last trading days.
type Backtester struct {
	rules  Rules
	source Source
	parser *condition.Parser
}

// NewBacktester returns the backtest scenario over the rule store and the daily market data.
func NewBacktester(rules Rules, source Source, parser *condition.Parser) *Backtester {
	return &Backtester{rules: rules, source: source, parser: parser}
}

// Backtest evaluates the user's rule on every closed daily candle of the last days trading days of each
// of its symbols and returns the alerts, oldest first. An unknown rule or one of another user is
// apperr.NotFound; a rule with an intraday indicator or days outside 1..MaxDays is apperr.Invalid; a
// failed market data request is apperr.Unavailable.
func (b *Backtester) Backtest(ctx context.Context, userID, ruleID string, days int) ([]domain.Alert, error) {
	if days < 1 || days > domain.MaxDays {
		return nil, apperr.Errorf(apperr.Invalid, "days: %d is out of range; use 1 to %d", days, domain.MaxDays)
	}
	rule, err := b.rules.Get(ctx, userID, ruleID)
	if errors.Is(err, rules.ErrNotFound) {
		return nil, apperr.Errorf(apperr.NotFound, "rule %q not found", ruleID)
	}
	if err != nil {
		return nil, fmt.Errorf("backtest: get rule %s of %s: %w", ruleID, userID, err)
	}
	cond, err := b.parser.Parse(rule.Condition)
	if err != nil {
		return nil, fmt.Errorf("backtest: stored rule %s does not parse: %w", ruleID, err)
	}
	keys, err := b.dailyKeys(cond)
	if err != nil {
		return nil, err
	}
	var alerts []domain.Alert
	for _, symbol := range rule.Symbols {
		// EVAL: symbols exist only on the tick stream; they have no daily candles.
		if strings.HasPrefix(symbol, "EVAL:") {
			continue
		}
		// Two more candles than the window: the day before it and the day before that give the
		// starting state, crosses included.
		frames, err := b.source.Frames(ctx, symbol, keys, days+2, mddomain.Backtest)
		if err != nil {
			return nil, apperr.Errorf(apperr.Unavailable, "backtest: daily data of %s: %w", symbol, err)
		}
		steps := make([]domain.Step, len(frames))
		for i, f := range frames {
			steps[i] = domain.Step{Date: f.Date, Frame: f.Frame}
		}
		alerts = append(alerts, domain.Backtest(cond, symbol, steps, days)...)
	}
	slices.SortStableFunc(alerts, func(x, y domain.Alert) int { return x.Date.Compare(y.Date) })
	return alerts, nil
}

// dailyKeys returns the operand keys to load: every key but news, which is false on a candle step.
// An intraday indicator cannot be computed from daily candles, so it is an error.
func (b *Backtester) dailyKeys(cond *condition.Condition) ([]condition.OperandKey, error) {
	var keys []condition.OperandKey
	for _, k := range cond.Operands() {
		op, err := b.parser.ParseKey(k)
		if err != nil {
			return nil, fmt.Errorf("backtest: operand key %q: %w", k, err)
		}
		switch {
		case op.Kind == condition.KindNews:
			continue
		case op.Kind == condition.KindIndicator && op.Indicator.Interval != dailyInterval:
			return nil, apperr.Errorf(apperr.Invalid,
				"rule: indicator %s on %s cannot be backtested; backtest uses closed daily candles only, so use interval %s",
				op.Indicator.Name, op.Indicator.Interval, dailyInterval)
		}
		keys = append(keys, k)
	}
	return keys, nil
}
