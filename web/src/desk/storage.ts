export interface KeyValueStore {
  get(key: string): unknown;
  set(key: string, value: unknown): void;
}

const PREFIX = 'td-alerts:';

/** Where the browser keeps nothing, the desk works and only forgets. */
export const browserStorage = (): KeyValueStore => ({
  get(key) {
    try {
      return JSON.parse(localStorage.getItem(PREFIX + key) ?? 'null');
    } catch {
      return null;
    }
  },
  set(key, value) {
    try {
      localStorage.setItem(PREFIX + key, JSON.stringify(value));
    } catch {
      return;
    }
  },
});

export function memoryStorage(): KeyValueStore {
  const values = new Map<string, unknown>();
  return {
    get: (key) => values.get(key) ?? null,
    set: (key, value) => void values.set(key, value),
  };
}
