import { mergeAlerts } from '../domain/alerts';
import { rowTitle } from '../domain/rule-text';
import type { Alert, Rule } from '../domain/types';
import { madeBy, type Pending } from './pending';
import { freshIn, joinSeen, readSeen, saveSeen, seenBut, type Seen } from './seen';
import type { KeyValueStore } from './storage';

export interface DeskSnapshot {
  user: string;
  loaded: boolean;
  /** Why the last poll failed. */
  down: string | null;
  /** A poll is out while the engine is down. */
  trying: boolean;
  lastOk: number | null;
  /** Empty when prices arrive, otherwise what is wrong. */
  feed: string;
  rules: Rule[];
  alerts: Alert[];
  /** Titles by rule id, of deleted rules too. */
  names: Record<string, string>;
  fresh: ReadonlySet<string>;
  /** How many identical rules one create made; more than one is worth a warning. */
  twins: number;
  added: string | null;
  /** The rule whose delete got no answer, until the rules are read again. */
  unsure: string | null;
  /** Changes when the day does. */
  now: Date;
}

// After a create without an answer the rules are read on every poll for about a minute.
const WATCHED_POLLS = 40;

function namesOf(storage: KeyValueStore, user: string) {
  const names = storage.get(`${user}:names`);
  return names && typeof names === 'object' ? (names as Record<string, string>) : {};
}

const emptyDesk = (storage: KeyValueStore, user: string): DeskSnapshot => ({
  user,
  loaded: false,
  down: null,
  trying: false,
  lastOk: null,
  feed: '',
  rules: [],
  alerts: [],
  names: namesOf(storage, user),
  fresh: new Set(),
  twins: 0,
  added: null,
  unsure: null,
  now: new Date(),
});

/** `live` is what the desk knows; the page sees it from the next `publish` on. */
export class DeskState {
  live: DeskSnapshot;
  /** Another one for each user entered: an answer to an older one is dropped. */
  generation = 0;
  /** Counts creates and deletes: rules asked for before one are out of date. */
  edits = 0;
  beat = 0;
  watch = 0;
  readonly gone = new Set<string>();
  private shown: DeskSnapshot;
  private seen: Seen;
  private readonly listeners = new Set<() => void>();

  constructor(private readonly storage: KeyValueStore) {
    const user = storage.get('user');
    this.live = emptyDesk(storage, typeof user === 'string' ? user : '');
    this.shown = this.live;
    this.seen = readSeen(storage, this.live.user);
  }

  getSnapshot = () => this.shown;

  subscribe = (fn: () => void) => {
    this.listeners.add(fn);
    return () => void this.listeners.delete(fn);
  };

  publish = () => {
    if (this.shown === this.live) return;
    this.shown = this.live;
    for (const fn of [...this.listeners]) fn();
  };

  /** Tells later whether the desk is still the one it was now. */
  guard() {
    const { generation } = this;
    return () => generation === this.generation;
  }

  set(patch: Partial<DeskSnapshot>) {
    this.live = { ...this.live, ...patch };
  }

  open(user: string) {
    this.storage.set('user', user);
    this.live = emptyDesk(this.storage, user);
    this.seen = readSeen(this.storage, user);
    this.generation += 1;
    this.beat = 0;
    this.watch = 0;
    this.gone.clear();
    this.publish();
  }

  /** The rules are read on the next poll, and those already asked for are dropped. */
  outdateRules() {
    this.edits += 1;
    this.beat = 0;
  }

  takeRules(list: Rule[]): boolean {
    const rules = list.filter((rule) => !this.gone.has(rule.rule_id));
    if (JSON.stringify(rules) === JSON.stringify(this.live.rules)) return false;
    const titles = rules.map((rule) => [rule.rule_id, rowTitle(rule)]);
    const names = { ...this.live.names, ...Object.fromEntries(titles) };
    this.storage.set(`${this.live.user}:names`, names);
    this.set({ rules, names });
    return true;
  }

  takeAlerts(got: Alert[]): boolean {
    const alerts = mergeAlerts(this.live.alerts, got);
    // why: only a first visit in this browser has nothing "new since last time"
    if (!this.seen.at) {
      const saved = readSeen(this.storage, this.live.user);
      this.keepSeen(saved.at ? saved : { ...saved, at: alerts[0]?.detected_at ?? '1970' });
    }
    if (alerts === this.live.alerts) return false;
    this.set({ alerts, fresh: freshIn(alerts, this.seen) });
    return true;
  }

  markSeen(ids: string[]) {
    const { alerts, user } = this.live;
    // why: another tab may have saved more since; neither undoes the other
    const seen = joinSeen(this.seen, readSeen(this.storage, user));
    const left = [...freshIn(alerts, seen)].filter((id) => !ids.includes(id));
    const fresh = new Set(left);
    this.keepSeen(seenBut(fresh, alerts, seen));
    this.set({ fresh });
  }

  loseRule(id: string) {
    this.gone.add(id);
    this.outdateRules();
    this.takeRules(this.live.rules);
    this.publish();
  }

  ruleMade(id: string, pending: Pending, rules: Rule[]) {
    this.outdateRules();
    this.watch = 0;
    this.takeRules(rules);
    this.set({ added: id, twins: madeBy(pending, rules).length });
    this.publish();
  }

  /** The rule an unanswered create made after all, if it is in the list by now. */
  settle(pending: Pending, rules: Rule[]): string | null {
    const id = madeBy(pending, rules)[0]?.rule_id ?? null;
    if (id) this.ruleMade(id, pending, rules);
    return id;
  }

  watchRules() {
    this.watch = WATCHED_POLLS;
    this.beat = 0;
  }

  private keepSeen(seen: Seen) {
    this.seen = seen;
    saveSeen(this.storage, this.live.user, seen);
  }
}
