import { useEffect, useEffectEvent, useRef, useState } from 'react';
import { flushSync } from 'react-dom';

import type { DeskStore } from '../desk/store';
import { backtestRemarks, isEval, whyNoTest } from '../domain/backtest';
import { day } from '../domain/time';
import type { BacktestAlert, Rule } from '../domain/types';
import { valueRows } from '../domain/values';
import { Bones, Button, LinkButton, Note, Segmented, Ticker } from './parts';

type Days = '30' | '90' | '365';

const WINDOWS: [Days, string][] = [
  ['30', '30 days'],
  ['90', '90 days'],
  ['365', '365 days'],
];

const FIRST_ROWS = 8;

type Outcome =
  | { state: 'idle' | 'running' }
  | { state: 'failed'; message: string }
  | { state: 'done'; alerts: BacktestAlert[] };

type Test = Outcome & { days: Days };

function useBacktest(store: DeskStore, id: string, atOnce: boolean) {
  const [test, setTest] = useState<Test>({
    days: '30',
    state: atOnce ? 'running' : 'idle',
  });
  const runs = useRef(0);

  async function ask(days: Days) {
    runs.current += 1;
    const own = runs.current;
    const answer = await store.backtest(id, Number(days));
    if (own !== runs.current || 'gone' in answer) return;
    setTest(
      'failed' in answer
        ? { days, state: 'failed', message: answer.failed }
        : { days, state: 'done', alerts: answer.alerts },
    );
  }

  function run(days: Days) {
    setTest({ days, state: 'running' });
    void ask(days);
  }

  const start = useEffectEvent(() => void ask('30'));
  useEffect(() => {
    if (atOnce) start();
  }, [atOnce]);

  const pick = (days: Days) =>
    test.state === 'idle' ? setTest({ days, state: 'idle' }) : run(days);

  return { test, pick, run: () => run(test.days) };
}

function Firings({ alerts }: { alerts: BacktestAlert[] }) {
  const [all, setAll] = useState(false);
  const body = useRef<HTMLTableSectionElement>(null);

  function showAll() {
    flushSync(() => setAll(true));
    body.current?.querySelectorAll('tr')[FIRST_ROWS]?.focus({ preventScroll: true });
  }

  return (
    <>
      <div className="td-table">
        <table>
          <thead>
            <tr>
              <th>Date</th>
              <th>Symbol</th>
              <th>Values</th>
            </tr>
          </thead>
          <tbody ref={body}>
            {alerts.slice(0, all ? undefined : FIRST_ROWS).map((alert, index) => (
              <tr key={index} tabIndex={-1}>
                <td>{day(alert.triggered_at)}</td>
                <td>
                  <Ticker symbol={alert.symbol} />
                </td>
                <td>
                  {valueRows(alert.values).map(({ label, text }) => (
                    <span key={label} className="td-val">
                      {`${label} `}
                      <span className="num">{text}</span>
                    </span>
                  ))}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {alerts.length > FIRST_ROWS && !all && (
        <LinkButton onClick={showAll}>{`Show all ${alerts.length}`}</LinkButton>
      )}
    </>
  );
}

interface ResultProps {
  rule: Rule;
  days: Days;
  alerts: BacktestAlert[];
}

function Result({ rule, days, alerts }: ResultProps) {
  const remarks = backtestRemarks(rule, alerts).map((text) => <p key={text}>{text}</p>);
  if (!alerts.length)
    return (
      <>
        <p className="cell-title">{`Would not have fired in ${days} trading days`}</p>
        <p>
          Either the condition never became true, or it was already true before the window began and
          stayed true, or a symbol is unknown to Twelve Data.
        </p>
        {remarks}
      </>
    );
  const counts = rule.symbols
    .filter((symbol) => !isEval(symbol))
    .map((symbol) => `${symbol} ${alerts.filter((a) => a.symbol === symbol).length}`);
  return (
    <>
      <div className="td-result">
        <p className="stat">{alerts.length}</p>
        <p className="td-dim">
          {`${alerts.length === 1 ? 'alert' : 'alerts'} in ${days} trading days`}
          {counts.length > 1 && (
            <>
              <br />
              {counts.join(', ')}
            </>
          )}
        </p>
      </div>
      {remarks}
      <Firings alerts={[...alerts].reverse()} />
    </>
  );
}

function Outcome({ rule, test, onRun }: { rule: Rule; test: Test; onRun: () => void }) {
  const { days } = test;
  switch (test.state) {
    case 'idle':
      return (
        <>
          <p className="td-dim">
            {`See when this rule would have fired over the last ${days} trading days.`}
          </p>
          <Button look="btn-primary td-start" onClick={onRun}>
            Backtest
          </Button>
        </>
      );
    case 'running':
      return (
        <div aria-busy="true">
          <p className="td-dim">{`Checking the last ${days} trading days…`}</p>
          <Bones widths={[80, 95, 70]} />
        </div>
      );
    case 'failed':
      return (
        <Note tone="warning">
          <p className="td-strong">The backtest did not run</p>
          <p>{test.message}</p>
          <Button look="btn-outline btn-sm" onClick={onRun}>
            Try again
          </Button>
        </Note>
      );
    case 'done':
      return <Result rule={rule} days={days} alerts={test.alerts} />;
  }
}

interface BacktestProps {
  store: DeskStore;
  rule: Rule;
  // Runs as soon as it is shown.
  atOnce: boolean;
  covered: boolean;
}

export function Backtest({ store, rule, atOnce, covered }: BacktestProps) {
  const why = whyNoTest(rule);
  const { test, pick, run } = useBacktest(store, rule.rule_id, atOnce && !why);
  const box = useRef<HTMLElement>(null);

  const showTest = useEffectEvent(() => {
    if (covered) return;
    if (test.state === 'running') box.current?.scrollIntoView({ block: 'nearest' });
    if (test.state === 'done')
      box.current?.querySelector('tbody tr')?.scrollIntoView({ block: 'nearest' });
  });
  useEffect(() => showTest(), [test]);

  function runFromButton() {
    // why: the pressed button goes away
    box.current?.querySelector<HTMLElement>('[aria-checked=true]')?.focus({ preventScroll: true });
    run();
  }

  return (
    <section ref={box} className="td-sec" aria-live="polite">
      <div className="td-panel-head">
        <h3 className="cell-title">Backtest</h3>
        {!why && (
          <Segmented
            label="Window in trading days"
            options={WINDOWS}
            value={test.days}
            onChange={pick}
          />
        )}
      </div>
      {why ? <Note>{why}</Note> : <Outcome rule={rule} test={test} onRun={runFromButton} />}
    </section>
  );
}
