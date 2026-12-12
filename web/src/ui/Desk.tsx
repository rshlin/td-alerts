import { useRef, useState, type RefObject } from 'react';

import type { DeskSnapshot, DeskStore } from '../desk/store';
import { titleOf } from '../domain/rule-text';
import { AlertDetail } from './AlertDetail';
import { DeskPage } from './DeskPage';
import { Drawer } from './Drawer';
import { Icon } from './icons';
import { LiveBadge } from './LiveBadge';
import { LinkButton, ruleIn } from './parts';
import { RuleForm } from './RuleForm';
import { searchFor } from './search';
import { useFlash } from './use-flash';
import { useRuleForm, type RuleFormControl } from './use-rule-form';
import { useSeen } from './use-seen';

export type DrawerView =
  { kind: 'alert'; id: string; back?: string } | { kind: 'rule'; id: string };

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

function FormDrawer({ form, close, startOver }: RuleFormControl) {
  return (
    form && (
      <Drawer key={form.key} label="New rule" wide bodyClass="td-form-grid" onClose={close}>
        <RuleForm session={form.session} onStartOver={form.kept ? startOver : undefined} />
      </Drawer>
    )
  );
}

interface SectionsProps {
  user: string;
  onLeave: () => void;
  onHome: () => void;
}

const Sections = ({ user, onLeave, onHome }: SectionsProps) => (
  <nav className="app-nav" aria-label="Sections">
    <div className="td-user">
      <p className="app-user" title={user}>
        {user}
      </p>
      <LinkButton onClick={onLeave}>Switch user</LinkButton>
    </div>
    <button type="button" aria-current="page" onClick={onHome}>
      <Icon name="home" />
      Home
    </button>
  </nav>
);

const toTop = (frame: RefObject<HTMLElement | null>) => frame.current?.scrollTo({ top: 0 });

export function Desk({ desk, store }: { desk: DeskSnapshot; store: DeskStore }) {
  const [view, setView] = useState<DrawerView | null>(null);
  const [{ text, limit }, setList] = useState({ text: '', limit: FIRST_ROWS });
  const [scrolled, setScrolled] = useState(false);
  const [flashes, say] = useFlash();
  const frame = useRef<HTMLDivElement>(null);
  const search = (next: string) => setList({ text: next, limit: FIRST_ROWS });
  const ruleForm = useRuleForm(store, say, () => search(''));
  useSeen(frame, !view && !ruleForm.form && desk.fresh.size > 0, (ids) =>
    store.markSeen(ids, true),
  );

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
          <Sections user={desk.user} onLeave={store.leave} onHome={() => toTop(frame)} />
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
                onNewRule={ruleForm.open}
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
      <FormDrawer {...ruleForm} />
      <div className="td-flash" aria-live="polite">
        {flashes.map(({ id, message }) => (
          <div key={id}>{message}</div>
        ))}
      </div>
    </>
  );
}
