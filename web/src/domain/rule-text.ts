import { FIELDS, INTERVALS, OPERATORS, indicatorSpec, type IndicatorSpec } from './catalog';
import { digits, plainNumber } from './numbers';
import { parts } from './rule-class';
import type { Condition, Indicator, NewsCondition, Operand, Operator, Rule } from './types';

type Params = Record<string, number | string>;

const labelIn = (list: [string, string][], key: string) =>
  list.find(([known]) => known === key)?.[1];

const spaced = (key: string) => key.replaceAll('_', ' ');

export const capital = (t: string) => t.charAt(0).toUpperCase() + t.slice(1);
export const plural = (n: number, one: string) => `${n} ${n === 1 ? one : `${one}s`}`;
export const operatorText = (op: Operator) => labelIn(OPERATORS, op) ?? op;

const fieldText = (path: string) => labelIn(FIELDS, path) ?? path;

function lineText(name: string, output: string | undefined, spec?: IndicatorSpec) {
  const line = spec?.lines
    ? labelIn(spec.lines, output || (spec.lines[0]?.[0] ?? ''))?.toLowerCase()
    : output && spaced(output);
  return line === 'macd line' || line === name ? '' : line;
}

function isUsual(name: string, key: string, value: number | string) {
  if (key === 'series_type') return true;
  return key === 'ma_type' && name === 'bbands' && String(value).toUpperCase() === 'SMA';
}

// Every parameter that is not the usual one is spelled out, so two different rules never read the same.
function indicatorText({ name, interval, output, ...rest }: Indicator) {
  const params: Params = rest;
  const spec = indicatorSpec(name);
  const main = spec ? Object.keys(spec.params) : ['time_period'];
  const numbers = main
    .map((key) => params[key] ?? spec?.params[key])
    .filter((value) => value != null)
    .map(plainNumber)
    .join('/');
  const extra = Object.entries(params)
    .filter(([key, value]) => !main.includes(key) && !isUsual(name, key, value))
    .map(([key, value]) => `${spaced(key)} ${plainNumber(value)}`);
  const series = params.series_type;
  return [
    spec?.title ?? name.toUpperCase(),
    numbers,
    lineText(name, output, spec),
    series && series !== 'close' ? `of ${series}` : '',
    `(${[labelIn(INTERVALS, interval) ?? interval, ...extra].join(', ')})`,
  ]
    .filter(Boolean)
    .join(' ');
}

export function operandText(o: Operand): string {
  if ('value' in o) return typeof o.value === 'number' ? digits(o.value, 12) : String(o.value);
  if ('price' in o) return 'price';
  if ('field' in o) return fieldText(o.field);
  if ('indicator' in o) return indicatorText(o.indicator);
  return JSON.stringify(o);
}

function newsText({ news }: NewsCondition) {
  const hours = news?.max_age_hours;
  const early = hours ? `, also from the ${plainNumber(hours)} hours before the rule was made` : '';
  return `has fresh news${early}`;
}

const nestedText = (c: Condition) =>
  (parts(c)?.length ?? 0) > 1 ? `(${conditionText(c)})` : conditionText(c);

export function conditionText(c: Condition): string {
  if ('all' in c) return c.all.map(nestedText).join(' and ');
  if ('any' in c) return c.any.map(nestedText).join(' or ');
  if ('news' in c) return newsText(c);
  return `${operandText(c.left)} ${operatorText(c.op)} ${operandText(c.right)}`;
}

function someSymbols(symbols: string[]) {
  const more = symbols.length > 3 ? ` +${symbols.length - 3}` : '';
  return symbols.slice(0, 3).join(', ') + more;
}

export const titleOf = (rule: Omit<Rule, 'rule_id'>) =>
  rule.name || `${someSymbols(rule.symbols)} ${conditionText(rule.condition)}`;

/** The title where the symbols already stand beside it. */
export const rowTitle = (rule: Omit<Rule, 'rule_id'>) =>
  rule.name || capital(conditionText(rule.condition));

function parseParam(text: string): [string, number | string] {
  const [key = '', value = ''] = text.split('=');
  return [key, Number.isNaN(Number(value)) ? value : Number(value)];
}

// The engine's keys: price, rsi(5min,series_type=close,time_period=14), earnings.earnings.0.…
export function keyText(valueKey: string): string {
  const [, name, output, interval, params = ''] =
    /^([^(.]+)(?:\.([^(]+))?\(([^,)]+)(?:,(.*))?\)$/.exec(valueKey) ?? [];
  if (!name) return valueKey === 'price' ? 'Price' : fieldText(valueKey);
  return indicatorText({
    ...Object.fromEntries(
      params
        .split(',')
        .filter((text) => text.includes('='))
        .map(parseParam),
    ),
    ...(output && output !== '*' ? { output } : {}),
    name,
    interval,
  } as Indicator);
}
