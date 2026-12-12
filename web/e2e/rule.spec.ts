import { expect, test, type Page } from '@playwright/test';

import type { Condition } from '../src/domain/types';
import { alertOf, Engine, openDesk, ruleOf } from './engine';

const rulePage = (page: Page) => page.getByRole('dialog', { name: 'Rule Breakout' });
const button = (page: Page, name: string) =>
  rulePage(page).getByRole('button', { name, exact: true });
const days = (page: Page, count: number) => page.getByRole('radio', { name: `${count} days` });
const results = (page: Page) => rulePage(page).locator('tbody tr');
const ask = (page: Page) => page.getByRole('alertdialog', { name: 'Delete rule' });
const newRule = (page: Page) => page.getByRole('button', { name: 'New rule' });
const windows = () =>
  engine.requests
    .filter(({ operation }) => operation === 'backtest')
    .map(({ url }) => new URL(url).searchParams.get('days'));

const firings = (count: number) =>
  Array.from({ length: count }, (_, i) => ({
    symbol: 'BTC/USD',
    triggered_at: `2026-11-${String(i + 1).padStart(2, '0')}T00:00:00Z`,
    values: { price: 100 + i },
  }));

let engine: Engine;
test.beforeEach(() => {
  engine = new Engine();
  engine.rules = [ruleOf('r1', { name: 'Breakout' })];
});

async function openRule(page: Page) {
  await openDesk(page, engine);
  await page.locator('.td-rule').click();
  await expect(rulePage(page)).toBeVisible();
}

test('a backtest lists its firings, newest first', async ({ page }) => {
  engine.backtested = firings(12);
  await openRule(page);
  await days(page, 90).click();
  expect(windows()).toEqual([]);
  await button(page, 'Backtest').click();
  await expect(rulePage(page).getByText('alerts in 90 trading days')).toBeVisible();
  expect(windows()).toEqual(['90']);
  await expect(results(page)).toHaveCount(8);
  await expect(results(page).first()).toContainText('12 Nov 2026');
  await button(page, 'Show all 12').click();
  await expect(results(page)).toHaveCount(12);
  await expect(results(page).nth(8)).toBeFocused();
});

test('a backtest without firings says why there may be none', async ({ page }) => {
  await openRule(page);
  await button(page, 'Backtest').click();
  await expect(rulePage(page).getByText('Would not have fired in 30 trading days')).toBeVisible();
});

test('a backtest without market data can be tried again', async ({ page }) => {
  engine.failures.backtest = { status: 503, error: 'no data' };
  await openRule(page);
  await button(page, 'Backtest').click();
  await expect(rulePage(page).getByText(/^Market data is unavailable right now/)).toBeVisible();
  engine.failures = {};
  engine.backtested = firings(1);
  await button(page, 'Try again').click();
  await expect(results(page)).toHaveCount(1);
});

test('a rule that cannot be tested offers no backtest', async ({ page }) => {
  const condition: Condition = {
    left: { indicator: { name: 'rsi', interval: '5min' } },
    op: 'lt',
    right: { value: 30 },
  };
  engine.rules = [ruleOf('r1', { name: 'Breakout', condition })];
  await openRule(page);
  await expect(rulePage(page).getByText(/^This rule uses an intraday indicator/)).toBeVisible();
  await expect(button(page, 'Backtest')).toHaveCount(0);
});

test('another window runs again, and the late answer of the old one is dropped', async ({
  page,
}) => {
  engine.backtested = firings(3);
  engine.delays.backtest = 1000;
  await openRule(page);
  await button(page, 'Backtest').click();
  await expect.poll(windows).toEqual(['30']);
  const late = page.waitForResponse(/days=30/);
  engine.backtested = firings(1);
  engine.delays = {};
  await days(page, 365).click();
  await expect(results(page)).toHaveCount(1);
  await (await late).finished();
  await page.waitForTimeout(200);
  await expect(results(page)).toHaveCount(1);
  await expect(rulePage(page).getByText('alert in 365 trading days')).toBeVisible();
});

test('back from an alert the rule is as it was left', async ({ page }) => {
  engine.backtested = firings(12);
  engine.alerts = Array.from({ length: 8 }, (_, i) => alertOf(`a${i}`, 'r1'));
  await openRule(page);
  await button(page, 'Backtest').click();
  await button(page, 'Show all 12').click();
  const row = rulePage(page).locator('.td-alert').last();
  await row.click();
  const scrolled = () => page.locator('.td-drawer[data-wide]').evaluate((n) => n.scrollTop);
  const before = await scrolled();
  expect(before).toBeGreaterThan(0);
  await expect(rulePage(page)).toBeHidden();
  await page.getByRole('button', { name: 'Back to the rule' }).click();
  await expect(results(page)).toHaveCount(12);
  await expect(row).toBeFocused();
  expect(await scrolled()).toBe(before);

  engine.alerts.push(alertOf('late', 'r1'));
  await expect(button(page, 'Show 1 earlier')).toBeVisible();
  await expect(row).toBeFocused();

  await page.setViewportSize({ width: 1440, height: 400 });
  engine.delays.backtest = 1000;
  await days(page, 365).click();
  await row.click();
  const last = page.locator('.td-drawer[data-wide] .td-alert').last();
  const place = () => last.evaluate((n) => n.getBoundingClientRect().top);
  const left = await place();
  await expect(page.locator('.td-drawer tbody tr')).toHaveCount(8);
  expect(Math.abs((await place()) - left)).toBeLessThan(1);
});

test('a deleted rule leaves its alerts', async ({ page }) => {
  engine.alerts = [alertOf('a1', 'r1')];
  await openRule(page);
  await button(page, 'Delete rule').click();
  await expect(ask(page).getByRole('button', { name: 'Keep it' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(ask(page)).toHaveCount(0);
  await expect(button(page, 'Delete rule')).toBeFocused();

  engine.delays.delete = 500;
  await button(page, 'Delete rule').click();
  await ask(page).getByRole('button', { name: 'Delete rule' }).click();
  await expect(ask(page).getByRole('button', { name: 'Deleting…' })).toBeDisabled();
  await page.keyboard.press('Escape');
  await expect(ask(page)).toBeVisible();

  await expect(page.getByText('Rule deleted. Its alerts stay.')).toBeVisible();
  await expect(page.getByRole('dialog')).toHaveCount(0);
  await expect(page.locator('.td-rule')).toHaveCount(0);
  await expect(page.locator('.td-alert')).toContainText('Breakout (deleted)');
  await expect(newRule(page).first()).toBeFocused();
});

for (const { done, failure, says } of [
  { done: 'made', failure: 'lost', says: 'This rule was deleted' },
  {
    done: 'not made',
    failure: { status: 502, error: '' },
    says: 'The rule was not deleted and is still watching.',
  },
] as const)
  test(`a delete without an answer, ${done}, is settled by the next poll`, async ({ page }) => {
    await openRule(page);
    engine.failures = { delete: failure, rules: 'lost', alerts: 'lost' };
    await button(page, 'Delete rule').click();
    await ask(page).getByRole('button', { name: 'Delete rule' }).click();
    await expect(ask(page).getByText(/not known yet whether the rule was deleted/)).toBeVisible();
    await expect(ask(page).getByRole('button', { name: 'Try again' })).toBeFocused();

    engine.failures = {};
    await expect(page.getByText(says, { exact: true })).toBeVisible();
    await expect(ask(page)).toHaveCount(done === 'made' ? 0 : 1);
  });

test('a rule deleted elsewhere while its page is open', async ({ page }) => {
  await openRule(page);
  engine.rules = [];
  // why: an alert of an unknown rule makes the desk read the rules at once.
  engine.alerts = [alertOf('a1', 'other')];
  await expect(page.getByRole('heading', { name: 'This rule was deleted' })).toBeVisible();
  await page.getByRole('dialog').getByText('Close', { exact: true }).click();
  await expect(page.getByRole('dialog')).toHaveCount(0);
  await expect(newRule(page).first()).toBeFocused();
});
