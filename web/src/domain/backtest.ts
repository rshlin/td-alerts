import { isIntraday, needsNews, operands } from './rule-class';
import type { BacktestAlert, Rule } from './types';

type Tested = Pick<Rule, 'symbols' | 'condition'>;

export const isEval = (symbol: string) => symbol.startsWith('EVAL:');

/** Why a backtest would say nothing about this rule; empty when it can be tested. */
export function whyNoTest(rule: Tested): string {
  const all = operands(rule.condition);
  const moving = all.filter((o) => !('value' in o) && !('news' in o));
  if (all.some(isIntraday))
    return 'This rule uses an intraday indicator. A backtest runs on daily candles only, so it cannot test this rule.';
  if (needsNews(rule.condition))
    return 'This rule needs news to fire, and a backtest has no past news.';
  if (rule.symbols.every(isEval))
    return 'EVAL: symbols have no daily candles, so there is nothing to test this rule on.';
  if (!moving.length)
    return 'This condition compares two fixed numbers, so it is the same on every day.';
  if (moving.every((o) => 'field' in o))
    return 'A backtest tells nothing about this rule. Fundamentals have one value for the whole window, so the condition cannot change within it.';
  return '';
}

export function backtestRemarks(rule: Tested, alerts: BacktestAlert[]): string[] {
  const used = operands(rule.condition).filter((o) => !('value' in o));
  const tested = rule.symbols.filter((symbol) => !isEval(symbol));
  const silent = tested.some((symbol) => !alerts.some((a) => a.symbol === symbol));
  const remarks: [boolean, string][] = [
    [
      used.every((o) => 'price' in o),
      'Counted on daily closes. Live, this rule is checked on every tick, so it can fire more often.',
    ],
    [used.some((o) => 'field' in o), 'Today’s value of each fundamental was used for every day.'],
    [used.some((o) => 'news' in o), 'News was not counted: a backtest has no past news.'],
    [
      tested.length < rule.symbols.length,
      'EVAL: symbols have no daily candles and were not tested.',
    ],
    [alerts.length > 0 && silent, 'A symbol with 0 alerts may also be unknown to Twelve Data.'],
  ];
  return remarks.filter(([applies]) => applies).map(([, text]) => text);
}
