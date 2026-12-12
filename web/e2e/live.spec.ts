import { expect, test, type Page } from '@playwright/test';

const ENGINE = 'http://127.0.0.1:18837';

const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });
const rows = (page: Page) => page.getByRole('region', { name: 'Alerts' }).locator('.td-alert');
const rules = (page: Page) => page.getByRole('region', { name: 'Rules' }).locator('.td-rule');

async function tick(...prices: number[]) {
  const now = Date.now();
  const ticks = prices.map((price, i) => {
    return { symbol: 'EVAL:UI', price, timestamp: new Date(now + i).toISOString() };
  });
  const answer = await fetch(`${ENGINE}/eval/ticks`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ ticks }),
  });
  expect(answer.status).toBe(200);
}

async function fillRule(page: Page, symbol: string, indicator?: { interval: string }) {
  await page.getByRole('button', { name: 'New rule' }).first().click();
  const form = dialog(page, 'New rule');
  await form.getByRole('combobox', { name: 'Symbols' }).fill(symbol);
  await page.keyboard.press('Enter');
  if (indicator) {
    await form.getByLabel('What to watch').selectOption('Indicator');
    await form.getByLabel('Interval').selectOption(indicator.interval);
  }
  return form;
}

async function backtestDaily(page: Page) {
  const form = await fillRule(page, 'AAPL', { interval: '1 day' });
  await form.getByLabel('Number').fill('50');
  await form.getByRole('button', { name: 'Create rule' }).click();
  await rules(page).filter({ hasText: 'AAPL' }).click();
  const rule = dialog(page, /^Rule /);
  await rule.getByRole('radio', { name: '365 days' }).click();
  await rule.getByRole('button', { name: 'Backtest', exact: true }).click();
  await expect(rule.getByText(/^alerts? in 365 trading days$/)).toBeVisible({ timeout: 20_000 });
  await expect(rule.locator('tbody tr').first()).toContainText('AAPL');
  await page.keyboard.press('Escape');
}

async function loseEngine(page: Page) {
  await page.route(/\/(users|readyz)/, (route) => route.abort());
  await expect(page.getByRole('status')).toContainText('Not live since');
  await tick(1.07, 1.09);
  await expect(rows(page)).toHaveCount(1);
  await page.unrouteAll();
  await expect(rows(page).filter({ hasText: '1.09' })).toHaveCount(1);
  await expect(rows(page)).toHaveCount(2);
  await expect(page.getByRole('status')).not.toContainText('Not live');
}

test('the desk over the real engine', async ({ page }) => {
  const errors: string[] = [];
  page.on('pageerror', (error) => errors.push(error.message));

  await test.step('enter', async () => {
    await page.goto('/');
    await page.getByLabel('User id').fill('ui-check');
    await page.getByRole('button', { name: 'Open desk' }).click();
    await expect(page.getByRole('heading', { name: 'No rules yet' })).toBeVisible();
  });

  await test.step('a price rule fires without a reload', async () => {
    const form = await fillRule(page, 'EVAL:UI');
    await form.getByLabel('Number').fill('1.085');
    await form.getByRole('button', { name: 'Create rule' }).click();
    await expect(page.locator('.td-added')).toContainText('EVAL:UI');
    await tick(1.08, 1.0852);
    await expect(rows(page)).toHaveCount(1);
    await expect(rows(page)).toContainText('1.0852');
  });

  await test.step('a daily rule is backtested', () => backtestDaily(page));

  await test.step('a refusal of the engine is told at its field', async () => {
    const form = await fillRule(page, 'BTC/USD', { interval: '5 min' });
    await form.getByLabel('Number').fill('40');
    const period = form.getByLabel('Period');
    await period.fill('14.5');
    const refused = page.waitForResponse((r) => r.request().method() === 'POST');
    await form.getByRole('button', { name: 'Create rule' }).click();
    expect((await refused).status()).toBe(400);
    await expect(period).toBeFocused();
    await expect(period).toHaveAccessibleDescription(/^Period: /);
    await page.keyboard.press('Escape');
  });

  await test.step('the engine is lost and comes back with the missed alert', () =>
    loseEngine(page));

  await test.step('a deleted rule leaves its alerts', async () => {
    await rules(page).filter({ hasText: 'EVAL:UI' }).click();
    await dialog(page, /^Rule /)
      .getByRole('button', { name: 'Delete rule' })
      .click();
    const ask = page.getByRole('alertdialog', { name: 'Delete rule' });
    await ask.getByRole('button', { name: 'Delete rule' }).click();
    await expect(page.getByText('Rule deleted. Its alerts stay.')).toBeVisible();
    await expect(rules(page)).toHaveCount(1);
    await expect(rows(page)).toHaveCount(2);
  });

  expect(errors).toEqual([]);
});
