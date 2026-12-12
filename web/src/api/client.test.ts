import { afterEach, expect, test, vi } from 'vitest';

import { httpApi } from './client';

afterEach(() => vi.unstubAllGlobals());

test.each([
  [
    'a proxy page is no answer',
    () => new Response('<html>Bad gateway</html>', { status: 502 }),
    { status: 0 },
  ],
  [
    'a reason is the answer of the engine',
    () => Response.json({ error: 'market data is down' }, { status: 503 }),
    { status: 503, message: 'market data is down' },
  ],
])('%s', async (_case, response, expected) => {
  vi.stubGlobal('fetch', () => Promise.resolve(response()));

  await expect(httpApi().listRules('anna')).rejects.toMatchObject(expected);
});
