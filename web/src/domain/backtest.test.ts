import { expect, test } from 'vitest';

import { whyNoTest } from './backtest';
import type { Condition } from './types';

const pe = { field: 'statistics.valuations_metrics.trailing_pe' };
const rsi = { indicator: { name: 'rsi', interval: '5min' as const } };
const below = (left: object) => ({ left, op: 'lt', right: { value: 30 } }) as Condition;

test.each<[string, string[], Condition, RegExp]>([
  ['an intraday indicator', ['AAPL'], below(rsi), /intraday indicator/],
  ['needed news', ['AAPL'], { all: [below(pe), { news: {} }] }, /needs news/],
  ['EVAL: symbols only', ['EVAL:A'], below({ price: {} }), /^EVAL:/],
  ['two constants', ['AAPL'], below({ value: 1 }), /two fixed numbers/],
  ['fundamentals only', ['AAPL'], below(pe), /Fundamentals have one value/],
  ['nothing against it', ['AAPL'], below({ price: {} }), /^$/],
])('explains %s', (_case, symbols, condition, reason) => {
  expect(whyNoTest({ symbols, condition })).toMatch(reason);
});
