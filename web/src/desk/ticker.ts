export type Ticker = (ms: number, beat: () => void) => () => void;

const plainTicker: Ticker = (ms, beat) => {
  const timer = setInterval(beat, ms);
  return () => clearInterval(timer);
};

/** A browser slows the timers of a hidden tab down, but not those of a worker. */
export const workerTicker: Ticker = (ms, beat) => {
  try {
    const source = `setInterval(() => postMessage(0), ${Number(ms)})`;
    const url = URL.createObjectURL(new Blob([source], { type: 'text/javascript' }));
    const worker = new Worker(url);
    let stopPlain: (() => void) | null = null;
    worker.onmessage = beat;
    worker.onerror = () => {
      stopPlain ??= plainTicker(ms, beat);
    };
    return () => {
      worker.terminate();
      stopPlain?.();
      URL.revokeObjectURL(url);
    };
  } catch {
    return plainTicker(ms, beat);
  }
};
