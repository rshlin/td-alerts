const SHORT: Intl.DateTimeFormatOptions = { day: 'numeric', month: 'short' };
const LONG: Intl.DateTimeFormatOptions = { ...SHORT, year: 'numeric' };

export const zone = (now: Date) =>
  Intl.DateTimeFormat('en-GB', { timeZoneName: 'short' })
    .formatToParts(now)
    .find((part) => part.type === 'timeZoneName')?.value ?? '';

export const clock = (iso: string) =>
  new Date(iso).toLocaleTimeString('en-GB', {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });

export const sameDay = (iso: string, now: Date) =>
  new Date(iso).toDateString() === now.toDateString();

export const when = (iso: string, now: Date) =>
  sameDay(iso, now)
    ? clock(iso)
    : `${new Date(iso).toLocaleDateString('en-GB', SHORT)}, ${clock(iso).slice(0, 5)}`;

export function full(iso: string) {
  const at = new Date(iso);
  return `${at.toLocaleDateString('en-GB', LONG)}, ${clock(iso)} ${zone(at)}`;
}

/** The date of a daily candle, the same in every time zone. */
export const day = (iso: string) =>
  new Date(iso.length === 10 ? `${iso}T00:00:00Z` : iso).toLocaleDateString('en-GB', {
    ...LONG,
    timeZone: 'UTC',
  });

/** To the minute, for "Not live since …". */
export const since = (iso: string, now: Date) =>
  sameDay(iso, now) ? clock(iso).slice(0, 5) : when(iso, now);
