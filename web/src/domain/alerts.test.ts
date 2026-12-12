import { expect, test } from 'vitest';

import { bundles } from './alerts';
import type { Alert } from './types';

const alert = (alert_id: string, symbol: string, second: number): Alert => {
  const at = new Date(Date.UTC(2026, 11, 12, 15, 0, second)).toISOString();
  return {
    alert_id,
    rule_id: 'r1',
    symbol,
    triggered_at: at,
    detected_at: at,
    values: { price: 1 },
  };
};

test('bundles three firings within a minute, with another symbol firing in between', () => {
  const newestFirst = [
    alert('a3', 'AAPL', 50),
    alert('m2', 'MSFT', 45),
    alert('a2', 'AAPL', 30),
    alert('m1', 'MSFT', 20),
    alert('a1', 'AAPL', 10),
  ];

  expect(bundles(newestFirst).map((bundle) => bundle.map((a) => a.alert_id))).toEqual([
    ['a3', 'a2', 'a1'],
    ['m2'],
    ['m1'],
  ]);
});
