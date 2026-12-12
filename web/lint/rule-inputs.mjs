import { createHash } from 'node:crypto';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { join, relative } from 'node:path';

/**
 * A hash of what ESLint's rules depend on besides the file they lint: the code of the local rules
 * in `<root>/lint`, the lockfile that pins the plugins, and the `extra` files a rule reads. A file
 * that is missing hashes as empty.
 */
export function ruleInputsKey(root, extra = []) {
  const lint = join(root, 'lint');
  const rules = readdirSync(lint)
    .filter((name) => name.endsWith('.mjs') && !name.endsWith('.test.mjs'))
    .sort()
    .map((name) => join(lint, name));
  const hash = createHash('sha256');
  for (const file of [...rules, join(root, 'package-lock.json'), ...extra]) {
    hash.update(`${relative(root, file)}\0`);
    hash.update(existsSync(file) ? readFileSync(file) : '');
    hash.update('\0');
  }

  return hash.digest('hex');
}
