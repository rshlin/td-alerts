import { ESLint } from 'eslint';
import { beforeAll, describe, expect, test } from 'vitest';

// These tests lint fixture text through the repository's own ESLint config: a gate that is not
// wired into the config, or loses its message, fails here.
const eslint = new ESLint();

async function findings(code, filePath = 'src/sample.ts') {
  const [result] = await eslint.lintText(code, { filePath });
  return result.messages;
}

const ids = async (...args) => (await findings(...args)).map((message) => message.ruleId);

const POLICY = 'Policy: web/lint/README.md';
// A hang guard, not a speed bar: the first lint loads the whole config cold, a second or two when
// quiet and past a minute when the laptop swaps under the coverage run.
const SLOW = 180_000;

beforeAll(() => findings('export {};\n'), SLOW);

const steps = (count) => Array.from({ length: count }, (_, n) => `  total += ${n};`).join('\n');

// A function spanning exactly `lines` lines of code.
const functionOf = (lines) =>
  `export function f() {\n  let total = 0;\n${steps(lines - 4)}\n  return total;\n}\n`;

const fileOf = (lines) =>
  Array.from({ length: lines }, (_, n) => `export const v${n} = ${n};`).join('\n') + '\n';

// Cyclomatic complexity is `branches + 1`.
const branches = (count) => {
  const checks = Array.from({ length: count }, (_, n) => `  if (x === ${n}) return ${n};`);
  return `export function f(x) {\n${checks.join('\n')}\n  return -1;\n}\n`;
};

function nest(depth) {
  const open = Array.from({ length: depth }, (_, n) => `${'  '.repeat(n + 1)}if (x > ${n}) {`);
  const close = open.map((line) => `${line.match(/^ */)[0]}}`).reverse();
  return [...open, `${'  '.repeat(depth + 1)}total += 1;`, ...close].join('\n');
}

// `copies` side-by-side if-chains `depth` deep: cognitive complexity grows with each level.
const nested = (depth, copies) =>
  `export function f(x) {\n  let total = 0;\n${Array(copies).fill(nest(depth)).join('\n')}\n  return total;\n}\n`;

const params = (count) => {
  const names = Array.from({ length: count }, (_, n) => `p${n}`).join(', ');
  return `export function f(${names}) {\n  return [${names}];\n}\n`;
};

const GATES = [
  ['gate/complexity', branches(10), branches(9)],
  ['gate/cognitive-complexity', nested(4, 2), nested(4, 1)],
  ['gate/max-lines-per-function', functionOf(61), functionOf(60)],
  ['gate/max-lines', fileOf(401), fileOf(400)],
  ['gate/max-params', params(5), params(4)],
  ['gate/max-depth', nested(5, 1), nested(4, 1)],
];

describe('a gate', () => {
  test.each(GATES)('%s fails over its limit and names the fix and the policy', async (id, over) => {
    const found = (await findings(over)).filter((message) => message.ruleId === id);

    expect(found).toHaveLength(1);
    expect(found[0].severity).toBe(2);
    expect(found[0].message).toMatch(/ Fix: .+\./);
    expect(found[0].message).toContain(`${POLICY}#gates`);
  });

  test.each(GATES)('%s passes at its limit', async (id, _over, atLimit) => {
    expect(await ids(atLimit)).not.toContain(id);
  });
});

describe('the parameter gate', () => {
  test('counts each element of a destructured rest array', async () => {
    const rest = 'export const f = (...[, a, b, c, d]) => [a, b, c, d];\n';
    expect(await ids(rest)).toContain('gate/max-params');
  });
  test.each([
    [
      'a nested rest array',
      'export const f = (...[a, ...[b, ...[c, ...[d, e]]]]) => [a, b, c, d, e];\n',
    ],
    ['a declared function', 'export declare function f(a: 1, b: 2, c: 3, d: 4, e: 5): void;\n'],
    ['a function type', 'export type F = (a: 1, b: 2, c: 3, d: 4, e: 5) => void;\n'],
    ['an interface method', 'export interface I {\n  m(a: 1, b: 2, c: 3, d: 4, e: 5): void;\n}\n'],
  ])('counts the parameters of %s', async (_kind, code) => {
    expect(await ids(code)).toContain('gate/max-params');
  });
  test('counts a plain rest parameter once', async () => {
    expect(
      await ids('export function f(a, b, c, ...rest) {\n  return [a, b, c, rest];\n}\n'),
    ).not.toContain('gate/max-params');
  });
});

describe('the function length gate', () => {
  test('does not count blank lines or comments', async () => {
    const spaced = functionOf(60).replaceAll('\n  total', '\n\n  // why: spacing\n  total');

    expect(await ids(spaced)).not.toContain('gate/max-lines-per-function');
  });

  test('gives a .tsx component 80 lines', async () => {
    expect(await ids(functionOf(80), 'src/sample.tsx')).not.toContain(
      'gate/max-lines-per-function',
    );
    expect(await ids(functionOf(81), 'src/sample.tsx')).toContain('gate/max-lines-per-function');
  });

  test('gives a .ts function no such allowance', async () => {
    expect(await ids(functionOf(61), 'src/sample.ts')).toContain('gate/max-lines-per-function');
  });
});

describe('a test file', () => {
  const file = 'src/sample.test.ts';

  test('may have a long function and a long file', async () => {
    expect(await ids(functionOf(120), file)).not.toContain('gate/max-lines-per-function');
    expect(await ids(fileOf(401), file)).not.toContain('gate/max-lines');
  });

  test('is held to the other gates', async () => {
    expect(await ids(branches(10), file)).toContain('gate/complexity');
    expect(await ids(params(5), file)).toContain('gate/max-params');
    expect(await ids(nested(5, 1), file)).toContain('gate/max-depth');
  });
});

test('the domain reads no clock, environment, storage or network', async () => {
  const code =
    'export const f = () => [Date.now(), new Date(), process, localStorage, fetch, new Date(0)];\n';
  const restricted = (found) => found.filter((id) => id?.startsWith('no-restricted-'));

  expect(restricted(await ids(code, 'src/domain/sample.ts'))).toHaveLength(5);
  expect(restricted(await ids(code, 'src/sample.ts'))).toEqual([]);
});

const dense = Array.from(
  { length: 40 },
  (_, n) => `${n < 7 ? `// why: reason ${n}\n` : ''}export const v${n} = ${n};`,
).join('\n');

const COMMENTS = [
  ['comment/max-lines', '// why: one\n// two\n// three\nexport const x = 1;\n'],
  ['comment/no-narration', '// Now the cache is warm\nexport const x = 1;\n'],
  ['comment/no-commented-code', '// const total = sum(items);\nexport const x = 1;\n'],
  ['comment/todo-needs-link', '// TODO: drop the fallback\nexport const x = 1;\n'],
  ['comment/density', dense],
  ['comment/restates-code', '// load the config\nexport const config = load();\n'],
  ['comment/needs-tag', 'export function f() {\n  // check the cache\n  return 1;\n}\n'],
  ['comment/no-ponytail', '// ponytail: global lock, one worker\nexport const x = 1;\n'],
  ['comment/debt-needs-link', '// debt: one worker\nexport const x = 1;\n'],
  ['comment/allow-needs-reason', '// lint-allow-comment: short\nexport const x = 1;\n'],
  [
    'comment/disable-needs-reason',
    'export function f() {\n  // eslint-disable-next-line no-console\n  console.log(1);\n}\n',
  ],
  ['comment/disable-needs-rule', '// eslint-disable-next-line -- the CLI prints\nconst x = 1;\n'],
];

describe('a comment rule', () => {
  test.each(COMMENTS)('%s fails and names the policy', async (id, code) => {
    const found = (await findings(code)).filter((message) => message.ruleId === id);

    expect(found.length).toBeGreaterThan(0);
    expect(found[0].severity).toBe(2);
    expect(found[0].message).toContain(`${POLICY}#comments`);
  });

  test('applies to TSX, where a JSX comment in a function needs a tag too', async () => {
    const code = 'export function A() {\n  return <div>{/* the header */}</div>;\n}\n';

    expect(await ids(code, 'src/sample.tsx')).toContain('comment/needs-tag');
  });

  test('accepts a tagged comment, a reasoned escape and a reasoned disable', async () => {
    const code = [
      'export function f() {',
      '  // why: the provider rate-limits this call',
      '  // eslint-disable-next-line no-console -- the CLI prints',
      '  console.log(1);',
      '  return 1;',
      '}',
      '// why: one',
      '// two',
      '// lint-allow-comment: the provider contract needs all three lines',
      '// three',
      'export const x = 1;',
      '',
    ].join('\n');

    const found = (await ids(code)).filter((id) => id?.startsWith('comment/'));

    expect(found).toEqual([]);
  });
});
