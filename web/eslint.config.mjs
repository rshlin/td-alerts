import reactHooks from 'eslint-plugin-react-hooks';
import tseslint from 'typescript-eslint';

import commentPlugin from './lint/eslint-plugin-comment.mjs';
import gatePlugin from './lint/eslint-plugin-gate.mjs';
import { ruleInputsKey } from './lint/rule-inputs.mjs';

const NO_PHYSICAL_STYLE_MESSAGE =
  'A JSX style prop may only set a CSS custom property (e.g. "--gap"); style everything else through a class.';

const NO_HTML = {
  selector: "JSXAttribute[name.name='dangerouslySetInnerHTML']",
  message: 'Rule names, symbols and news titles are untrusted: render them as text.',
};

const LINES = { skipBlankLines: true, skipComments: true };

// The thresholds and the reasons are in lint/README.md.
const GATES = {
  'gate/complexity': ['error', 10],
  'gate/cognitive-complexity': ['error', 15],
  'gate/max-lines-per-function': ['error', { max: 60, ...LINES }],
  'gate/max-lines': ['error', { max: 400, ...LINES }],
  'gate/max-params': ['error', 4],
  'gate/max-depth': ['error', 4],
};

const COMMENT_RULES = {
  'comment/max-lines': 'error',
  'comment/no-narration': 'error',
  'comment/no-commented-code': 'error',
  'comment/todo-needs-link': 'error',
  'comment/density': 'error',
  'comment/restates-code': 'error',
  'comment/doc-on-internal': 'error',
  'comment/doc-restates-signature': 'error',
  'comment/needs-tag': 'error',
  'comment/no-ponytail': 'error',
  'comment/debt-needs-link': ['error', { repoName: 'web' }],
  'comment/allow-needs-reason': 'error',
  'comment/disable-needs-reason': [
    'error',
    { ignore: ['eslint-enable', 'eslint-env', 'exported', 'global', 'globals'] },
  ],
  'comment/disable-needs-rule': 'error',
};

export default [
  { ignores: ['dist/**', 'coverage/**', 'src/api/schema.d.ts'] },
  // ESLint's cache keys on this config, not on the code of the local rules: their hash here makes a
  // change to any of them lint every file again.
  { settings: { ruleInputs: ruleInputsKey(import.meta.dirname) } },
  ...tseslint.configs.recommended.map((config) => ({ ...config, files: ['**/*.{ts,tsx}'] })),
  { files: ['**/*.{ts,tsx}'], ...reactHooks.configs.flat.recommended },
  {
    files: ['**/*.{js,jsx,mjs,ts,tsx}'],
    plugins: { gate: gatePlugin, comment: commentPlugin },
    rules: { ...GATES, ...COMMENT_RULES },
  },
  {
    files: ['**/*.tsx'],
    rules: {
      'gate/max-lines-per-function': ['error', { max: 80, ...LINES }],
      'no-restricted-syntax': [
        'error',
        NO_HTML,
        {
          selector:
            "JSXAttribute[name.name='style'] ObjectExpression > Property[computed=false][key.type='Identifier']",
          message: NO_PHYSICAL_STYLE_MESSAGE,
        },
        {
          selector:
            "JSXAttribute[name.name='style'] ObjectExpression > Property[key.type='Literal']:not([key.value=/^--/])",
          message: NO_PHYSICAL_STYLE_MESSAGE,
        },
      ],
    },
  },
  // A test file is a list of cases: a long describe block or file is not a design smell.
  {
    files: ['**/*.test.{js,mjs,ts,tsx}'],
    rules: { 'gate/max-lines-per-function': 'off', 'gate/max-lines': 'off' },
  },
];
