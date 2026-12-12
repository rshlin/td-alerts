import { classOf } from './rule-class';
import { day, when } from './time';
import type { Alert, Rule } from './types';

const BUNDLE_MS = 60_000;

export const isNews = (a: Alert) => typeof a.values?.title === 'string';

// A deleted rule is not there to ask: a daily alert then shows by its midnight time and no tick times.
export function isDaily(a: Alert, rule?: Rule) {
  if (isNews(a)) return false;
  if (rule) return classOf(rule.condition) === 'daily';
  const fromTick = ['feed_time', 'received_at'].some((key) => key in (a.values ?? {}));
  return !fromTick && /T00:00:00(\.0+)?Z$/.test(a.triggered_at);
}

export const firedAt = (a: Alert, rule: Rule | undefined, now: Date) =>
  isDaily(a, rule) ? `${day(a.triggered_at.slice(0, 10))}, daily` : when(a.triggered_at, now);

/** Seconds from the tick to the alert; empty where they say nothing. */
export function lag(a: Alert, rule?: Rule) {
  const seconds = (Date.parse(a.detected_at) - Date.parse(a.triggered_at)) / 1000;
  const telling = seconds >= 0 && seconds < 60 && !isNews(a) && !isDaily(a, rule);
  return telling ? `${seconds.toFixed(2)} s` : '';
}

function newestFirst(a: Alert, b: Alert) {
  if (a.detected_at === b.detected_at) return 0;
  return a.detected_at < b.detected_at ? 1 : -1;
}

/** Newest first; the same array when nothing is new. */
export function mergeAlerts(have: Alert[], got: Alert[]): Alert[] {
  const known = new Set(have.map((a) => a.alert_id));
  const added = got.filter((a) => !known.has(a.alert_id));
  return added.length ? [...have, ...added].sort(newestFirst) : have;
}

const isClose = (later: Alert | undefined, a: Alert) =>
  !!later && Date.parse(later.detected_at) - Date.parse(a.detected_at) < BUNDLE_MS;

/** Takes alerts newest first. Three or more firings of a rule on a symbol, each within a minute of the next, make one bundle. */
export function bundles(alerts: Alert[]): Alert[][] {
  const runs: Alert[][] = [];
  const open = new Map<string, Alert[]>();
  for (const a of alerts) {
    const key = JSON.stringify([a.rule_id, a.symbol]);
    const run = open.get(key);
    if (run && !isNews(a) && isClose(run.at(-1), a)) {
      run.push(a);
    } else {
      const started = [a];
      open.set(key, started);
      runs.push(started);
    }
  }
  const place = new Map(alerts.map((a, index) => [a, index]));
  const placeOf = ([first]: Alert[]) => (first && place.get(first)) ?? 0;
  return runs
    .flatMap((run) => (run.length > 2 ? [run] : run.map((a) => [a])))
    .sort((a, b) => placeOf(a) - placeOf(b));
}
