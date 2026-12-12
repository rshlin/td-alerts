import { messageOf, statusOf, type DeskApi } from '../api/client';
import type { RuleInput } from '../domain/types';
import { sameRule, type Pending } from './pending';
import type { DeskState } from './state';

/** `created`: the rule asked for is there. `earlier`: not it, but the different one sent before. */
export type Created =
  | { kind: 'created' | 'earlier'; id: string }
  | { kind: 'refused'; message: string }
  | { kind: 'failed'; message: string; pending: Pending | null }
  | { kind: 'missing' | 'unknown'; pending: Pending }
  | { kind: 'stale' };

const STALE: Created = { kind: 'stale' };

const settledAs = (pending: Pending, rule: RuleInput, id: string): Created => ({
  kind: sameRule(pending.rule, rule) ? 'created' : 'earlier',
  id,
});

export function createCreate(desk: DeskState, api: DeskApi) {
  async function afterFailure(error: unknown, pending: Pending, rule: RuleInput): Promise<Created> {
    const here = desk.guard();
    const status = statusOf(error);
    const message = messageOf(error);
    if (status === 400) return { kind: 'refused', message };
    if (status >= 500) desk.watchRules();
    if (status) return { kind: 'failed', message, pending: status < 500 ? null : pending };
    // why: no answer does not mean "not done", so the rules are read before anything is said
    const rules = await api.listRules(desk.live.user).catch(() => null);
    if (!here()) return STALE;
    const id = rules && desk.settle(pending, rules);
    if (id) return settledAs(pending, rule, id);
    desk.watchRules();
    return { kind: rules ? 'missing' : 'unknown', pending };
  }

  function afterFailedLook(error: unknown, pending: Pending): Created {
    desk.watchRules();
    // invariant: only an answer to the create itself may clear `pending`
    return statusOf(error)
      ? { kind: 'failed', message: messageOf(error), pending }
      : { kind: 'unknown', pending };
  }

  async function send(rule: RuleInput, before: Set<string>): Promise<Created> {
    const here = desk.guard();
    const { user } = desk.live;
    const pending = { before, rule };
    try {
      const { rule_id: id } = await api.createRule(user, rule);
      const made = { name: '', ...rule, rule_id: id };
      const rules = await api.listRules(user).catch(() => [...desk.live.rules, made]);
      if (!here()) return STALE;
      desk.ruleMade(id, pending, rules);
      return { kind: 'created', id };
    } catch (error) {
      return here() ? afterFailure(error, pending, rule) : STALE;
    }
  }

  async function create(rule: RuleInput, earlier: Pending | null): Promise<Created> {
    if (!earlier) return send(rule, new Set(desk.live.rules.map((r) => r.rule_id)));
    const here = desk.guard();
    try {
      const known = await api.listRules(desk.live.user);
      if (!here()) return STALE;
      const id = desk.settle(earlier, known);
      if (id) return settledAs(earlier, rule, id);
    } catch (error) {
      return here() ? afterFailedLook(error, earlier) : STALE;
    }
    return send(rule, earlier.before);
  }

  return create;
}
