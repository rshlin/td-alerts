import { expect, test } from 'vitest';

import { classOf } from './rule-class';

test('an intraday indicator beside a fundamental makes a mixed rule', () => {
  expect(
    classOf({
      all: [
        {
          left: { indicator: { name: 'rsi', interval: '5min' } },
          op: 'lt',
          right: { value: 40 },
        },
        {
          left: { field: 'statistics.valuations_metrics.trailing_pe' },
          op: 'lt',
          right: { value: 25 },
        },
      ],
    }),
  ).toBe('mixed');
});
