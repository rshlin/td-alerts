// The size and complexity gates of web/lint/README.md#gates.
// trap: `builtinRules` is unsupported ESLint API; ESLint's exact pin makes an upgrade deliberate.
import { builtinRules } from 'eslint/use-at-your-own-risk';
import sonarjs from 'eslint-plugin-sonarjs';

import { withPolicy } from './policy.mjs';

const POLICY = 'web/lint/README.md#gates';

const gate = (rule, fix) => withPolicy(rule, { fix, policy: POLICY });

const parameterCount = (params) =>
  params.reduce(
    (count, param) =>
      count +
      (param?.type === 'RestElement' && param.argument.type === 'ArrayPattern'
        ? parameterCount(param.argument.elements)
        : 1),
    0,
  );

const maxParams = {
  meta: {
    type: 'suggestion',
    docs: { description: 'Limit parameters, counting each element of a destructured rest array.' },
    schema: [{ type: 'integer', minimum: 0 }],
    messages: {
      exceed: 'Function has too many parameters ({{count}}). Maximum allowed is {{max}}.',
    },
  },
  create(context) {
    const max = context.options[0] ?? 3;
    const check = (node) => {
      const count = parameterCount(node.params);
      if (count > max) context.report({ node, messageId: 'exceed', data: { count, max } });
    };
    return {
      FunctionDeclaration: check,
      FunctionExpression: check,
      ArrowFunctionExpression: check,
      TSDeclareFunction: check,
      TSFunctionType: check,
      TSMethodSignature: check,
    };
  },
};

const plugin = {
  meta: { name: 'eslint-plugin-gate', version: '1.0.0' },
  rules: {
    complexity: gate(
      builtinRules.get('complexity'),
      'split the function, or replace a chain of branches with a lookup table.',
    ),
    'cognitive-complexity': gate(
      sonarjs.rules['cognitive-complexity'],
      'return early and move nested blocks into named functions.',
    ),
    'max-lines-per-function': gate(
      builtinRules.get('max-lines-per-function'),
      'move a cohesive step into a named function.',
    ),
    'max-lines': gate(
      builtinRules.get('max-lines'),
      'split the file by responsibility into smaller modules.',
    ),
    'max-params': gate(maxParams, 'pass related values as one options object.'),
    'max-depth': gate(
      builtinRules.get('max-depth'),
      'return early, or move the inner block into a named function.',
    ),
  },
};

export default plugin;
