import { useEffect, useEffectEvent, type RefObject } from 'react';

const BEAT_MS = 500;
const BEATS = 10;

function newOnShow(frame: HTMLElement): string[] {
  if (!document.hasFocus() || document.hidden) return [];
  const { bottom } = frame.getBoundingClientRect();
  const top = frame.querySelector('.td-head')?.getBoundingClientRect().bottom ?? 0;
  return [...frame.querySelectorAll<HTMLElement>('.td-alert[data-new]')]
    .filter((row) => {
      const box = row.getBoundingClientRect();
      const middle = (box.top + box.bottom) / 2;
      return middle > top && middle < bottom;
    })
    .flatMap((row) => JSON.parse(row.dataset.ids ?? '[]') as string[]);
}

/** An alert is seen after its row was on show, in a focused window, for 5 s. */
export function useSeen(
  frame: RefObject<HTMLElement | null>,
  active: boolean,
  onSeen: (ids: string[]) => void,
) {
  const seen = useEffectEvent(onSeen);

  useEffect(() => {
    if (!active) return;
    let shown = new Map<string, number>();
    const timer = setInterval(() => {
      const ids = frame.current ? newOnShow(frame.current) : [];
      shown = new Map(ids.map((id) => [id, (shown.get(id) ?? 0) + 1]));
      const done = ids.filter((id) => (shown.get(id) ?? 0) > BEATS);
      if (done.length) seen(done);
    }, BEAT_MS);
    return () => clearInterval(timer);
  }, [frame, active]);
}
