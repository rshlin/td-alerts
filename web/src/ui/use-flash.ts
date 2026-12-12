import { useCallback, useRef, useState } from 'react';

const SHOWN_MS = 4000;

/** Short messages over the desk, and the way to say one. */
export function useFlash() {
  const [flashes, setFlashes] = useState<{ id: number; message: string }[]>([]);
  const said = useRef(0);
  const say = useCallback((message: string) => {
    said.current += 1;
    const id = said.current;
    setFlashes((now) => [...now, { id, message }]);
    setTimeout(() => setFlashes((now) => now.filter((flash) => flash.id !== id)), SHOWN_MS);
  }, []);
  return [flashes, say] as const;
}
