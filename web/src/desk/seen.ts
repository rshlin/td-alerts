import type { Alert } from '../domain/types';
import type { KeyValueStore } from './storage';

/** Everything up to `at` is seen, and of what came later the alerts in `ids`. */
export interface Seen {
  at: string;
  ids: ReadonlySet<string>;
}

export function readSeen(storage: KeyValueStore, user: string): Seen {
  const at = storage.get(`${user}:seen`);
  const ids = storage.get(`${user}:seenIds`);
  return {
    at: typeof at === 'string' ? at : '',
    ids: new Set(Array.isArray(ids) ? ids.map(String) : []),
  };
}

export function saveSeen(storage: KeyValueStore, user: string, seen: Seen) {
  storage.set(`${user}:seen`, seen.at);
  storage.set(`${user}:seenIds`, [...seen.ids]);
}

const later = (a: string, b: string) => (a > b ? a : b);

export const joinSeen = (a: Seen, b: Seen): Seen => ({
  at: later(a.at, b.at),
  ids: new Set([...a.ids, ...b.ids]),
});

export const freshIn = (alerts: Alert[], seen: Seen): ReadonlySet<string> =>
  new Set(
    alerts
      .filter((a) => a.detected_at > seen.at && !seen.ids.has(a.alert_id))
      .map((a) => a.alert_id),
  );

/** Takes alerts newest first. The moment never passes an alert that is still fresh. */
export function seenBut(fresh: ReadonlySet<string>, alerts: Alert[], seen: Seen): Seen {
  const oldest = alerts.findLast((a) => fresh.has(a.alert_id));
  const upTo = oldest ? alerts.find((a) => a.detected_at < oldest.detected_at) : alerts[0];
  const at = later(seen.at, upTo?.detected_at ?? '');
  const covered = new Set(alerts.filter((a) => a.detected_at <= at).map((a) => a.alert_id));
  const here = alerts.map((a) => a.alert_id).filter((id) => !fresh.has(id));
  return { at, ids: new Set([...seen.ids, ...here].filter((id) => !covered.has(id))) };
}
