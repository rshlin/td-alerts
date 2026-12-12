import { expect, test } from 'vitest';

import { conditionText, keyText } from './rule-text';
import type { Condition } from './types';

const priceAbove: Condition = { left: { price: {} }, op: 'gt', right: { value: 1 } };
const unknownIndicator: Condition = {
  left: { indicator: { name: 'constructor', interval: '1day', time_period: 14 } },
  op: 'gt',
  right: { value: 25 },
};

test('says a comparison in words', () => {
  expect(conditionText({ left: { price: {} }, op: 'crosses_above', right: { value: 1.085 } })).toBe(
    'price crosses above 1.085',
  );
});

test.each([
  ['rsi(5min,series_type=close,time_period=14)', 'RSI 14 (5 min)'],
  [
    'macd.macd_signal(1h,fast_period=12,series_type=close,signal_period=9,slow_period=26)',
    'MACD 12/26/9 signal line (1 hour)',
  ],
])('names the value key %s', (key, text) => {
  expect(keyText(key)).toBe(text);
});

test('never throws on an unknown indicator or a nested group', () => {
  expect(() =>
    conditionText({ any: [{ all: [unknownIndicator, priceAbove] }, { news: {} }] }),
  ).not.toThrow();
});
