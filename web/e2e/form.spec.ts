import { expect, test, type Page } from '@playwright/test';

import { Engine, openDesk } from './engine';

const form = (page: Page) => page.getByRole('dialog', { name: 'New rule' });
const button = (page: Page, name: string) => form(page).getByRole('button', { name });
const number = (page: Page) => form(page).getByLabel('Number');
const chips = (page: Page) => form(page).locator('.td-chip');
const created = () => engine.requests.filter(({ operation }) => operation === 'create');

let engine: Engine;
test.beforeEach(async ({ page }) => {
  engine = new Engine();
  await openDesk(page, engine);
  await page.getByRole('button', { name: 'New rule' }).click();
});

async function addSymbol(page: Page, symbol: string) {
  await form(page).getByRole('combobox', { name: 'Symbols' }).focus();
  await page.keyboard.type(symbol);
  await page.keyboard.press('Enter');
}

test('a rule typed from the keyboard is created, marked and focused', async ({ page }) => {
  await expect(form(page).getByRole('combobox', { name: 'Symbols' })).toBeFocused();
  await page.keyboard.type('EUR/USD');
  await page.keyboard.press('Enter');
  await number(page).fill('1.085');
  await button(page, 'Create rule').click();

  await expect(form(page)).toHaveCount(0);
  const condition = { left: { price: {} }, op: 'crosses_above', right: { value: 1.085 } };
  expect(created().map(({ body }) => body)).toEqual([{ symbols: ['EUR/USD'], condition }]);
  const added = page.locator('.td-added');
  await expect(added.getByText('New', { exact: true })).toBeVisible();
  await expect(added.locator('.td-rule')).toBeFocused();
});

test('a typed symbol stays what it is, and the one meant is offered', async ({ page }) => {
  await addSymbol(page, 'COIN');
  await expect(chips(page)).toHaveText(['COIN×']);
  await addSymbol(page, 'APPLE');
  await button(page, 'Use AAPL instead of APPLE').click();
  await expect(chips(page)).toHaveText(['COIN×', 'AAPL×']);

  await page.keyboard.type('ORCL');
  await button(page, '+ Add condition').hover();
  await page.mouse.down();
  await page.waitForTimeout(150);
  await page.mouse.up();
  await expect(form(page).locator('.td-cond')).toHaveCount(2);
  await expect(form(page).getByText('COIN, ORCL are not in our short list')).toBeVisible();
});

test('a rule of minutes and days cannot be created until it is one of them', async ({ page }) => {
  await addSymbol(page, 'AAPL');
  await form(page).getByLabel('What to watch').selectOption('Indicator');
  await number(page).fill('30');
  await button(page, '+ Add condition').click();
  await form(page).getByLabel('Interval').nth(1).selectOption('1 day');
  await number(page).nth(1).fill('40');
  await expect(button(page, 'Create rule')).toBeDisabled();

  await button(page, 'Use 1 day everywhere').click();
  await expect(form(page).getByLabel('Interval').first()).toHaveValue('1day');
  await expect(button(page, 'Create rule')).toBeEnabled();
});

test('what is wrong is told at its field', async ({ page }) => {
  await addSymbol(page, 'AAPL');
  await button(page, 'Create rule').click();
  await expect(number(page)).toBeFocused();
  await expect(number(page)).toHaveAccessibleDescription('Enter a number');
  expect(created()).toEqual([]);

  await form(page).getByLabel('What to watch').selectOption('Indicator');
  await number(page).fill('30');
  const error = 'condition.left.indicator.time_period: must be at most 500';
  engine.failures.create = { status: 400, error };
  await button(page, 'Create rule').click();
  const period = form(page).getByLabel('Period');
  await expect(period).toBeFocused();
  await expect(period).toHaveAccessibleDescription('Period: must be at most 500');
  await period.fill('21');
  await expect(period).toHaveAccessibleDescription('');
});

test('a closed form comes back as it was left', async ({ page }) => {
  await addSymbol(page, 'AAPL');
  await number(page).fill('150');
  await page.keyboard.press('Escape');
  await expect(form(page)).toHaveCount(0);

  await page.getByRole('button', { name: 'New rule' }).click();
  await expect(chips(page)).toHaveText(['AAPL×']);
  await expect(number(page)).toHaveValue('150');
  await button(page, 'Start over').click();
  await expect(chips(page)).toHaveCount(0);
  await expect(number(page)).toHaveValue('');
});

test('a create whose answer was lost, tried again, makes one rule', async ({ page }) => {
  await addSymbol(page, 'AAPL');
  await number(page).fill('150');
  engine.failures = { create: 'lost', rules: 'lost', alerts: 'lost' };
  await button(page, 'Create rule').click();
  await expect(form(page).getByText(/not known yet whether the rule was created/)).toBeVisible();

  engine.failures = { alerts: 'lost' };
  await button(page, 'Create rule').click();
  await expect(form(page)).toHaveCount(0);
  expect(engine.rules).toHaveLength(1);
  expect(created()).toHaveLength(1);
});

test('an example closed while it is sent is shown again and makes one rule', async ({ page }) => {
  const example = page.getByRole('button', { name: 'AAPL oversold on the daily chart' });
  engine.delays.create = 2000;
  await page.keyboard.press('Escape');
  await example.click();
  await button(page, 'Create rule').click();
  await page.keyboard.press('Escape');
  await page.getByRole('button', { name: 'New rule' }).click();
  await expect(button(page, 'Creating…')).toBeDisabled();
  await expect(form(page)).toBeFocused();

  await page.keyboard.press('Escape');
  await example.click();
  await expect(button(page, 'Creating…')).toBeDisabled();
  await expect(form(page)).toHaveCount(0);
  await expect(page.locator('.td-added .td-rule')).toBeFocused();
  expect(created()).toHaveLength(1);
});
