import { useEffect, useState } from 'react';

import { httpApi } from './api/client';

const api = httpApi();

function statusText(reason: string | null) {
  if (reason === null) return 'Connecting';
  return reason ? `Not live: ${reason}` : 'Live';
}

export function App() {
  const [reason, setReason] = useState<string | null>(null);

  useEffect(() => {
    let current = true;
    void api
      .ready()
      .catch(() => 'the engine does not answer')
      .then((next) => {
        if (current) setReason(next);
      });
    return () => {
      current = false;
    };
  }, []);

  return (
    <main>
      <h1 className="page-title">Alerts</h1>
      <p role="status">{statusText(reason)}</p>
    </main>
  );
}
