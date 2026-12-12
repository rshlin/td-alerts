import { useRef, type CSSProperties, type ReactNode } from 'react';

import type { DeskSnapshot, DeskStore } from '../desk/store';
import { firedAt } from '../domain/alerts';
import { EXAMPLES } from '../domain/catalog';
import { sameDay } from '../domain/time';
import type { RuleInput } from '../domain/types';
import { AlertsPanel } from './AlertsPanel';
import { Icon } from './icons';
import { lastAnswer } from './LiveBadge';
import { Button, LinkButton, Note, ruleIn } from './parts';
import { RulesPanel } from './RulesPanel';
import type { Search } from './search';

interface DeskPageProps {
  desk: DeskSnapshot;
  store: DeskStore;
  search: Search;
  limit: number;
  onMore: () => void;
  onClearSearch: () => void;
  onNewRule: (example?: RuleInput) => void;
  onOpenRule: (id: string, backtest?: boolean) => void;
  onOpenAlert: (id: string) => void;
}

const Heading = ({ children }: { children?: ReactNode }) => (
  <div className="td-title">
    <h1 className="page-title">Alerts</h1>
    {children}
  </div>
);

const NoAnswer = ({ trying, onTry }: { trying: boolean; onTry: () => void }) => (
  <div className="cells">
    <div className="cell td-empty">
      <h2 className="cell-title">The alert engine does not answer</h2>
      <p>
        Your alerts and rules are not shown because they could not be loaded. This page keeps
        trying.
      </p>
      <Button onClick={onTry}>{trying ? 'Trying…' : 'Try now'}</Button>
    </div>
  </div>
);

const Loading = () => (
  <div className="cells td-panels" aria-busy="true" aria-label="Loading alerts and rules">
    {['alerts', 'rules'].map((panel) => (
      <div key={panel} className="cell">
        {[60, 90, 75, 85, 70].map((width) => (
          <div key={width} className="td-bone" style={{ '--w': `${width}%` } as CSSProperties} />
        ))}
      </div>
    ))}
  </div>
);

function Notes({ desk, onDismiss }: { desk: DeskSnapshot; onDismiss: () => void }) {
  return (
    <>
      {desk.down !== null && (
        <Note tone="warning">
          {`No answer from the engine since ${lastAnswer(desk)}. What you see may be out of date; missed alerts will appear once it is back.`}
        </Note>
      )}
      {desk.down === null && desk.feed && (
        <Note tone="warning">
          Prices are not arriving now, so intraday rules cannot fire. Daily rules are not affected.
        </Note>
      )}
      {desk.twins > 1 && (
        <Note tone="warning">
          {`The connection sent your rule more than once: ${desk.twins} identical rules are being watched, and each one fires. Delete the ones you do not need.`}
          <LinkButton onClick={onDismiss}>Dismiss</LinkButton>
        </Note>
      )}
    </>
  );
}

function EmptyDesk({
  desk,
  store,
  onNewRule,
}: Pick<DeskPageProps, 'desk' | 'store' | 'onNewRule'>) {
  return (
    <div className="cells">
      <div className="cell td-empty">
        <Icon name="bell" />
        <h2 className="cell-title">No rules yet</h2>
        <p>
          A rule names symbols and a condition. When the condition becomes true for a symbol, you
          get one alert here.
        </p>
        <Button look="btn-primary" onClick={() => onNewRule()}>
          New rule
        </Button>
        <p className="td-dim">Or start from an example:</p>
        <div className="td-examples">
          {EXAMPLES.map(({ title, rule }) => (
            <Button key={title} look="btn-outline btn-sm" onClick={() => onNewRule(rule)}>
              {title}
            </Button>
          ))}
        </div>
        <p className="td-dim">
          {`You are looking at “${desk.user}”. Expected something here? `}
          <LinkButton onClick={store.leave}>Switch user</LinkButton>
        </p>
      </div>
    </div>
  );
}

function Stats({ desk }: { desk: DeskSnapshot }) {
  const [last] = desk.alerts;
  const firedToday = desk.alerts.filter((a) => sameDay(a.detected_at, desk.now)).length;
  const lastAt = last && firedAt(last, ruleIn(desk, last.rule_id), desk.now);
  return (
    <div className="cells td-stats">
      <div className="cell">
        <p className="stat">{firedToday}</p>
        <p className="td-dim">Fired today</p>
      </div>
      <div className="cell">
        <p className="stat">{desk.rules.length}</p>
        <p className="td-dim">{desk.rules.length === 1 ? 'Rule watched' : 'Rules watched'}</p>
      </div>
      <div className="cell">
        <p className="cell-title">{last ? last.symbol : 'Nothing yet'}</p>
        <p className="td-dim">{lastAt ? `Last alert, ${lastAt}` : 'Last alert'}</p>
      </div>
    </div>
  );
}

export function DeskPage(props: DeskPageProps) {
  const { desk, store, search, limit, onMore, onClearSearch, onNewRule, onOpenRule, onOpenAlert } =
    props;
  const newRule = useRef<HTMLButtonElement>(null);

  if (!desk.loaded)
    return (
      <>
        <Heading />
        {desk.down === null ? (
          <Loading />
        ) : (
          <NoAnswer trying={desk.trying} onTry={() => void store.tick()} />
        )}
      </>
    );

  const empty = !desk.rules.length && !desk.alerts.length;

  function markSeen(ids: string[]) {
    store.markSeen(ids);
    newRule.current?.focus({ preventScroll: true });
  }

  return (
    <>
      <Heading>
        {!empty && (
          <Button ref={newRule} look="btn-primary" onClick={() => onNewRule()}>
            New rule
          </Button>
        )}
      </Heading>
      <Notes desk={desk} onDismiss={store.dismissTwins} />
      {empty ? (
        <EmptyDesk desk={desk} store={store} onNewRule={onNewRule} />
      ) : (
        <>
          <Stats desk={desk} />
          <div className="cells td-panels">
            <AlertsPanel
              desk={desk}
              search={search}
              limit={limit}
              onMore={onMore}
              onOpen={onOpenAlert}
              onSeen={markSeen}
              onClearSearch={onClearSearch}
            />
            <RulesPanel desk={desk} search={search} onNew={() => onNewRule()} onOpen={onOpenRule} />
          </div>
        </>
      )}
    </>
  );
}
