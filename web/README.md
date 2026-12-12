# td-alerts web

The trader's desk: a separate page over the engine's HTTP API. The engine does not serve it.
React 19, TypeScript, Vite.

Built so far: the desk and an alert's detail. The rule form and the rule page are still in `../design`
(the mockups and the behaviour in `partials/desk.js`); the use cases are in `../docs/use-cases.md`.

```sh
npm ci
npm run dev     # proxies /users, /readyz and /healthz to ENGINE_URL, http://127.0.0.1:10000 by default
npm run check   # contract, lint, types, unused code, tests, build
npm run e2e     # the screens in the installed Chrome, against a faked engine
```

- `src/api/schema.d.ts` is generated from `../api/openapi.yaml`: `npm run generate`. The check fails
  when it is out of date.
- The engine sends no CORS headers: outside development the page and the API need one origin, so put
  a proxy in front.
- Tokens and base styles are imported from `../design/src`, so there is one copy.
- Lint policy: [lint/README.md](lint/README.md).
