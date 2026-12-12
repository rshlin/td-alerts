# td-alerts web

The trader's desk: a separate page over the engine's HTTP API. The engine does not serve it.
React 19, TypeScript, Vite.

Three screens: the desk (alerts and rules, with an alert's detail over it), the rule form, and a rule's page
with its backtest and delete. The use cases are in [docs/use-cases.md](../docs/use-cases.md), the mockups in
[design/](../design/README.md).

## Run

Needs Node 24 and a running engine, for example `scripts/run.sh --stub` at the root.

```sh
npm ci
npm run dev      # http://localhost:5173
npm run build    # static files in dist/
npm run preview  # serves dist/ on http://localhost:4173
```

`dev` and `preview` proxy `/users`, `/readyz` and `/healthz` to `ENGINE_URL`, `http://127.0.0.1:10000` by default:
`ENGINE_URL=http://127.0.0.1:18080 npm run preview`.

The engine sends no CORS headers, so the page and the API need one origin. To deploy, serve `dist/` and
proxy these paths to the engine from the same host.

## Check

```sh
npm run check     # contract, lint, types, unused code, tests, build
npm run e2e       # the screens against a faked engine
npm run e2e:live  # one run through the built page, the real engine binary and its Twelve Data stub
```

Both e2e runs need an installed Chrome and stay out of `check`. `e2e:live` also needs Go, Python 3 and the recorded
samples, in `testdata/twelvedata/` or where `TDALERTS_SAMPLES` points. It starts and stops the engine itself, on
port 18837 with a fresh database, through `scripts/run.sh`. That script rebuilds `bin/td-alerts` and replaces
`var/td-alerts.pid`, so do not run `e2e:live` in a checkout where an engine is in use.

## Layers

- `src/domain/`: rules, alerts, texts and times. Pure: `now` is an argument.
- `src/api/`: the engine client. `schema.d.ts` is generated from `../api/openapi.yaml` by `npm run generate`;
  the check fails when it is out of date.
- `src/desk/`: what the page knows and does: polling, lost answers, the form's session, the browser's memory.
- `src/ui/`: the screens. Tokens and base styles are imported from `../design/src`, so there is one copy; additions
  are in `src/base.css`.

Lint policy: [lint/README.md](lint/README.md).
