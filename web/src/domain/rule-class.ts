import type { Condition, NewsCondition, Operand } from './types';

export type RuleClass = 'stream' | 'daily' | 'mixed';

/** The conditions of a group; undefined for a comparison or news. */
export function parts(c: Condition): Condition[] | undefined {
  if ('all' in c) return c.all;
  return 'any' in c ? c.any : undefined;
}

export function operands(c: Condition): (Operand | NewsCondition)[] {
  if ('all' in c) return c.all.flatMap(operands);
  if ('any' in c) return c.any.flatMap(operands);
  return 'news' in c ? [c] : [c.left, c.right];
}

export const isIntraday = (o: Operand | NewsCondition) =>
  'indicator' in o && o.indicator.interval !== '1day';

const isDailyOnly = (o: Operand | NewsCondition) =>
  'news' in o || 'field' in o || ('indicator' in o && o.indicator.interval === '1day');

// The same inference as the engine: price fits both classes, the rest decides.
export function classOf(c: Condition): RuleClass {
  const all = operands(c);
  if (!all.some(isDailyOnly)) return 'stream';
  return all.some(isIntraday) ? 'mixed' : 'daily';
}

export const pace = (cls: RuleClass) =>
  cls === 'daily' ? 'checked once per closed daily candle' : 'checked on every tick';

export function needsNews(c: Condition): boolean {
  if ('all' in c) return c.all.some(needsNews);
  return 'any' in c ? c.any.every(needsNews) : 'news' in c;
}
