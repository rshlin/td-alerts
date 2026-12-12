import { useEffect, useState } from 'react';

import { createEngine, readiness, type Readiness } from './api/client';

const engine = createEngine();

function statusText(state: Readiness | null) {
  if (!state) return 'Connecting';
  return state.ready ? 'Live' : `Not live: ${state.reason}`;
}

export function App() {
  const [state, setState] = useState<Readiness | null>(null);

  useEffect(() => {
    let current = true;
    void readiness(engine).then((next) => {
      if (current) setState(next);
    });
    return () => {
      current = false;
    };
  }, []);

  return (
    <main>
      <h1 className="page-title">Alerts</h1>
      <p role="status">{statusText(state)}</p>
    </main>
  );
}
