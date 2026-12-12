import type { DeskApi } from '../api/client';
import type { RuleInput } from '../domain/types';
import { createActions, type Backtested, type Removed } from './actions';
import { createCreate, type Created } from './create';
import type { Pending } from './pending';
import { Poll } from './poll';
import { createPress, type Press } from './press';
import { DeskState, type DeskSnapshot } from './state';
import type { Storage2 } from './storage';
import { workerTicker, type Ticker } from './ticker';

export type { Backtested, Created, DeskSnapshot, Pending, Removed };

export interface DeskStore {
  subscribe(fn: () => void): () => void;
  getSnapshot(): DeskSnapshot;
  start(): () => void;
  tick(): Promise<void>;
  enter(user: string): void;
  leave(): void;
  /** `later`: not asked for by the trader, so a press holds the change. */
  markSeen(ids: string[], later?: boolean): void;
  dismissTwins(): void;
  create(rule: RuleInput, pending: Pending | null): Promise<Created>;
  findPending(pending: Pending): string | null;
  remove(id: string): Promise<Removed>;
  backtest(id: string, days: number): Promise<Backtested>;
  press: Press;
}

export interface DeskOptions {
  api: DeskApi;
  storage: Storage2;
  pollMs?: number;
  overlapMs?: number;
  ticker?: Ticker;
}

export function createDeskStore({
  api,
  storage,
  pollMs = 1500,
  overlapMs = 10_000,
  ticker = workerTicker,
}: DeskOptions): DeskStore {
  const desk = new DeskState(storage);
  const press = createPress();
  const show = () => press.after(desk.publish);
  const poll = new Poll({ desk, api, overlapMs, show });
  const tick = () => poll.tick();
  let stopTicker: (() => void) | null = null;

  function stop() {
    stopTicker?.();
    stopTicker = null;
  }

  return {
    ...createActions(desk, api),
    create: createCreate(desk, api),
    subscribe: desk.subscribe,
    getSnapshot: desk.getSnapshot,
    start() {
      stop();
      stopTicker = ticker(pollMs, () => void tick());
      void tick();
      return stop;
    },
    tick,
    enter(user) {
      desk.open(user);
      if (stopTicker) void tick();
    },
    leave: () => desk.open(''),
    markSeen(ids, later) {
      desk.markSeen(ids);
      if (later) show();
      else desk.publish();
    },
    dismissTwins() {
      desk.set({ twins: 0 });
      desk.publish();
    },
    findPending: (pending) => desk.settle(pending, desk.live.rules),
    press,
  };
}
