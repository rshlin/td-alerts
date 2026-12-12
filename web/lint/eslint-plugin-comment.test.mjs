import { mkdtempSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import tsParser from '@typescript-eslint/parser';
import { Linter } from 'eslint';
import { describe, expect, test } from 'vitest';

import plugin from './eslint-plugin-comment.mjs';

const LEDGER = 'docs/web/debt.md';

function lint(code, rule, options = [], filename = 'sample.js') {
  const typescript = /\.tsx?$/.test(filename) ? { parser: tsParser } : {};
  const config = {
    files: ['**/*.js', '**/*.ts', '**/*.tsx'],
    plugins: { comment: plugin },
    rules: { [`comment/${rule}`]: ['error', ...options] },
    languageOptions: { ecmaVersion: 'latest', sourceType: 'module', ...typescript },
  };
  const messages = new Linter({ configType: 'flat' }).verify(code, [config], filename);
  expect(messages.filter((m) => m.fatal)).toEqual([]);
  return messages.filter((m) => m.ruleId === `comment/${rule}`);
}

const lines = (...args) => lint(...args).map((m) => m.line);
const fails = (...args) => expect(lines(...args)).not.toEqual([]);
const passes = (...args) => expect(lines(...args)).toEqual([]);

function codeLines(count) {
  return Array.from({ length: count }, (_, n) => `export const value${n} = ${n};\n`).join('');
}

function dense(comments, code) {
  const commented = Array.from(
    { length: comments },
    (_, n) => `// why: reason ${n}\nexport const v${n} = ${n};\n\n`,
  );
  return commented.join('') + codeLines(code - comments);
}

function jsdoc(contentLines, target = 'export function f() {\n  return 1;\n}\n') {
  const body = Array.from({ length: contentLines }, (_, n) => ` * Line ${n}.`).join('\n');
  return `/**\n${body}\n */\n${target}`;
}

const debt = (slug, repo = 'web') =>
  `// debt: one worker, a second worker — ${LEDGER.replace('web', repo)}#${slug}\nconst x = 1;\n`;

describe('comment/max-lines', () => {
  test('a three-line block fails', () =>
    fails('// why: one\n// two\n// three\nconst x = 1;\n', 'max-lines'));
  test('a two-line block passes', () => passes('// why: one\n// two\nconst x = 1;\n', 'max-lines'));
  test('a seven-line JSDoc on an export fails', () => fails(jsdoc(7), 'max-lines'));
  test('a six-line JSDoc on an export passes', () => passes(jsdoc(6), 'max-lines'));
  test('a three-line JSDoc on a private function fails', () =>
    fails(jsdoc(3, 'function f() {}\n'), 'max-lines'));
  test('a JSDoc before a decorator gets the doc limit', () =>
    passes(jsdoc(5, '@sealed\nexport class Service {}\n'), 'max-lines', [], 'sample.ts'));
  test('a JSDoc on a method of an exported class gets the doc limit', () =>
    passes(
      'export class Service {\n  /**\n   * One.\n   * Two.\n   * Three.\n   */\n  run(): void {}\n}\n',
      'max-lines',
      [],
      'sample.ts',
    ));
  test('a JSDoc on a method of a private class does not', () =>
    fails(
      'class Service {\n  /**\n   * One.\n   * Two.\n   * Three.\n   */\n  run(): void {}\n}\n',
      'max-lines',
      [],
      'sample.ts',
    ));
  test('a leading licence header is exempt', () =>
    passes(
      '// Copyright 2026 Example\n// SPDX-License-Identifier: MIT\n// Licensed as above.\nconst x = 1;\n',
      'max-lines',
    ));
});

describe('comment/no-narration', () => {
  test('change narration fails', () =>
    fails('// Retry was added for the flaky provider\nconst x = 1;\n', 'no-narration'));
  test('now at the start fails', () =>
    fails('// Now the cache is warm\nconst x = 1;\n', 'no-narration'));
  test('a review reference fails', () =>
    fails('// per the review round two\nconst x = 1;\n', 'no-narration'));
  test('narration after a tag fails', () =>
    fails('function f() {\n  // why: now uses the replica\n  return 1;\n}\n', 'no-narration'));
  test('bare words and ids pass', () =>
    passes(
      '// Ziina retries an added refund until task-07 settles, per R1.4\nconst x = 1;\n',
      'no-narration',
    ));
});

describe('comment/no-commented-code', () => {
  test('a commented-out statement fails', () =>
    fails('// const total = sum(items);\nconst x = 1;\n', 'no-commented-code'));
  test('a commented-out call fails', () =>
    fails('// refresh(cache);\nconst x = 1;\n', 'no-commented-code'));
  test('a commented-out opening line in a block comment fails', () =>
    fails('/* if (ready) { */\nconst x = 1;\n', 'no-commented-code'));
  test('a commented-out typed statement fails in TypeScript', () =>
    fails(
      '// const total: number = sum(items);\nconst x = 1;\n',
      'no-commented-code',
      [],
      'sample.ts',
    ));
  test('prose ending in a parenthesis passes', () =>
    passes('// Returns the total (in fils)\nconst x = 1;\n', 'no-commented-code'));
  test('a tagged reference to a call passes', () =>
    passes('// see: refresh();\nconst x = 1;\n', 'no-commented-code'));
  test('a lone brace or word passes', () =>
    passes('// }\n// (none)\nconst x = 1;\n', 'no-commented-code'));
  test('a label with a parenthetical passes', () => {
    const labels = [
      'Ziina (UAE)',
      'Count (cents)',
      'Prices in fils (AED/100)',
      'new users;',
      'typeof value;',
    ];
    for (const text of labels) {
      passes(`// ${text}\nconst x = 1;\n`, 'no-commented-code');
      passes(`// ${text}\nconst x: number = 1;\n`, 'no-commented-code', [], 'sample.ts');
    }
  });
  test('a JSDoc example passes', () =>
    passes(
      jsdoc(0).replace('/**', '/**\n * Books a slot.\n * @example\n *   const slot = book(day);'),
      'no-commented-code',
    ));
});

describe('comment/todo-needs-link', () => {
  test('a bare TODO fails', () =>
    fails('// TODO: drop the fallback\nconst x = 1;\n', 'todo-needs-link'));
  test('a linked TODO passes', () =>
    passes(
      '// TODO: drop it https://github.com/acme/repo/issues/4\nconst x = 1;\n',
      'todo-needs-link',
    ));
  test('a bare TODO in a JSX comment fails', () =>
    fails(
      'export const A = () => <div>{/* TODO: later */}</div>;\n',
      'todo-needs-link',
      [],
      'sample.tsx',
    ));
});

describe('comment/density', () => {
  test('over fifteen percent fails', () => fails(dense(7, 40), 'density'));
  test('fifteen percent passes', () => passes(dense(6, 40), 'density'));
  test('a short file is exempt', () => passes(dense(10, 39), 'density'));
  test('one finding per comment over the budget', () =>
    expect(lint(dense(9, 40), 'density')).toHaveLength(3));
  test('doc comments count', () => {
    const docs = Array.from(
      { length: 7 },
      (_, n) => `/** Throws on input ${n}. */\nexport const d${n} = ${n};\n`,
    );
    fails(docs.join('') + codeLines(33), 'density');
  });
});

describe('comment/restates-code', () => {
  test('a comment repeating the next line fails', () =>
    fails('// load the config\nconst config = load();\n', 'restates-code'));
  test('a trailing comment repeating its line fails', () =>
    fails('let userCount = 0;\nuserCount += 1; // count the users\n', 'restates-code'));
  test('a comment saying why passes', () =>
    passes(
      '// Ziina settles in fils, never dirhams\nconst amount = Math.round(total);\n',
      'restates-code',
    ));
  test('words in strings do not count', () =>
    passes('// load the config\nconst x = "load the config";\n', 'restates-code'));
  test('keywords do not count', () =>
    passes('function f(user) {\n  // why: return the user\n  return user;\n}\n', 'restates-code'));
  test('a divider is skipped', () =>
    passes('// --- load config ---\nfunction loadConfig() {}\n', 'restates-code'));
});

describe('comment/doc-on-internal', () => {
  test('a doc comment on a private function fails', () =>
    fails('/** Whether any range overlaps. */\nfunction overlapsAny() {}\n', 'doc-on-internal'));
  test('a doc comment on a private constant fails', () =>
    fails('/** The grid step. */\nconst STEP = 5;\n', 'doc-on-internal'));
  test('a doc comment as a file header fails', () =>
    fails(
      "/** The engine's slot list. */\nimport x from 'x';\nexport const y = x;\n",
      'doc-on-internal',
    ));
  test('a doc comment on a member of a private interface fails', () =>
    fails(
      'interface Slot {\n  /** Minutes from midnight. */\n  start: number;\n}\n',
      'doc-on-internal',
      [],
      'sample.ts',
    ));
  test('a doc comment on an export passes', () =>
    passes('/** Throws on a negative amount. */\nexport function f() {}\n', 'doc-on-internal'));
  test('a doc comment on a member of an exported interface passes', () =>
    passes(
      'export interface Slot {\n  /** Minutes from midnight. */\n  start: number;\n}\n',
      'doc-on-internal',
      [],
      'sample.ts',
    ));
  test('a doc comment on a member of an exported type passes', () =>
    passes(
      'export type Slot = {\n  /** Minutes from midnight. */\n  start: number;\n};\n',
      'doc-on-internal',
      [],
      'sample.ts',
    ));
  test('a doc comment on a method of an exported class passes', () =>
    passes(
      'export class Clock {\n  /** Milliseconds since the epoch. */\n  read() {}\n}\n',
      'doc-on-internal',
    ));
  test('a doc comment with a blank line before the export fails', () =>
    fails('/** Throws on a negative amount. */\n\nexport function f() {}\n', 'doc-on-internal'));
  test('a doc comment on a decorated private class fails', () =>
    fails(
      '/** Holds the clock. */\n@sealed\nclass Clock {}\n',
      'doc-on-internal',
      [],
      'sample.ts',
    ));
  test('a doc comment on a decorated exported class passes', () =>
    passes(
      '/** Holds the clock. */\n@sealed\nexport class Clock {}\n',
      'doc-on-internal',
      [],
      'sample.ts',
    ));
  test('a line comment on a private function passes', () =>
    passes('// why: Ziina rounds up\nfunction f() {}\n', 'doc-on-internal'));
  test('a reasoned escape suppresses it', () =>
    passes(
      '/** The grid. lint-allow-comment: a generated file needs its banner */\nconst STEP = 5;\n',
      'doc-on-internal',
    ));
});

describe('comment/doc-restates-signature', () => {
  test('a doc comment repeating the function name fails', () =>
    fails('/** Loads the config. */\nexport function loadConfig() {}\n', 'doc-restates-signature'));
  test('a doc comment repeating the parameters fails', () =>
    fails(
      '/** Whether any range overlaps from until. */\nexport function overlapsAny(ranges, from, until) {}\n',
      'doc-restates-signature',
    ));
  test('a doc comment repeating a member name fails', () =>
    fails(
      'export interface Booking {\n  /** The tenant id. */\n  tenantId: string;\n}\n',
      'doc-restates-signature',
      [],
      'sample.ts',
    ));
  test('a contract the signature cannot show passes', () =>
    passes(
      '/** Amount in fils; throws a RangeError when negative. */\nexport function refund(amount) {}\n',
      'doc-restates-signature',
    ));
  test('a line comment repeating the declaration below fails', () =>
    fails('// Loads the config.\nexport function loadConfig() {}\n', 'doc-restates-signature'));
  test('a block comment repeating a private declaration fails', () =>
    fails('/* the grid step */\nconst GRID_STEP = 5;\n', 'doc-restates-signature'));
  test('a doc comment repeating a wrapped signature fails', () =>
    fails(
      '/** Overlaps from until. */\nexport function overlapsAny(\n  ranges,\n  from,\n  until,\n) {\n  return ranges;\n}\n',
      'doc-restates-signature',
    ));
  test('words from the body do not count', () =>
    passes(
      '/** Rounds up. */\nexport function price(total) {\n  return roundsUp(total);\n}\n',
      'doc-restates-signature',
    ));
  test('a comment with a blank line before the declaration is not on it', () =>
    passes('// Loads the config.\n\nexport function loadConfig() {}\n', 'doc-restates-signature'));
  test('a contract with tags passes', () =>
    passes(
      '/**\n * Rounds up in the business favour.\n * @throws RangeError on a negative total.\n */\nexport function price(total) {}\n',
      'doc-restates-signature',
    ));
});

describe('comment/needs-tag', () => {
  test('an untagged comment in a function fails', () =>
    fails('function f() {\n  // check the cache\n  return 1;\n}\n', 'needs-tag'));
  test('an untagged comment in an arrow function fails', () =>
    fails('const f = () => {\n  // check the cache\n  return 1;\n};\n', 'needs-tag'));
  test('an untagged comment in a TypeScript function fails', () =>
    fails(
      'function f(): number {\n  // check the cache\n  return 1;\n}\n',
      'needs-tag',
      [],
      'sample.ts',
    ));
  test('an untagged JSX comment in a component fails', () =>
    fails(
      'export function A() {\n  return <div>{/* the header */}</div>;\n}\n',
      'needs-tag',
      [],
      'sample.tsx',
    ));
  test('a tagged JSX comment in a component passes', () =>
    passes(
      'export function A() {\n  return <div>{/* why: RTL mirrors it */}</div>;\n}\n',
      'needs-tag',
      [],
      'sample.tsx',
    ));
  test('a tagged comment in a function passes', () =>
    passes(
      'function f() {\n  // why: the cron job warms the cache\n  return 1;\n}\n',
      'needs-tag',
    ));
  test('prose starting with global is not a directive', () =>
    fails('function f() {\n  // global state lives in the store\n  return 1;\n}\n', 'needs-tag'));
  test('a directive in a function passes', () =>
    passes(
      'function f() {\n  // eslint-disable-next-line no-console -- the CLI prints\n  return 1;\n}\n',
      'needs-tag',
    ));
  test('a module-level comment passes', () =>
    passes('// Ziina caps a refund at the intent\nconst x = 1;\n', 'needs-tag'));
});

describe('comment/no-ponytail', () => {
  test('a ponytail marker fails and points to debt', () => {
    const [message] = lint(
      '// ponytail: global lock, fine for one worker\nconst x = 1;\n',
      'no-ponytail',
    );
    expect(message.message).toMatch(/debt:/);
  });
  test('a ponytail marker inside a function fails too', () =>
    fails('function f() {\n  // ponytail: naive scan\n  return 1;\n}\n', 'no-ponytail'));
  test('a debt marker passes', () => passes(debt('global-lock'), 'no-ponytail'));
});

describe('comment/debt-needs-link', () => {
  const ledgerDir = mkdtempSync(join(tmpdir(), 'ledger-'));
  const ledgerPath = join(ledgerDir, 'debt.md');
  writeFileSync(
    ledgerPath,
    '# Debt\n\n## Format\n\n### not-a-row\n\n## Rows\n\n### global-lock\n\nrow\n',
  );

  test('a linked debt marker passes', () => passes(debt('global-lock'), 'debt-needs-link'));
  test('a debt marker without a link fails', () =>
    fails('// debt: one worker, a second worker\nconst x = 1;\n', 'debt-needs-link'));
  test('a debt marker without a trigger fails', () =>
    fails(`// debt: one worker — ${LEDGER}#global-lock\nconst x = 1;\n`, 'debt-needs-link'));
  test('a debt marker over two lines fails', () =>
    fails(
      `// debt: one worker,\n// a second worker — ${LEDGER}#global-lock\nconst x = 1;\n`,
      'debt-needs-link',
    ));
  test("a link to another repository's ledger fails", () =>
    fails(debt('global-lock', 'design'), 'debt-needs-link', [{ repoName: 'web' }]));
  test("an anchor in the ledger's rows passes", () =>
    passes(debt('global-lock'), 'debt-needs-link', [{ ledgerPath }]));
  test("an anchor missing from the ledger's rows fails", () =>
    fails(debt('not-a-row'), 'debt-needs-link', [{ ledgerPath }]));
  test('an absent ledger file is not checked', () =>
    passes(debt('anything'), 'debt-needs-link', [{ ledgerPath: join(ledgerDir, 'missing.md') }]));
});

describe('escape', () => {
  const block = (reason) => `// why: one\n// two\n// lint-allow-comment: ${reason}\nconst x = 1;\n`;
  test('a reasoned escape suppresses the block', () =>
    passes(block('provider contract needs all three'), 'max-lines'));
  test('an escape without a reason does not suppress', () => fails(block('short'), 'max-lines'));
  test('an escape without a reason fails', () => fails(block('short'), 'allow-needs-reason'));
  test('a reasoned escape passes', () =>
    passes(block('provider contract needs all three'), 'allow-needs-reason'));
});

describe('message', () => {
  test('every comment rule names its fix and the policy', () => {
    for (const [name, rule] of Object.entries(plugin.rules)) {
      for (const text of Object.values(rule.meta.messages)) {
        expect(text, name).toMatch(/\w.*\. Policy: web\/lint\/README\.md/);
      }
    }
  });
  test('names the policy and the optional URL', () => {
    const [message] = lint('// TODO: later\nconst x = 1;\n', 'todo-needs-link', [
      { policyUrl: 'https://vault.example/coding' },
    ]);
    expect(message.message).toMatch(/Policy: web\/lint\/README\.md#comments/);
    expect(message.message).toMatch(/https:\/\/vault\.example\/coding/);
  });
});
