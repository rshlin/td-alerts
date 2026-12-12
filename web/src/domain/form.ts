import { FIELDS, OPERATORS, PARAM_TEXT, indicatorSpec } from './catalog';
import { isEval } from './backtest';
import { plainNumber } from './numbers';
import { classOf, parts } from './rule-class';
import type {
  Comparison,
  Condition,
  Indicator,
  Interval,
  Operand,
  Operator,
  RuleInput,
} from './types';

export type Side =
  | { kind: 'price' }
  | { kind: 'value'; value: string }
  | { kind: 'field'; field: string; custom?: boolean }
  | {
      kind: 'indicator';
      name: string;
      interval: Interval;
      params: Record<string, string>;
      output?: string;
    };

export type SideKind = Side['kind'];
export type SideName = 'left' | 'right';

export interface Row {
  left: Side;
  op: Operator;
  right: Side;
}

export interface FormModel {
  symbols: string[];
  name: string;
  join: 'all' | 'any';
  rows: Row[];
}

export type FormErrors = Record<string, string>;

const SIDES: SideName[] = ['left', 'right'];

const blankValue = (): Side => ({ kind: 'value', value: '' });

const texts = (params: Record<string, number | string>) =>
  Object.fromEntries(Object.entries(params).map(([key, value]) => [key, plainNumber(value)]));

/** An indicator with its usual parameters and its first line. */
export function blankIndicator(name: string, interval: Interval): Side & { kind: 'indicator' } {
  const spec = indicatorSpec(name);
  const output = spec?.lines?.[0]?.[0];
  return {
    kind: 'indicator',
    name,
    interval,
    params: texts(spec?.params ?? {}),
    ...(output ? { output } : {}),
  };
}

export const blankForm = (): FormModel => ({
  symbols: [],
  name: '',
  join: 'all',
  rows: [{ left: { kind: 'price' }, op: 'crosses_above', right: blankValue() }],
});

function toSide(o: Operand): Side {
  if ('price' in o) return { kind: 'price' };
  if ('value' in o) return { kind: 'value', value: plainNumber(o.value) };
  if ('field' in o)
    return { kind: 'field', field: o.field, custom: !FIELDS.some(([path]) => path === o.field) };
  const { name, interval, output, ...params } = o.indicator;
  const blank = blankIndicator(name, interval);
  return {
    ...blank,
    params: { ...blank.params, ...texts(params) },
    ...(output ? { output } : {}),
  };
}

function toRow(c: Condition): Row {
  if (!('left' in c)) throw new Error('The form takes only a flat rule of comparisons');
  return { left: toSide(c.left), op: c.op, right: toSide(c.right) };
}

/** Only for a flat rule: one comparison, or one all/any of comparisons. */
export const fromRule = ({ symbols, name = '', condition }: RuleInput): FormModel => ({
  symbols: [...symbols],
  name,
  join: 'any' in condition ? 'any' : 'all',
  rows: (parts(condition) ?? [condition]).map(toRow),
});

// 90,000.5 and 1,000,000 are grouped; 1,085 may mean 1.085.
const isGrouped = (t: string) =>
  /^-?\d{1,3}(,\d{3})+(\.\d+)?$/.test(t) && (t.includes('.') || t.split(',').length > 2);

/** NaN for anything that is not clearly one number: "90 000" is, "1 4" is not. */
export function toNumber(text: string): number {
  const trimmed = text.trim();
  const joined = (isGrouped(trimmed) ? trimmed.replaceAll(',', '') : trimmed).replace(
    /(\d)[\s_](?=\d{3}(\D|$))/g,
    '$1',
  );
  return joined === '' || /\s/.test(joined) ? NaN : Number(joined);
}

const isBadNumber = (text: string) => !Number.isFinite(toNumber(text));

export function toOperand(s: Side): Operand {
  if (s.kind === 'price') return { price: {} };
  if (s.kind === 'value') return { value: toNumber(s.value) };
  if (s.kind === 'field') return { field: s.field.trim() };
  const params = Object.entries(s.params).map(([key, value]) => [key, toNumber(value)]);
  return {
    indicator: {
      ...Object.fromEntries(params),
      name: s.name,
      interval: s.interval,
      ...(s.output ? { output: s.output } : {}),
    } as Indicator,
  };
}

const toComparison = ({ left, op, right }: Row): Comparison => ({
  left: toOperand(left),
  op,
  right: toOperand(right),
});

function toCondition({ join, rows }: FormModel): Condition {
  const [first, ...more] = rows.map(toComparison);
  if (first && !more.length) return first;
  const list = first ? [first, ...more] : [];
  return join === 'all' ? { all: list } : { any: list };
}

export function buildRule(model: FormModel): RuleInput {
  const name = model.name.trim();
  return { ...(name ? { name } : {}), symbols: model.symbols, condition: toCondition(model) };
}

export const isMixed = (model: FormModel) => classOf(toCondition(model)) === 'mixed';

export const sidesOf = (rows: Row[]) => rows.flatMap((row) => [row.left, row.right]);

const isDailySide = (s: Side) =>
  s.kind === 'field' || (s.kind === 'indicator' && s.interval === '1day');

function symbolsError({ symbols, rows }: FormModel) {
  if (!symbols.length) return 'Add at least one symbol';
  return symbols.some(isEval) && sidesOf(rows).some(isDailySide)
    ? 'EVAL: symbols have no daily candles, so they cannot be in a daily rule'
    : '';
}

function valueError(value: string) {
  if (!isBadNumber(value)) return '';
  const typed = value.trim();
  if (/^-?\d{1,3},\d{3}$/.test(typed))
    return `Write it without the comma: ${typed.replace(',', '')} or ${typed.replace(',', '.')}`;
  return typed.includes(',') ? 'Enter a number, with a point for decimals' : 'Enter a number';
}

const fieldError = (field: string) =>
  /^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)+$/.test(field.trim())
    ? ''
    : 'Enter the endpoint, then the path, separated by dots';

const paramError = (key: string, value: string) =>
  toNumber(value) > 0 && !isBadNumber(value)
    ? ''
    : `${PARAM_TEXT[key] ?? key}: enter a number above zero`;

function sideErrors(at: string, s: Side): [string, string][] {
  if (s.kind === 'value') return [[at, valueError(s.value)]];
  if (s.kind === 'field') return [[at, fieldError(s.field)]];
  if (s.kind === 'price') return [];
  return Object.entries(s.params).map(([key, value]) => [`${at}.${key}`, paramError(key, value)]);
}

export function checkForm(model: FormModel): FormErrors {
  const found: [string, string][] = [
    ['symbols', symbolsError(model)],
    ...model.rows.flatMap((row, index) =>
      SIDES.flatMap((side) => sideErrors(`${index}.${side}`, row[side])),
    ),
  ];
  return Object.fromEntries(found.filter(([, message]) => message));
}

// A new indicator follows the rest of the rule, so a daily rule does not start out mixed.
function usualInterval(others: Side[]): Interval {
  if (others.some((s) => s.kind === 'field')) return '1day';
  return others.findLast((s) => s.kind === 'indicator')?.interval ?? '5min';
}

function sideOfKind(kind: SideKind, side: SideName, others: Side[]): Side {
  if (kind === 'indicator')
    return blankIndicator(side === 'left' ? 'rsi' : 'sma', usualInterval(others));
  if (kind === 'field') return { kind, field: FIELDS[0]?.[0] ?? '' };
  return kind === 'value' ? blankValue() : { kind };
}

// The same on every candle the engine compares, so it can never cross.
const isFixed = (s: Side) => s.kind === 'value' || s.kind === 'field';

function uncrossed(op: Operator): Operator {
  if (op === 'crosses_above') return 'gt';
  return op === 'crosses_below' ? 'lt' : op;
}

/** Two fixed sides never cross, so a crossing is not offered between them. */
export const operatorsFor = ({ left, right }: Row) =>
  isFixed(left) && isFixed(right) ? OPERATORS.filter(([op]) => op === uncrossed(op)) : OPERATORS;

function settled(row: Row): Row {
  const right = row.left.kind === 'price' && row.right.kind === 'price' ? blankValue() : row.right;
  const op = isFixed(row.left) && isFixed(right) ? uncrossed(row.op) : row.op;
  return { left: row.left, op, right };
}

export function changeKind(
  model: FormModel,
  row: number,
  side: SideName,
  kind: SideKind,
): FormModel {
  const others = model.rows.flatMap((r, index) =>
    SIDES.filter((name) => index !== row || name !== side).map((name) => r[name]),
  );
  const next = sideOfKind(kind, side, others);
  return {
    ...model,
    rows: model.rows.map((r, index) => (index === row ? settled({ ...r, [side]: next }) : r)),
  };
}

export const changeRow = (model: FormModel, row: number, change: Partial<Row>): FormModel => ({
  ...model,
  rows: model.rows.map((r, index) => (index === row ? { ...r, ...change } : r)),
});

export const removeRow = (model: FormModel, row: number): FormModel => ({
  ...model,
  rows: model.rows.filter((_, index) => index !== row),
});

const daily = (s: Side): Side => (s.kind === 'indicator' ? { ...s, interval: '1day' } : s);

export const allDaily = (model: FormModel): FormModel => ({
  ...model,
  rows: model.rows.map((row) => ({ ...row, left: daily(row.left), right: daily(row.right) })),
});

export const dropDaily = (model: FormModel): FormModel => ({
  ...model,
  rows: model.rows.filter((row) => !sidesOf([row]).some(isDailySide)),
});

export const addRow = (model: FormModel): FormModel => ({
  ...model,
  rows: [
    ...model.rows,
    {
      left: blankIndicator('rsi', usualInterval(sidesOf(model.rows))),
      op: 'lt',
      right: blankValue(),
    },
  ],
});

const cleanSymbol = (t: string) => (/^eval:/i.test(t) ? `EVAL:${t.slice(5)}` : t.toUpperCase());

/** Takes one symbol or a pasted list. An EVAL: name may hold spaces, so there only `,` and `;` split. */
export function addSymbols(model: FormModel, rawText: string): FormModel {
  const separator = /^\s*eval:/i.test(rawText) ? /[,;\n]+/ : /[,;\s]+/;
  const typed = rawText
    .replace(/\s*\/\s*/g, '/')
    .split(separator)
    .map((part) => cleanSymbol(part.trim()))
    .filter(Boolean);
  return { ...model, symbols: [...new Set([...model.symbols, ...typed])] };
}
