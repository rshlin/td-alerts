import { afterEach, beforeEach, expect, test, vi } from 'vitest';

import { ApiError } from '../api/client';
import { alertAt, fakeEngine, noAnswer, ruleInput } from '../testing/fake-engine';
import { memoryStorage, type KeyValueStore } from './storage';
import { createDeskStore } from './store';

const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms);

beforeEach(() => void vi.useFakeTimers({ now: new Date('2026-12-12T12:00:00Z') }));
afterEach(() => void vi.useRealTimers());

function openDesk(engine: ReturnType<typeof fakeEngine>, storage: KeyValueStore = memoryStorage()) {
  storage.set('user', 'anna');
  const store = createDeskStore({ api: engine.api, storage });
  return {
    store,
    stop: store.start(),
    ids: () => store.getSnapshot().alerts.map((a) => a.alert_id),
  };
}

test('a remount leaves one poll loop', async () => {
  const engine = fakeEngine();
  const { store, stop } = openDesk(engine);
  stop();
  store.start();
  await wait(0);
  expect(engine.count('listAlerts')).toBe(1);

  await wait(3000);
  expect(engine.count('listAlerts')).toBe(3);
});

test('an answer for the user before does not land on this desk', async () => {
  const engine = fakeEngine();
  engine.add('anna', ruleInput(1));
  engine.trouble.listRules = { delay: 500 };
  const { store } = openDesk(engine);
  store.enter('boris');
  await wait(1000);

  expect(store.getSnapshot()).toMatchObject({ user: 'boris', loaded: true, rules: [], names: {} });
});

test('an alert asked for again is not doubled, and one saved late is not missed', async () => {
  const engine = fakeEngine();
  const { rule_id: id } = engine.add('anna', ruleInput(1));
  engine.alerts.anna = [alertAt('a2', id, '2026-12-12T11:59:58Z')];
  const { ids } = openDesk(engine);
  await wait(0);
  engine.alerts.anna.push(alertAt('a1', id, '2026-12-12T11:59:50Z'));
  await wait(1500);

  expect(ids()).toEqual(['a2', 'a1']);
});

test('an alert of an unknown rule reads the rules first', async () => {
  const engine = fakeEngine();
  const { store } = openDesk(engine);
  await wait(0);
  const { rule_id: id } = engine.add('anna', ruleInput(1));
  engine.alerts.anna = [alertAt('a1', id, '2026-12-12T12:00:01Z')];
  await wait(1500);

  expect(store.getSnapshot().alerts).toHaveLength(1);
  expect(store.getSnapshot().rules.map((rule) => rule.rule_id)).toEqual([id]);
});

test('a deleted rule does not come back with a late answer', async () => {
  const engine = fakeEngine();
  const { rule_id: id } = engine.add('anna', ruleInput(1));
  const { store } = openDesk(engine);
  await wait(0);
  engine.trouble.listRules = { delay: 500 };
  await wait(15_000);
  const asked = engine.count('listRules');
  expect(await store.remove(id)).toBe('deleted');
  await wait(600);

  expect(asked).toBe(2);
  expect(store.getSnapshot().rules).toEqual([]);
});

test('a first visit marks nothing new, and a seen alert stays seen after a reload', async () => {
  const engine = fakeEngine();
  const storage = memoryStorage();
  const { rule_id: id } = engine.add('anna', ruleInput(1));
  engine.alerts.anna = [alertAt('a1', id, '2026-12-12T11:00:00Z')];
  const first = openDesk(engine, storage);
  await wait(0);
  expect(first.store.getSnapshot().fresh.size).toBe(0);

  engine.alerts.anna.push(
    alertAt('a2', id, '2026-12-12T12:00:01Z'),
    alertAt('a3', id, '2026-12-12T12:00:02Z'),
  );
  await wait(1500);
  first.store.markSeen(['a3']);
  expect([...first.store.getSnapshot().fresh]).toEqual(['a2']);
  first.stop();

  const second = openDesk(engine, storage);
  await wait(0);
  expect([...second.store.getSnapshot().fresh]).toEqual(['a2']);
});

test('a create without an answer, sent again, makes one rule', async () => {
  const engine = fakeEngine();
  const { store, stop } = openDesk(engine);
  await wait(0);
  stop();
  engine.trouble.createRule = { lost: true };
  engine.trouble.listRules = { fail: noAnswer() };
  const first = await store.create(ruleInput(1), null);
  if (first.kind !== 'unknown') throw new Error(first.kind);

  engine.trouble.listRules = {};
  expect(await store.create(ruleInput(1), first.pending)).toEqual({ kind: 'created', id: 'r1' });
  expect(engine.rules.anna).toHaveLength(1);
});

test('a failed look at the rules before a retry keeps the create that got no answer', async () => {
  const engine = fakeEngine();
  const { store, stop } = openDesk(engine);
  await wait(0);
  stop();
  engine.trouble.createRule = { lost: true };
  engine.trouble.listRules = { fail: noAnswer() };
  const first = await store.create(ruleInput(1), null);
  if (first.kind !== 'unknown') throw new Error(first.kind);

  engine.trouble.listRules = { fail: new ApiError(400, 'no') };
  const { pending } = first;
  expect(await store.create(ruleInput(1), pending)).toMatchObject({ kind: 'failed', pending });
  expect(engine.count('createRule')).toBe(1);
});

test.each([
  ['deleted', { lost: true }, {}],
  ['kept', { fail: noAnswer() }, {}],
  ['unknown', { fail: noAnswer() }, { fail: noAnswer() }],
])('a delete without an answer: %s', async (outcome, deleteRule, listRules) => {
  const engine = fakeEngine();
  const { rule_id: id } = engine.add('anna', ruleInput(1));
  const { store } = openDesk(engine);
  await wait(0);
  Object.assign(engine.trouble, { deleteRule, listRules });

  expect(await store.remove(id)).toBe(outcome);
});

test('what polling brings waits for the release, at most 1.5 s', async () => {
  const engine = fakeEngine();
  const { rule_id: id } = engine.add('anna', ruleInput(1));
  const { store, ids } = openDesk(engine);
  await wait(1400);
  engine.alerts.anna = [alertAt('a1', id, '2026-12-12T12:00:01Z')];
  store.press.down();
  await wait(200);
  expect(ids()).toEqual([]);
  store.press.up();
  await wait(0);
  expect(ids()).toEqual(['a1']);

  engine.alerts.anna.push(alertAt('a2', id, '2026-12-12T12:00:02Z'));
  await wait(1300);
  store.press.down();
  await wait(1400);
  expect(ids()).toEqual(['a1']);
  await wait(200);
  expect(ids()).toEqual(['a2', 'a1']);
});
