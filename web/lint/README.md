# Lint policy

Taken from the eventory app. `npm run check` runs all of it, and so does CI.

## Gates

| Rule                  | Limit                         |
| --------------------- | ----------------------------- |
| Cyclomatic complexity | 10                            |
| Cognitive complexity  | 15                            |
| Function length       | 60 lines, 80 in a `.tsx` file |
| File length           | 400 lines                     |
| Parameters            | 4                             |
| Nesting depth         | 4                             |

Blank lines and comments do not count. Tests are exempt from the two length limits only.
`npm run analyze` also fails on unused files, exports and dependencies (knip), circular or forbidden
imports (dependency-cruiser) and copied code (jscpd).

## React and accessibility

The rules `eslint-config-next` turns on from `eslint-plugin-react`, `eslint-plugin-react-hooks` and
`eslint-plugin-jsx-a11y`, all as errors.

## Layers

| Layer        | May not                                                                                    |
| ------------ | ------------------------------------------------------------------------------------------ |
| `src/domain` | import anything outside itself, or read the clock, the environment, storage or the network |
| `src/ui`     | import `src/api`: it reaches the engine through `src/desk`                                 |

The generated schema is imported only by `src/api` and `src/domain/types.ts`. The domain takes `now`
as an argument.

## Comments

Default to no comment. A comment says what the code cannot: a reason, an outside limit, a trap.

- At most two lines, and at most 15% of a file. No history, no commented-out code.
- Inside a function body it starts with `why:`, `invariant:`, `trap:`, `see:` or `debt:`.
- `debt: <ceiling>, <trigger> — docs/web/debt.md#<slug>` names a known shortcut; the row must exist.
- `TODO` needs an issue URL or a `docs/` path.
- `lint-allow-comment: <reason>` lets one comment break a rule; an ESLint disable names the rule and
  ends with `-- <reason>`.
