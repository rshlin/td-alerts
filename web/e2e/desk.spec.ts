import { expect, test, type Page } from '@playwright/test';

import { alertOf, Engine, openDesk, ruleOf } from './engine';

const alerts = (page: Page) => page.getByRole('region', { name: 'Alerts' });
const rules = (page: Page) => page.getByRole('region', { name: 'Rules' });
const rows = (page: Page) => alerts(page).locator('.td-alert');
const drawer = (page: Page) => page.getByRole('dialog');

let engine: Engine;
test.beforeEach(() => {
  engine = new Engine();
});

test('a user enters the desk and is remembered', async ({ page }) => {
  await engine.attach(page);
  await page.goto('/');
  const id = page.getByLabel('User id');
  await expect(id).toBeFocused();
  await id.fill('..');
  await id.press('Enter');
  await expect(page.getByText('This id cannot be used, choose another')).toBeVisible();

  await id.fill('trader-7');
  await page.getByRole('button', { name: 'Open desk' }).click();
  await expect(page.getByRole('heading', { name: 'No rules yet' })).toBeVisible();
  await expect(
    page.getByRole('button', { name: 'AAPL oversold on the daily chart' }),
  ).toBeVisible();

  await page.reload();
  await expect(page.getByText('You are looking at “trader-7”.')).toBeVisible();
});

test('an arriving alert is new until it was on show for 5 s', async ({ page }) => {
  engine.rules = [ruleOf('r1', { name: 'Breakout' })];
  engine.alerts = [alertOf('a1', 'r1')];
  await openDesk(page, engine);
  await expect(rows(page)).toHaveCount(1);
  await expect(page).toHaveTitle('Alerts');
  const first = rows(page).filter({ hasText: 'BTC/USD' });
  await first.focus();
  await first.hover();
  await page.mouse.down();
  engine.alerts.push(alertOf('a2', 'r1', { symbol: 'ETH/USD' }));
  await page.waitForResponse(async (response) => (await response.text()).includes('"a2"'));
  await expect(rows(page)).toHaveCount(1);
  await page.mouse.up();
  await expect(drawer(page)).toBeVisible();
  await page.keyboard.press('Escape');

  await expect(rows(page)).toHaveCount(2);
  await expect(first).toBeFocused();
  const arrived = rows(page).filter({ hasText: 'ETH/USD' });
  await expect(arrived).toHaveAttribute('data-new');
  await expect(page).toHaveTitle('(1) Alerts');
  await page.waitForTimeout(3000);
  await expect(arrived).toHaveAttribute('data-new');
  await expect(arrived).not.toHaveAttribute('data-new', { timeout: 4000 });
  await expect(page).toHaveTitle('Alerts');
});

test('the engine is lost and comes back with the missed alert', async ({ page }) => {
  engine.rules = [ruleOf('r1')];
  await openDesk(page, engine);
  engine.stop();
  await expect(page.getByText(/^No answer from the engine since/)).toBeVisible();
  await expect(page.getByRole('status')).toContainText('Not live since');

  engine.alerts.push(alertOf('a1', 'r1'));
  engine.failures = { ready: { status: 503, error: 'feed is stale' } };
  await expect(rows(page)).toHaveAttribute('data-new');
  await expect(page.getByRole('status')).toHaveText('No live prices');
  await expect(page.getByText(/^Prices are not arriving now/)).toBeVisible();
});

test('a burst is one row, and a search filters both panels', async ({ page }) => {
  engine.rules = [
    ruleOf('r1', { name: 'Breakout' }),
    ruleOf('r2', { name: 'Oversold', symbols: ['AAPL'] }),
  ];
  engine.alerts = ['a1', 'a2', 'a3'].map((id) => alertOf(id, 'r1'));
  await openDesk(page, engine);
  const burst = rows(page).filter({ hasText: 'Fired 3 times' });
  await expect(rows(page)).toHaveCount(1);
  await burst.click();
  await expect(rows(page)).toHaveCount(4);
  await burst.click();
  await expect(rows(page)).toHaveCount(1);

  await page.getByLabel('Search by symbol or rule name').fill('btc');
  await expect(rules(page).getByRole('button')).toHaveCount(1);
  engine.alerts.push(alertOf('a4', 'r2', { symbol: 'AAPL' }));
  await expect(alerts(page).getByText('1 new alert outside this search.')).toBeVisible();
  await expect(rows(page)).toHaveCount(1);
  await page.getByRole('button', { name: 'Clear search' }).click();
  await expect(rows(page)).toHaveCount(2);
  await expect(rules(page).getByRole('button')).toHaveCount(2);
});

test('focus follows an alert into its group', async ({ page }) => {
  const started = Date.now() - 5000;
  const arrive = (symbol: string, ...seconds: number[]) =>
    engine.alerts.push(
      ...seconds.map((second) => {
        const at = new Date(started + second * 1000).toISOString();
        return alertOf(`${symbol}-${second}`, 'r1', { symbol, detected_at: at });
      }),
    );
  engine.rules = [ruleOf('r1')];
  arrive('AAPL', 1, 2);
  arrive('MSFT', 1, 2);
  await openDesk(page, engine);
  const apple = rows(page).filter({ hasText: 'AAPL' });
  const microsoft = rows(page).filter({ hasText: 'MSFT' });
  await apple.first().focus();
  arrive('AAPL', 3, 4);
  await expect(apple).toHaveCount(1);
  await expect(apple).toBeFocused();

  await microsoft.first().click();
  arrive('MSFT', 3, 4);
  await expect(microsoft).toHaveCount(1);
  await page.keyboard.press('Escape');
  await expect(microsoft).toBeFocused();
});

test('an alert shows its values, and names and links from outside stay text', async ({ page }) => {
  const name = '<img src=x onerror="document.title=1">';
  engine.rules = [ruleOf('r1', { name })];
  const news = { title: 'Big release', url: 'javascript:alert(1)' };
  engine.alerts = [
    alertOf('a1', 'r1'),
    alertOf('a2', 'gone', { symbol: 'AAPL' }),
    alertOf('a3', 'r1', { symbol: 'MSFT', values: news }),
    alertOf('a4', 'r1', { symbol: 'NVDA', values: { ...news, url: 'https://example.com/a' } }),
  ];
  await openDesk(page, engine);
  const opened = rows(page).filter({ hasText: 'BTC/USD' });
  await opened.click();
  await expect(drawer(page).getByRole('heading', { name })).toBeVisible();
  await expect(drawer(page).locator('dl').first()).toHaveText('Price2');
  await expect(page.locator('.td img')).toHaveCount(0);
  await page.keyboard.press('Escape');
  await expect(drawer(page)).toHaveCount(0);
  await expect(opened).toBeFocused();

  await rows(page).filter({ hasText: 'AAPL' }).click();
  await expect(drawer(page)).toContainText('The rule was deleted, so its condition is no longer');
  await expect(drawer(page).getByRole('button', { name: 'Open rule' })).toHaveCount(0);
  await page.keyboard.press('Escape');

  await rows(page).filter({ hasText: 'MSFT' }).click();
  await expect(drawer(page).getByText('Big release')).toBeVisible();
  await expect(drawer(page).getByRole('link')).toHaveCount(0);
  await page.keyboard.press('Escape');

  await rows(page).filter({ hasText: 'NVDA' }).click();
  await expect(drawer(page).getByRole('link')).toHaveAttribute('href', 'https://example.com/a');
});

test('an alert is noticed while the list is scrolled, and the rows keep their place', async ({
  page,
}) => {
  engine.rules = Array.from({ length: 30 }, (_, i) => ruleOf(`r${i}`, { name: `Rule ${i}` }));
  engine.alerts = Array.from({ length: 12 }, (_, i) =>
    alertOf(`a${i}`, `r${i}`, { symbol: `S${i}` }),
  );
  await openDesk(page, engine);
  const read = rows(page).filter({ hasText: 'Rule 3' });
  await page.mouse.move(700, 600);
  await page.mouse.wheel(0, 500);
  await expect.poll(() => page.locator('.td-scroll').evaluate((n) => n.scrollTop)).toBe(500);
  const before = await read.boundingBox();

  engine.alerts.push(alertOf('late', 'r20', { symbol: 'ETH/USD' }));
  const notice = page.getByRole('banner').getByRole('button', { name: '1 new' });
  await expect(notice).toBeInViewport();
  expect(await read.boundingBox()).toEqual(before);
  await notice.click();
  await expect(rows(page).filter({ hasText: 'ETH/USD' })).toBeInViewport();
  await expect(notice).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`names of 140 characters widen nothing at ${width}`, async ({ page }) => {
    const long = 'x'.repeat(140);
    await page.setViewportSize({ width, height: 900 });
    engine.rules = [ruleOf('r1', { name: long, symbols: [`EVAL:${long}`] })];
    engine.alerts = [alertOf('a1', 'r1', { symbol: `EVAL:${long}` })];
    await openDesk(page, engine);
    await rows(page).click();
    await expect(drawer(page)).toBeVisible();

    const widened = await page
      .locator('.td-scroll, .td-drawer')
      .evaluateAll((nodes) => nodes.map((n) => n.scrollWidth - n.clientWidth));
    expect(widened).toEqual([0, 0]);
  });
