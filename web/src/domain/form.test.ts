import { expect, test } from 'vitest';

import { addSymbols, blankForm, checkForm, fromRule, toNumber } from './form';

test.each([
  ['90,000.5', 90000.5],
  ['90 000', 90000],
  ['1 4', NaN],
  ['1,085', NaN],
])('reads %s as %d', (text, number) => {
  expect(toNumber(text)).toBe(number);
});

test('refuses an EVAL: symbol in a daily rule', () => {
  const model = fromRule({
    symbols: ['EVAL:A'],
    condition: {
      left: { indicator: { name: 'rsi', interval: '1day', time_period: 14 } },
      op: 'lt',
      right: { value: 30 },
    },
  });

  expect(Object.keys(checkForm(model))).toEqual(['symbols']);
});

test.each([
  ['COIN', ['COIN']],
  ['AAPL, MSFT', ['AAPL', 'MSFT']],
])('takes the typed symbols %s', (typed, symbols) => {
  expect(addSymbols(blankForm(), typed).symbols).toEqual(symbols);
});
