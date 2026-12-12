import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { describe, expect, onTestFinished, test } from 'vitest';

import config from '../eslint.config.mjs';
import { ruleInputsKey } from './rule-inputs.mjs';

function project() {
  const root = mkdtempSync(join(tmpdir(), 'rule-inputs-'));
  onTestFinished(() => rmSync(root, { recursive: true, force: true }));
  mkdirSync(join(root, 'lint'));
  writeFileSync(join(root, 'lint/eslint-plugin-gate.mjs'), 'export default {};\n');
  writeFileSync(join(root, 'lint/gates.test.mjs'), "test('a', () => {});\n");
  writeFileSync(join(root, 'package-lock.json'), '{}\n');
  writeFileSync(join(root, 'ledger.md'), '## Rows\n');

  return root;
}

describe("the key of the lint rules' inputs", () => {
  test('stays the same while nothing a rule depends on changes', () => {
    const root = project();
    const before = ruleInputsKey(root, [join(root, 'ledger.md')]);
    writeFileSync(join(root, 'lint/gates.test.mjs'), "test('b', () => {});\n");
    writeFileSync(join(root, 'src.ts'), 'export {};\n');

    expect(ruleInputsKey(root, [join(root, 'ledger.md')])).toBe(before);
  });

  test.each([
    ["a local rule's code", 'lint/eslint-plugin-gate.mjs'],
    ['a new module beside the rules', 'lint/policy.mjs'],
    ['the lockfile', 'package-lock.json'],
    ['a file a rule reads', 'ledger.md'],
  ])('changes with %s', (_, file) => {
    const root = project();
    const before = ruleInputsKey(root, [join(root, 'ledger.md')]);
    writeFileSync(join(root, file), 'changed\n');

    expect(ruleInputsKey(root, [join(root, 'ledger.md')])).not.toBe(before);
  });

  test("is in the ESLint config's settings, which its cache keys on", () => {
    const settings = config.flatMap((block) => (block.settings ? [block.settings] : []));

    expect(settings.map((block) => block.ruleInputs).filter(Boolean)).toEqual([
      expect.stringMatching(/^[0-9a-f]{64}$/),
    ]);
  });
});
