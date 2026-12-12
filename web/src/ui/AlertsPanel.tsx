import { useLayoutEffect, useRef, useState } from 'react';
import { flushSync } from 'react-dom';

import type { DeskSnapshot } from '../desk/store';
import { bundles, isNews } from '../domain/alerts';
import { plural } from '../domain/rule-text';
import { zone } from '../domain/time';
import type { Alert } from '../domain/types';
import { AlertRow, Badge, LinkButton, ruleTitle } from './parts';
import { refocus } from './row-focus';
import type { Search } from './search';

interface ItemProps {
  desk: DeskSnapshot;
  run: Alert[];
  open: boolean;
  onToggle: () => void;
  onOpen: (id: string) => void;
}

function AlertItem({ desk, run, open, onToggle, onOpen }: ItemProps) {
  const [latest] = run;
  if (!latest) return null;
  const isBundle = run.length > 1;
  return (
    <li className={isBundle && open ? 'td-bundle' : undefined}>
      <AlertRow
        desk={desk}
        alert={latest}
        bundle={isBundle ? { alerts: run, open } : undefined}
        onClick={isBundle ? onToggle : () => onOpen(latest.alert_id)}
      />
      {isBundle &&
        open &&
        run.map((a) => (
          <AlertRow key={a.alert_id} desk={desk} alert={a} onClick={() => onOpen(a.alert_id)} />
        ))}
    </li>
  );
}

const countNew = (desk: DeskSnapshot, alerts: Alert[]) =>
  alerts.filter((a) => desk.fresh.has(a.alert_id)).length;

function NoAlerts({ desk, search }: { desk: DeskSnapshot; search: Search }) {
  if (desk.alerts.length)
    return (
      <div className="td-none">
        <p className="td-dim">{`No alerts match “${search.text}”.`}</p>
      </div>
    );
  return (
    <div className="td-none">
      <p className="cell-title">Nothing has fired yet</p>
      <p className="td-dim">{`${plural(desk.rules.length, 'rule')} being watched.`}</p>
    </div>
  );
}

interface AlertListProps {
  desk: DeskSnapshot;
  alerts: Alert[];
  limit: number;
  onMore: () => void;
  onOpen: (id: string) => void;
}

function AlertList({ desk, alerts, limit, onMore, onOpen }: AlertListProps) {
  const [opened, setOpened] = useState<ReadonlySet<string>>(new Set());
  const list = useRef<HTMLUListElement>(null);
  const focused = useRef<HTMLElement>(null);
  const runs = bundles(alerts);
  const below = runs.slice(limit).flat();
  const belowNew = countNew(desk, below);

  useLayoutEffect(() => {
    const row = focused.current;
    if (!row || row.isConnected) return;
    focused.current = null;
    refocus(row);
  });

  function toggle(key: string) {
    const next = new Set(opened);
    if (!next.delete(key)) next.add(key);
    setOpened(next);
  }

  function more() {
    flushSync(onMore);
    list.current?.children[limit]?.querySelector('button')?.focus({ preventScroll: true });
  }

  return (
    <>
      <ul
        className="td-list"
        ref={list}
        onFocus={(e) => {
          focused.current = e.target;
        }}
        onBlur={() => {
          focused.current = null;
        }}
      >
        {runs.slice(0, limit).map((run) => {
          // why: the oldest alert stays the same while a bundle grows, and so do its row and focus
          const key = run.at(-1)?.alert_id ?? '';
          return (
            <AlertItem
              key={key}
              desk={desk}
              run={run}
              open={opened.has(key)}
              onToggle={() => toggle(key)}
              onOpen={onOpen}
            />
          );
        })}
      </ul>
      {below.length > 0 && (
        <div className="td-more">
          <LinkButton onClick={more}>
            {`Show more (${below.length}${belowNew ? `, ${belowNew} new` : ''})`}
          </LinkButton>
        </div>
      )}
    </>
  );
}

interface AlertsPanelProps {
  desk: DeskSnapshot;
  search: Search;
  limit: number;
  onMore: () => void;
  onOpen: (id: string) => void;
  onSeen: (ids: string[]) => void;
  onClearSearch: () => void;
}

export function AlertsPanel(props: AlertsPanelProps) {
  const { desk, search, limit, onMore, onOpen, onSeen, onClearSearch } = props;
  const found = desk.alerts.filter((a) =>
    search.hit(a.symbol, ruleTitle(desk, a.rule_id), isNews(a) ? String(a.values?.title) : ''),
  );
  const unread = countNew(desk, found);
  const outside = desk.fresh.size - unread;
  return (
    <section className="cell td-panel" aria-label="Alerts">
      <div className="td-panel-head">
        <h2 className="cell-title">Fired</h2>
        {unread > 0 && (
          <>
            <Badge tone="accent">{`${unread} new`}</Badge>
            <LinkButton onClick={() => onSeen(found.map((a) => a.alert_id))}>
              Mark as seen
            </LinkButton>
          </>
        )}
        <span className="td-dim td-zone">{`Times in ${zone(desk.now)}`}</span>
      </div>
      {outside > 0 && (
        <p className="td-outside">
          {`${plural(outside, 'new alert')} outside this search. `}
          <LinkButton onClick={onClearSearch}>Clear search</LinkButton>
        </p>
      )}
      {found.length ? (
        <AlertList desk={desk} alerts={found} limit={limit} onMore={onMore} onOpen={onOpen} />
      ) : (
        <NoAlerts desk={desk} search={search} />
      )}
    </section>
  );
}
