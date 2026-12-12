import createClient from 'openapi-fetch';

import type { Alert, BacktestAlert, Rule, RuleInput } from '../domain/types';
import type { paths } from './schema';

/** Status 0 means that no answer came: what was asked for may still have been done. */
export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

export const statusOf = (error: unknown) => (error instanceof ApiError ? error.status : 0);
export const messageOf = (error: unknown) => (error instanceof Error ? error.message : 'no answer');

export interface DeskApi {
  listRules(user: string): Promise<Rule[]>;
  createRule(user: string, input: RuleInput): Promise<{ rule_id: string }>;
  deleteRule(user: string, id: string): Promise<void>;
  backtest(user: string, id: string, days: number): Promise<BacktestAlert[]>;
  listAlerts(user: string, since: string): Promise<Alert[]>;
  /** Empty when prices arrive, otherwise what is wrong. */
  ready(): Promise<string>;
}

interface Answer<T> {
  data?: T;
  error?: unknown;
  response: Response;
}

const reasonIn = (error: unknown) =>
  typeof error === 'object' && error && 'error' in error ? String(error.error) : '';

async function answerOf<T>(request: Promise<Answer<T>>): Promise<Answer<T>> {
  const answer = await request.catch(() => {
    throw new ApiError(0, 'no answer');
  });
  const { ok, status } = answer.response;
  if (ok) return answer;
  const reason = reasonIn(answer.error);
  // why: a proxy's 502 or 504 is not the engine's answer
  throw new ApiError(status >= 500 && !reason ? 0 : status, reason || `HTTP ${status}`);
}

async function dataOf<T>(request: Promise<Answer<T>>): Promise<T> {
  const { data } = await answerOf(request);
  if (!data) throw new ApiError(0, 'no answer');
  return data;
}

const within = (ms: number) => ({ signal: AbortSignal.timeout(ms) });
const soon = () => within(10_000);

export function httpApi(baseUrl = window.location.origin): DeskApi {
  const engine = createClient<paths>({ baseUrl, fetch: (request) => globalThis.fetch(request) });
  const RULES = '/users/{user_id}/rules';
  return {
    listRules: async (user_id) =>
      (await dataOf(engine.GET(RULES, { params: { path: { user_id } }, ...soon() }))).rules,
    createRule: (user_id, body) =>
      dataOf(engine.POST(RULES, { params: { path: { user_id } }, body, ...soon() })),
    deleteRule: async (user_id, rule_id) => {
      const params = { path: { user_id, rule_id } };
      await answerOf(engine.DELETE(`${RULES}/{rule_id}`, { params, ...soon() }));
    },
    backtest: async (user_id, rule_id, days) => {
      const params = { path: { user_id, rule_id }, query: { days } };
      const request = engine.GET(`${RULES}/{rule_id}/backtest`, { params, ...within(60_000) });
      return (await dataOf(request)).alerts;
    },
    listAlerts: async (user_id, since) => {
      const params = { path: { user_id }, query: since ? { since } : {} };
      return (await dataOf(engine.GET('/users/{user_id}/alerts', { params, ...soon() }))).alerts;
    },
    ready: async () => {
      try {
        await dataOf(engine.GET('/readyz', soon()));
        return '';
      } catch (error) {
        if (error instanceof ApiError && error.status === 503) return error.message;
        throw error;
      }
    },
  };
}
