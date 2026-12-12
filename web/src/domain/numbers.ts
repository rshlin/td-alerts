/** For an input: no grouping. */
export const plainNumber = (v: number | string) =>
  typeof v === 'number' ? String(Number(v.toPrecision(10))) : String(v);

export const digits = (v: number, maximumSignificantDigits: number) =>
  v.toLocaleString('en-US', { maximumSignificantDigits });

export function shown(v: unknown): string {
  if (v == null) return 'no value';
  if (typeof v !== 'number') return String(v);
  if (Math.abs(v) < 1) return digits(v, 6);
  return v.toLocaleString('en-US', { maximumFractionDigits: Math.abs(v) >= 1000 ? 2 : 5 });
}
