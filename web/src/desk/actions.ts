import { messageOf, statusOf, type DeskApi } from '../api/client';
import type { BacktestAlert } from '../domain/types';
import type { DeskState } from './state';

export type Removed = 'deleted' | 'kept' | 'unknown' | 'stale';
export type Backtested = { alerts: BacktestAlert[] } | { failed: string } | { gone: true };

function backtestFailure(error: unknown) {
  const status = statusOf(error);
  if (status === 503) return 'Market data is unavailable right now, so there is no result.';
  return status ? messageOf(error) : 'The engine did not answer, so there is no result.';
}

export function createActions(desk: DeskState, api: DeskApi) {
  async function remove(id: string): Promise<Removed> {
    const here = desk.guard();
    const { user } = desk.live;
    const error: unknown = await api.deleteRule(user, id).then(
      () => null,
      (reason: unknown) => reason,
    );
    if (error && statusOf(error) !== 404) {
      const rules = await api.listRules(user).catch(() => null);
      if (!rules || rules.some((rule) => rule.rule_id === id)) {
        if (!here()) return 'stale';
        leftUnsure(rules ? null : id);
        return rules ? 'kept' : 'unknown';
      }
    }
    if (!here()) return 'stale';
    desk.loseRule(id);
    return 'deleted';
  }

  function leftUnsure(unsure: string | null) {
    desk.outdateRules();
    desk.set({ unsure });
    desk.publish();
  }

  async function backtest(id: string, days: number): Promise<Backtested> {
    const here = desk.guard();
    try {
      return { alerts: await api.backtest(desk.live.user, id, days) };
    } catch (error) {
      if (statusOf(error) !== 404) return { failed: backtestFailure(error) };
      if (here()) desk.loseRule(id);
      return { gone: true };
    }
  }

  return { remove, backtest };
}
