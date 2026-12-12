import { useState } from 'react';
import { flushSync } from 'react-dom';

import type { DeskSnapshot, DeskStore } from '../desk/store';
import { ruleIn } from './parts';

interface RuleView {
  kind: 'rule';
  id: string;
  // Asked for together with its backtest.
  backtest: boolean;
}

export type DrawerView = { kind: 'alert'; id: string; over?: RuleView } | RuleView;

interface DrawerOptions {
  desk: DeskSnapshot;
  store: DeskStore;
  say: (message: string) => void;
}

const focusNewRule = () => document.querySelector<HTMLElement>('[data-new-rule]')?.focus();

/** What is open over the desk: an alert, a rule, or an alert over its rule. */
export function useDrawer({ desk, store, say }: DrawerOptions) {
  const [view, setView] = useState<DrawerView | null>(null);

  function openAlert(id: string) {
    if (desk.fresh.has(id)) store.markSeen([id]);
    setView({ kind: 'alert', id, over: view?.kind === 'rule' ? view : undefined });
  }

  function openRule(id: string, backtest = false) {
    if (ruleIn(desk, id)) setView({ kind: 'rule', id, backtest });
    else say('This rule was deleted.');
  }

  function close() {
    flushSync(() => setView(null));
    // why: what opened it may be gone from the desk, the row of a deleted rule for one
    if (document.activeElement === document.body) focusNewRule();
  }

  function deleted(id: string) {
    // why: the trader may have left for another drawer when the rule was gone before the answer
    flushSync(() => setView((now) => (now?.kind === 'rule' && now.id === id ? null : now)));
    if (!document.querySelector('.td-drawer')) focusNewRule();
    say('Rule deleted. Its alerts stay.');
  }

  return { view, setView, openAlert, openRule, close, deleted };
}

export type DrawerControl = ReturnType<typeof useDrawer>;
