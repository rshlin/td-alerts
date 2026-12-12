import createClient from 'openapi-fetch';

import type { paths } from './schema';

export const createEngine = (baseUrl = window.location.origin) =>
  createClient<paths>({ baseUrl, fetch: (request) => globalThis.fetch(request) });

export type Engine = ReturnType<typeof createEngine>;
export type Readiness = { ready: true } | { ready: false; reason: string };

/** Never throws: an engine that does not answer is a reason too. */
export async function readiness(engine: Engine): Promise<Readiness> {
  try {
    const { response, error } = await engine.GET('/readyz');
    return response.ok ? { ready: true } : { ready: false, reason: error?.error ?? 'not ready' };
  } catch {
    return { ready: false, reason: 'the engine does not answer' };
  }
}
