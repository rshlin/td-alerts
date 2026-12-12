import type { Rule, RuleInput } from '../domain/types';

/** A create that got no answer: the rules there were before it, and the rule it would have made. */
export type Pending = { before: Set<string>; rule: RuleInput };

const sorted = (_key: string, value: unknown) =>
  value && typeof value === 'object' && !Array.isArray(value)
    ? Object.fromEntries(Object.entries(value).sort(([a], [b]) => (a < b ? -1 : 1)))
    : value;

const contentOf = ({ symbols, condition }: RuleInput) =>
  JSON.stringify([symbols, condition], sorted);

/** The name does not count. */
export const sameRule = (a: RuleInput, b: RuleInput) => contentOf(a) === contentOf(b);

export const madeBy = ({ before, rule }: Pending, rules: Rule[]) =>
  rules.filter((r) => !before.has(r.rule_id) && sameRule(r, rule));
