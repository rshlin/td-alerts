import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { flushSync } from 'react-dom';

import type { DeskSnapshot, DeskStore } from '../desk/store';
import { firedAt, isNews } from '../domain/alerts';
import { classOf, needsNews, operands, pace } from '../domain/rule-class';
import { capital, rowTitle, titleOf } from '../domain/rule-text';
import { zone } from '../domain/time';
import type { Condition, Rule } from '../domain/types';
import { valueRows } from '../domain/values';
import { Backtest } from './Backtest';
import { DeleteDialog } from './DeleteDialog';
import { Drawer } from './Drawer';
import {
  Button,
  ConditionTree,
  LinkButton,
  RuleBadge,
  ruleIn,
  ruleTitle,
  Ticker,
  Tickers,
  ValueLine,
} from './parts';

const FIRST_SYMBOLS = 12;
const FIRST_ALERTS = 8;

function firesWhen(condition: Condition) {
  if (!operands(condition).some((o) => 'news' in o))
    return `${capital(pace(classOf(condition)))}. It can fire again only after the condition has been false.`;
  const each = 'Fires once for each new press release';
  if ('news' in condition) return `${each}.`;
  return needsNews(condition)
    ? `${each} while the rest of the condition holds.`
    : `${each}, and when the rest of the condition becomes true.`;
}

function Symbols({ rule }: { rule: Rule }) {
  const [all, setAll] = useState(false);
  const line = useRef<HTMLDivElement>(null);

  function showAll() {
    setAll(true);
    line.current?.focus({ preventScroll: true });
  }

  return (
    <div ref={line} className="td-line" tabIndex={-1}>
      <Tickers symbols={rule.symbols} max={all ? Infinity : FIRST_SYMBOLS} />
      <RuleBadge rule={rule} />
      {rule.symbols.length > FIRST_SYMBOLS && !all && (
        <LinkButton onClick={showAll}>Show all symbols</LinkButton>
      )}
    </div>
  );
}

interface FiredProps {
  desk: DeskSnapshot;
  rule: Rule;
  onOpen: (id: string) => void;
}

function Fired({ desk, rule, onOpen }: FiredProps) {
  const [all, setAll] = useState(false);
  const [opened, setOpened] = useState('');
  const list = useRef<HTMLUListElement>(null);
  const focused = useRef<HTMLElement>(null);
  const fired = desk.alerts.filter((a) => a.rule_id === rule.rule_id);

  useLayoutEffect(() => {
    if (!focused.current || focused.current.isConnected) return;
    focused.current = null;
    list.current
      ?.querySelector<HTMLElement>('li:last-child button')
      ?.focus({ preventScroll: true });
  });

  function showAll() {
    flushSync(() => setAll(true));
    list.current?.querySelectorAll('button')[FIRST_ALERTS]?.focus({ preventScroll: true });
  }

  return (
    <section className="td-sec">
      <div className="td-panel-head">
        <h3 className="cell-title">Its alerts</h3>
        {fired.length > 0 && <span className="td-dim td-zone">{`Times in ${zone(desk.now)}`}</span>}
      </div>
      {fired.length > 0 ? (
        <ul
          ref={list}
          className="td-list"
          onFocus={(e) => {
            focused.current = e.target;
          }}
          onBlur={() => {
            focused.current = null;
          }}
        >
          {fired.slice(0, all ? undefined : FIRST_ALERTS).map((a) => (
            <li key={a.alert_id}>
              <button
                type="button"
                className="td-row td-alert"
                data-autofocus={a.alert_id === opened || undefined}
                onClick={() => {
                  setOpened(a.alert_id);
                  onOpen(a.alert_id);
                }}
              >
                <Ticker symbol={a.symbol} />
                <span className="td-main">
                  {isNews(a) ? (
                    <b>{String(a.values?.title)}</b>
                  ) : (
                    valueRows(a.values, rule)
                      .slice(0, 2)
                      .map((row) => <ValueLine key={row.label} {...row} />)
                  )}
                </span>
                <time>{firedAt(a, rule, desk.now)}</time>
              </button>
            </li>
          ))}
        </ul>
      ) : (
        <p className="td-dim">Not fired yet.</p>
      )}
      {fired.length > FIRST_ALERTS && !all && (
        <LinkButton onClick={showAll}>{`Show ${fired.length - FIRST_ALERTS} earlier`}</LinkButton>
      )}
    </section>
  );
}

function Gone({ onClose }: { onClose: () => void }) {
  const title = useRef<HTMLHeadingElement>(null);
  useEffect(() => title.current?.closest<HTMLElement>('.td-drawer')?.focus(), []);
  return (
    <>
      <h2 ref={title} className="page-title">
        This rule was deleted
      </h2>
      <p>It no longer fires. Its past alerts stay on the desk.</p>
      <Button look="btn-outline td-start" onClick={onClose}>
        Close
      </Button>
    </>
  );
}

interface RulePageProps {
  desk: DeskSnapshot;
  store: DeskStore;
  id: string;
  backtest: boolean;
  // One of its alerts is open over it: the page waits as it is.
  covered: boolean;
  onOpenAlert: (id: string) => void;
  onClose: () => void;
  onDeleted: () => void;
}

export function RulePage(props: RulePageProps) {
  const { desk, store, id, backtest, covered, onOpenAlert, onClose, onDeleted } = props;
  const [asking, setAsking] = useState(false);
  const rule = ruleIn(desk, id);
  const dialog = rule && asking && (
    <DeleteDialog
      store={store}
      rule={rule}
      unsure={desk.unsure === id}
      onKeep={() => setAsking(false)}
      onDeleted={onDeleted}
    />
  );
  return (
    <Drawer
      label={`Rule ${rule ? titleOf(rule) : ruleTitle(desk, id)}`}
      wide
      covered={covered}
      over={dialog}
      onClose={onClose}
    >
      {rule ? (
        <>
          <Symbols rule={rule} />
          <h2 className="page-title">{rowTitle(rule)}</h2>
          <ConditionTree condition={rule.condition} />
          <p className="td-dim">{firesWhen(rule.condition)}</p>
          <Backtest store={store} rule={rule} atOnce={backtest} covered={covered} />
          <Fired desk={desk} rule={rule} onOpen={onOpenAlert} />
          <div className="td-sec">
            <Button data-tone="danger" onClick={() => setAsking(true)}>
              Delete rule
            </Button>
          </div>
        </>
      ) : (
        <Gone onClose={onClose} />
      )}
    </Drawer>
  );
}
