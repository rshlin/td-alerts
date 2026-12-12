import { useEffect, useSyncExternalStore, type PointerEvent } from 'react';

import type { DeskStore } from './desk/store';
import { Desk } from './ui/Desk';
import { Enter } from './ui/Enter';

const RELEASES = ['pointerup', 'pointercancel', 'contextmenu', 'blur'];

export function App({ store }: { store: DeskStore }) {
  const desk = useSyncExternalStore(store.subscribe, store.getSnapshot);
  const unseen = desk.fresh.size;

  useEffect(() => store.start(), [store]);

  useEffect(() => {
    document.title = unseen ? `(${unseen}) Alerts` : 'Alerts';
  }, [unseen]);

  useEffect(() => {
    for (const name of RELEASES) window.addEventListener(name, store.press.up);
    return () => {
      for (const name of RELEASES) window.removeEventListener(name, store.press.up);
    };
  }, [store]);

  function press(e: PointerEvent) {
    if (e.button === 0 && !e.ctrlKey) store.press.down();
  }

  return (
    <div className="td" onPointerDown={press}>
      {desk.user ? (
        <Desk key={desk.user} desk={desk} store={store} />
      ) : (
        <Enter onEnter={store.enter} />
      )}
    </div>
  );
}
