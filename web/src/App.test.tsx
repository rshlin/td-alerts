import { render, screen } from '@testing-library/react';
import { afterEach, expect, test, vi } from 'vitest';

import { App } from './App';

afterEach(() => vi.unstubAllGlobals());

const answer = (status: number, body: object) =>
  vi.fn(() => Promise.resolve(Response.json(body, { status })));

test.each([
  ['an engine that is ready', answer(200, { status: 'ok' }), 'Live'],
  [
    'the reason of one that is not',
    answer(503, { error: 'feed is stale' }),
    'Not live: feed is stale',
  ],
  [
    'no answer',
    vi.fn(() => Promise.reject(new TypeError('failed'))),
    'Not live: the engine does not answer',
  ],
])('shows %s', async (_case, fetch, text) => {
  vi.stubGlobal('fetch', fetch);
  const { unmount } = render(<App />);

  expect(await screen.findByText(text)).toBeTruthy();
  unmount();
});
