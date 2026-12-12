import type { Page, Route } from '@playwright/test';

import type { Alert, BacktestAlert, Rule, RuleInput } from '../src/domain/types';

type Operation = 'rules' | 'alerts' | 'create' | 'delete' | 'backtest' | 'ready';

// `lost`: the engine does the work, but its answer never arrives.
type Failure = 'lost' | { status: number; error: string };

type Answer = { status?: number; body?: object };

export const ruleOf = (id: string, rest: Partial<Rule> = {}): Rule => ({
  rule_id: id,
  name: '',
  symbols: ['BTC/USD'],
  condition: { left: { price: {} }, op: 'gt', right: { value: 1 } },
  ...rest,
});

export function alertOf(id: string, ruleId: string, rest: Partial<Alert> = {}): Alert {
  const now = new Date().toISOString();
  return {
    alert_id: id,
    rule_id: ruleId,
    symbol: 'BTC/USD',
    triggered_at: now,
    detected_at: now,
    values: { price: 2 },
    ...rest,
  };
}

function operationOf(method: string, path: string): Operation {
  if (path === '/readyz') return 'ready';
  if (path.endsWith('/backtest')) return 'backtest';
  if (path.endsWith('/alerts')) return 'alerts';
  if (method === 'POST') return 'create';
  return method === 'DELETE' ? 'delete' : 'rules';
}

export class Engine {
  rules: Rule[] = [];
  alerts: Alert[] = [];
  backtested: BacktestAlert[] = [];
  delays: Partial<Record<Operation, number>> = {};
  failures: Partial<Record<Operation, Failure>> = {};
  readonly requests: { operation: Operation; url: string; body: unknown }[] = [];
  private made = 0;

  async attach(page: Page) {
    await page.route('https://fonts.*/**', (route) => route.abort());
    await page.route('**/readyz', (route) => this.handle(route));
    await page.route('**/users/**', (route) => this.handle(route));
  }

  stop() {
    this.failures = { rules: 'lost', alerts: 'lost', ready: 'lost' };
  }

  private async handle(route: Route) {
    const request = route.request();
    const url = new URL(request.url());
    const operation = operationOf(request.method(), url.pathname);
    const body: unknown = request.postDataJSON();
    this.requests.push({ operation, url: request.url(), body });
    const failure = this.failures[operation];
    const refused = failure !== undefined && failure !== 'lost';
    const answer = refused
      ? { status: failure.status, body: { error: failure.error } }
      : this.work(operation, url, body);
    const delay = this.delays[operation];
    if (delay) await new Promise((resolve) => setTimeout(resolve, delay));
    if (failure === 'lost') return route.abort();
    return route.fulfill({ status: answer.status ?? 200, json: answer.body });
  }

  private work(operation: Operation, url: URL, body: unknown): Answer {
    const since = url.searchParams.get('since') ?? '';
    const id = decodeURIComponent(url.pathname.split('/')[4] ?? '');
    const works: Record<Operation, () => Answer> = {
      ready: () => ({ body: { status: 'ok' } }),
      rules: () => ({ body: { rules: this.rules } }),
      alerts: () => ({ body: { alerts: this.alerts.filter((a) => a.detected_at >= since) } }),
      backtest: () => ({ body: { alerts: this.backtested } }),
      create: () => {
        this.made += 1;
        const rule = ruleOf(`made-${this.made}`, body as RuleInput);
        this.rules = [...this.rules, rule];
        return { status: 201, body: { rule_id: rule.rule_id } };
      },
      delete: () => {
        this.rules = this.rules.filter((rule) => rule.rule_id !== id);
        return { status: 204 };
      },
    };
    return works[operation]();
  }
}

export async function openDesk(page: Page, engine: Engine) {
  await engine.attach(page);
  await page.addInitScript(() => localStorage.setItem('td-alerts:user', '"anna"'));
  await page.goto('/');
  await page.getByRole('status').getByText('Live').waitFor();
}
