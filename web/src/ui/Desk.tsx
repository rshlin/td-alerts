import { useRef, useState, type RefObject } from 'react';

import type { DeskSnapshot, DeskStore } from '../desk/store';
import { titleOf } from '../domain/rule-text';
import { AlertDetail } from './AlertDetail';
import { DeskPage } from './DeskPage';
import { Drawer } from './Drawer';
import { Icon } from './icons';
import { LiveBadge } from './LiveBadge';
import { LinkButton, ruleIn } from './parts';
import { searchFor } from './search';
import { useFlash } from './use-flash';
import { useSeen } from './use-seen';

export type DrawerView =
  { kind: 'alert'; id: string; back?: string } | { kind: 'rule'; id: string } | { kind: 'form' };

const FIRST_ROWS = 12;
const MORE_ROWS = 24;

interface OpenDrawerProps {
  desk: DeskSnapshot;
  view: DrawerView;
  onView: (view: DrawerView | null) => void;
  onOpenRule: (id: string) => void;
}

function OpenDrawer({ desk, view, onView, onOpenRule }: OpenDrawerProps) {
  const close = () => onView(null);
  if (view.kind === 'form')
    return (
      <Drawer label="New rule" wide onClose={close}>
        <h2 className="page-title">New rule</h2>
      </Drawer>
    );
  if (view.kind === 'rule') {
    const rule = ruleIn(desk, view.id);
    const title = rule ? titleOf(rule) : 'This rule was deleted';
    return (
      <Drawer label={`Rule ${title}`} wide onClose={close}>
        <h2 className="page-title td-clamp">{title}</h2>
      </Drawer>
    );
  }
  const alert = desk.alerts.find((a) => a.alert_id === view.id);
  const { back } = view;
  const onBack = back === undefined ? undefined : () => onOpenRule(back);
  return (
    alert && (
      <Drawer label="Alert" onClose={close} onBack={onBack}>
        <AlertDetail desk={desk} alert={alert} onBack={onBack} onOpenRule={onOpenRule} />
      </Drawer>
    )
  );
}

interface HeadProps {
  desk: DeskSnapshot;
  text: string;
  scrolled: boolean;
  onSearch: (text: string) => void;
  onTop: () => void;
}

const Head = ({ desk, text, scrolled, onSearch, onTop }: HeadProps) => (
  <header className="app-head td-head">
    <label className="td-search">
      <Icon name="search" />
      <input
        type="search"
        placeholder="Search alerts and rules…"
        aria-label="Search by symbol or rule name"
        value={text}
        onChange={(e) => onSearch(e.target.value)}
      />
    </label>
    {scrolled && desk.fresh.size > 0 && (
      <button type="button" className="badge td-to-top" data-tone="accent" onClick={onTop}>
        {`${desk.fresh.size} new`}
      </button>
    )}
    <div className="td-live" role="status">
      <LiveBadge desk={desk} />
    </div>
  </header>
);

const toTop = (frame: RefObject<HTMLElement | null>) => frame.current?.scrollTo({ top: 0 });

export function Desk({ desk, store }: { desk: DeskSnapshot; store: DeskStore }) {
  const [view, setView] = useState<DrawerView | null>(null);
  const [{ text, limit }, setList] = useState({ text: '', limit: FIRST_ROWS });
  const [scrolled, setScrolled] = useState(false);
  const [flashes, say] = useFlash();
  const frame = useRef<HTMLDivElement>(null);
  const search = (next: string) => setList({ text: next, limit: FIRST_ROWS });
  useSeen(frame, !view && desk.fresh.size > 0, (ids) => store.markSeen(ids, true));

  function openAlert(id: string) {
    if (desk.fresh.has(id)) store.markSeen([id]);
    setView({ kind: 'alert', id });
  }

  function openRule(id: string) {
    if (ruleIn(desk, id)) setView({ kind: 'rule', id });
    else say('This rule was deleted.');
  }

  return (
    <>
      <div
        ref={frame}
        className="td-scroll"
        onScroll={(e) => setScrolled(e.currentTarget.scrollTop > 0)}
      >
        <div className="app td-app">
          <nav className="app-nav" aria-label="Sections">
            <div className="td-user">
              <p className="app-user" title={desk.user}>
                {desk.user}
              </p>
              <LinkButton onClick={store.leave}>Switch user</LinkButton>
            </div>
            <button type="button" aria-current="page" onClick={() => toTop(frame)}>
              <Icon name="home" />
              Home
            </button>
          </nav>
          <div className="app-main">
            <Head
              desk={desk}
              text={text}
              scrolled={scrolled}
              onSearch={search}
              onTop={() => toTop(frame)}
            />
            <main className="td-page">
              <DeskPage
                desk={desk}
                store={store}
                search={searchFor(text)}
                limit={limit}
                onMore={() => setList({ text, limit: limit + MORE_ROWS })}
                onClearSearch={() => search('')}
                onNewRule={() => setView({ kind: 'form' })}
                onOpenRule={openRule}
                onOpenAlert={openAlert}
              />
            </main>
          </div>
        </div>
      </div>
      {view && (
        <OpenDrawer
          key={JSON.stringify(view)}
          desk={desk}
          view={view}
          onView={setView}
          onOpenRule={openRule}
        />
      )}
      <div className="td-flash" aria-live="polite">
        {flashes.map(({ id, message }) => (
          <div key={id}>{message}</div>
        ))}
      </div>
    </>
  );
}
