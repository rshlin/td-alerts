// A release may never come: a context menu or another window takes it.
const LONGEST_MS = 1500;

export interface Press {
  down(): void;
  up(): void;
  after(fn: () => void): void;
}

/** A page that moves between press and release swallows the click, so changes wait for the release. */
export function createPress(): Press {
  let pressed = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const waiting: (() => void)[] = [];

  function free() {
    pressed = false;
    for (const fn of waiting.splice(0)) fn();
  }

  function endIn(ms: number) {
    clearTimeout(timer);
    timer = setTimeout(free, ms);
  }

  return {
    down() {
      pressed = true;
      endIn(LONGEST_MS);
    },
    up() {
      // why: the click comes after the release, in the same turn
      if (pressed) endIn(0);
    },
    after(fn) {
      if (pressed) waiting.push(fn);
      else fn();
    },
  };
}
