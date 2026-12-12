import { useEffect, useEffectEvent, type RefObject } from 'react';

import { refocus } from './row-focus';

const traps: object[] = [];

const FOCUSABLE = 'button, input, select, a[href]';

function keepTabInside(e: KeyboardEvent, scope: HTMLElement) {
  const stops = [...scope.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
    (n) => !n.matches(':disabled') && n.offsetParent,
  );
  const [first] = stops;
  const last = stops.at(-1);
  const at = document.activeElement;
  let next: HTMLElement | undefined;
  if (!first) next = scope;
  else if (!scope.contains(at)) next = first;
  else if (e.shiftKey && (at === first || at === scope)) next = last;
  else if (!e.shiftKey && at === last) next = first;
  if (!next) return;
  e.preventDefault();
  next.focus();
}

/** Takes the focus and gives it back at the end. Of nested traps only the innermost hears the keys. */
export function useFocusTrap(
  ref: RefObject<HTMLElement | null>,
  active: boolean,
  onEscape: () => void,
) {
  const escape = useEffectEvent(onEscape);

  useEffect(() => {
    const scope = ref.current;
    if (!active || !scope) return;
    const opener = document.activeElement;
    const own = {};
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || traps.at(-1) !== own) return;
      if (e.key === 'Tab') keepTabInside(e, scope);
      if (e.key !== 'Escape') return;
      e.preventDefault();
      escape();
    };
    traps.push(own);
    const first = scope.querySelector<HTMLElement>('[data-autofocus]:not([inert] *)') ?? scope;
    first.focus({ preventScroll: true });
    // why: a redraw may take the focused button away, and the keys must still work
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('keydown', onKey);
      traps.splice(traps.indexOf(own), 1);
      if (opener instanceof HTMLElement) refocus(opener);
    };
  }, [ref, active]);
}
