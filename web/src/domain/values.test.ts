import { expect, test } from 'vitest';

import { valueRows } from './values';

test('shows operands only, and a value that rounds to its threshold in full', () => {
  expect(
    valueRows(
      { price: 1.085002, feed_time: 1797077421912 },
      { condition: { left: { price: {} }, op: 'crosses_above', right: { value: 1.085 } } },
    ),
  ).toEqual([{ label: 'Price', text: '1.085002', missing: false }]);
});
