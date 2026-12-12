import { ApiError, type DeskApi } from '../api/client';
import type { Alert, Rule, RuleInput } from '../domain/types';

// `lost`: the engine does the work, its answer never arrives.
interface Trouble {
  delay?: number;
  fail?: ApiError;
  lost?: boolean;
}

export const noAnswer = () => new ApiError(0, 'no answer');

export const ruleInput = (value: number): RuleInput => ({
  symbols: ['EUR/USD'],
  condition: { left: { price: {} }, op: 'gt', right: { value } },
});

export const alertAt = (id: string, ruleId: string, at: string): Alert => ({
  alert_id: id,
  rule_id: ruleId,
  symbol: 'EUR/USD',
  triggered_at: at,
  detected_at: at,
  values: { price: 1.1 },
});

export function fakeEngine() {
  const rules: Record<string, Rule[]> = {};
  const alerts: Record<string, Alert[]> = {};
  const trouble: Partial<Record<keyof DeskApi, Trouble>> = {};
  const calls: (keyof DeskApi)[] = [];
  let made = 0;

  async function answer<T>(method: keyof DeskApi, work: () => T): Promise<T> {
    calls.push(method);
    const { delay, fail, lost } = trouble[method] ?? {};
    const result = fail ? null : work();
    if (delay) await new Promise((resolve) => setTimeout(resolve, delay));
    if (fail || lost) throw fail ?? noAnswer();
    return result as T;
  }

  function add(user: string, input: RuleInput) {
    made += 1;
    const rule = { name: '', ...input, rule_id: `r${made}` };
    rules[user] = [...(rules[user] ?? []), rule];
    return rule;
  }

  const api: DeskApi = {
    listRules: (user) => answer('listRules', () => rules[user] ?? []),
    createRule: (user, input) =>
      answer('createRule', () => ({ rule_id: add(user, input).rule_id })),
    deleteRule: (user, id) =>
      answer('deleteRule', () => {
        rules[user] = (rules[user] ?? []).filter((rule) => rule.rule_id !== id);
      }),
    backtest: () => answer('backtest', () => []),
    listAlerts: (user, since) =>
      answer('listAlerts', () => (alerts[user] ?? []).filter((a) => a.detected_at >= since)),
    ready: () => answer('ready', () => ''),
  };
  const count = (method: keyof DeskApi) => calls.filter((call) => call === method).length;
  return { api, rules, alerts, trouble, add, count };
}
