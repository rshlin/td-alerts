import type { ComponentProps, CSSProperties, KeyboardEvent, ReactNode } from 'react';

import type { DeskSnapshot } from '../desk/store';
import { firedAt, isNews } from '../domain/alerts';
import { classOf, parts } from '../domain/rule-class';
import { capital, conditionText, rowTitle } from '../domain/rule-text';
import type { Alert, Condition, Rule } from '../domain/types';
import { valueRows, type ValueRow } from '../domain/values';

export const ruleIn = (desk: DeskSnapshot, id: string) =>
  desk.rules.find((rule) => rule.rule_id === id);

export function ruleTitle(desk: DeskSnapshot, id: string) {
  const rule = ruleIn(desk, id);
  if (rule) return rowTitle(rule);
  const name = Object.hasOwn(desk.names, id) && desk.names[id];
  return name ? `${name} (deleted)` : 'Deleted rule';
}

export function Button({
  look = 'btn-outline',
  ...rest
}: Omit<ComponentProps<'button'>, 'className'> & { look?: string }) {
  return <button type="button" className={`btn ${look}`} {...rest} />;
}

export const LinkButton = ({ className = '', ...rest }: ComponentProps<'button'>) => (
  <button type="button" className={`link ${className}`.trim()} {...rest} />
);

export const Note = ({ tone, children }: { tone?: 'warning' | 'success'; children: ReactNode }) => (
  <div className="note" data-tone={tone}>
    {children}
  </div>
);

/** Grey lines where text is being loaded. */
export const Bones = ({ widths }: { widths: number[] }) =>
  widths.map((width) => (
    <div key={width} className="td-bone" style={{ '--w': `${width}%` } as CSSProperties} />
  ));

const STEPS: Record<string, number> = {
  ArrowRight: 1,
  ArrowDown: 1,
  ArrowLeft: -1,
  ArrowUp: -1,
};

interface SegmentedProps<T extends string> {
  label: string;
  options: [value: T, text: string][];
  value: T;
  onChange: (value: T) => void;
}

export function Segmented<T extends string>({
  label,
  options,
  value,
  onChange,
}: SegmentedProps<T>) {
  function move(e: KeyboardEvent<HTMLDivElement>) {
    const step = STEPS[e.key];
    if (!step) return;
    e.preventDefault();
    const at = options.findIndex(([option]) => option === value);
    const to = (at + step + options.length) % options.length;
    const next = options[to];
    if (!next) return;
    onChange(next[0]);
    e.currentTarget.querySelectorAll('button')[to]?.focus();
  }
  return (
    <div className="seg td-seg" role="radiogroup" aria-label={label} onKeyDown={move}>
      {options.map(([option, text]) => (
        <button
          key={option}
          type="button"
          role="radio"
          aria-checked={option === value}
          tabIndex={option === value ? 0 : -1}
          onClick={() => onChange(option)}
        >
          {text}
        </button>
      ))}
    </div>
  );
}

interface BadgeProps {
  tone?: 'accent' | 'success' | 'warning';
  children: ReactNode;
}

export const Badge = ({ tone, children }: BadgeProps) => (
  <span className="badge" data-tone={tone}>
    {children}
  </span>
);

export const RuleBadge = ({ rule }: { rule: Rule }) =>
  classOf(rule.condition) === 'daily' ? (
    <Badge>Daily</Badge>
  ) : (
    <Badge tone="accent">Intraday</Badge>
  );

export const Ticker = ({ symbol }: { symbol: string }) => (
  <span className="ticker" title={symbol}>
    {symbol}
  </span>
);

export const Tickers = ({ symbols, max = 3 }: { symbols: string[]; max?: number }) => (
  <span className="td-tickers">
    {symbols.slice(0, max).map((symbol) => (
      <Ticker key={symbol} symbol={symbol} />
    ))}
    {symbols.length > max && <span className="td-dim">{`+${symbols.length - max}`}</span>}
  </span>
);

export type Pair = [label: string, value: string, mono?: boolean];

export const Pairs = ({ rows }: { rows: Pair[] }) => (
  <dl className="td-pairs">
    {rows.flatMap(([label, value, mono], index) => [
      <dt key={`label-${index}`}>{label}</dt>,
      <dd key={`value-${index}`} className={mono ? 'num' : undefined}>
        {value}
      </dd>,
    ])}
  </dl>
);

export function ConditionTree({ condition }: { condition: Condition }) {
  const list = parts(condition);
  if (!list) return <div className="td-leaf">{capital(conditionText(condition))}</div>;
  return (
    <div className="td-group">
      <p className="td-dim">{'all' in condition ? 'All of these' : 'Any of these'}</p>
      {list.map((part, index) => (
        <ConditionTree key={index} condition={part} />
      ))}
    </div>
  );
}

export const ValueLine = ({ label, text }: ValueRow) => (
  <small className="td-kv">
    <span>{label}</span>
    <span className="num">{text}</span>
  </small>
);

function AlertLine({ alert, rule }: { alert: Alert; rule?: Rule }) {
  if (isNews(alert)) return <small>{String(alert.values?.title)}</small>;
  const [first] = valueRows(alert.values, rule);
  return first ? <ValueLine {...first} /> : null;
}

function BurstLine({ count, open, latest }: { count: number; open: boolean; latest?: ValueRow }) {
  return (
    <small>
      {`Fired ${count} times, ${open ? 'hide' : 'show all'}`}
      {latest && (
        <>
          . Latest <span className="num">{latest.text}</span>
        </>
      )}
    </small>
  );
}

interface AlertRowProps {
  desk: DeskSnapshot;
  alert: Alert;
  // The alerts it stands for, newest first, when it is the head of a bundle.
  bundle?: { alerts: Alert[]; open: boolean };
  onClick: () => void;
}

export function AlertRow({ desk, alert, bundle, onClick }: AlertRowProps) {
  const rule = ruleIn(desk, alert.rule_id);
  const ids = (bundle?.alerts ?? [alert]).map((a) => a.alert_id);
  return (
    <button
      type="button"
      className="td-row td-alert"
      data-ids={JSON.stringify(ids)}
      data-new={ids.some((id) => desk.fresh.has(id)) || undefined}
      aria-expanded={bundle?.open}
      onClick={onClick}
    >
      <Ticker symbol={alert.symbol} />
      <span className="td-main">
        <b>{isNews(alert) ? 'New press release' : ruleTitle(desk, alert.rule_id)}</b>
        {bundle ? (
          <BurstLine
            count={ids.length}
            open={bundle.open}
            latest={valueRows(alert.values, rule)[0]}
          />
        ) : (
          <AlertLine alert={alert} rule={rule} />
        )}
      </span>
      <time dateTime={alert.triggered_at}>{firedAt(alert, rule, desk.now)}</time>
    </button>
  );
}
