import { indicatorSpec } from './catalog';
import { digits, shown } from './numbers';
import { operands } from './rule-class';
import { capital, keyText, operandText } from './rule-text';
import type { Alert, NewsCondition, Operand, Rule } from './types';

type Values = Alert['values'];
type AnyOperand = Operand | NewsCondition;

export interface ValueRow {
  label: string;
  text: string;
  missing: boolean;
}

// The engine also puts service values (feed_time) and the texts of a news alert there.
const isOperandKey = (key: string) =>
  key === 'price' || (!key.startsWith('news') && (/^[^(]+\(.+\)$/.test(key) || key.includes('.')));

// A value rounded to the very threshold it passed would contradict the rule.
function exact(value: unknown, limits: unknown[]) {
  const text = shown(value);
  const clashes = limits.some((limit) => limit !== value && shown(limit) === text);
  return typeof value === 'number' && clashes ? digits(value, 15) : text;
}

// The engine adds its defaults to the key of an indicator we have no list for.
function hasUnlistedKey(o: Operand, keys: string[]) {
  if (!('indicator' in o) || indicatorSpec(o.indicator.name)) return false;
  const { name, interval, output } = o.indicator;
  return keys.some(
    (key) =>
      key.split(/[.(]/)[0] === name &&
      key.includes(`(${interval}`) &&
      (!output || key.includes(`.${output}(`)),
  );
}

// The engine leaves out an operand that had no value.
function missingLabels(all: AnyOperand[], keys: string[], have: string[]) {
  const seen = new Set(have.map((label) => label.toLowerCase()));
  const labels: string[] = [];
  for (const o of all) {
    if ('value' in o || 'news' in o || hasUnlistedKey(o, keys)) continue;
    const label = capital(operandText(o));
    if (!seen.has(label.toLowerCase())) labels.push(label);
    seen.add(label.toLowerCase());
  }
  return labels;
}

export function valueRows(values: Values | undefined, rule?: Pick<Rule, 'condition'>): ValueRow[] {
  const entries = Object.entries(values ?? {}).filter(([key]) => isOperandKey(key));
  const all = rule ? operands(rule.condition) : [];
  const limits = [
    ...entries.map(([, value]) => value),
    ...all.flatMap((o) => ('value' in o ? [o.value] : [])),
  ];
  const rows = entries.map(([key, value]) => ({
    label: keyText(key),
    text: exact(value, limits),
    missing: value == null,
  }));
  const missing = missingLabels(
    all,
    entries.map(([key]) => key),
    rows.map((row) => row.label),
  ).map((label) => ({ label, text: shown(null), missing: true }));
  return [...rows, ...missing].sort(
    (a, b) => Number(b.label === 'Price') - Number(a.label === 'Price'),
  );
}
