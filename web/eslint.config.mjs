import jsxA11y from 'eslint-plugin-jsx-a11y';
import react from 'eslint-plugin-react';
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

// What eslint-config-next turns on, without the Next.js and import plugins.
const REACT_RULES = {
  ...react.configs.recommended.rules,
  'react/no-unknown-property': 'off',
  'react/react-in-jsx-scope': 'off',
  'react/prop-types': 'off',
  'react/jsx-no-target-blank': 'off',
  'jsx-a11y/alt-text': ['error', { elements: ['img'] }],
  'jsx-a11y/aria-props': 'error',
  'jsx-a11y/aria-proptypes': 'error',
  'jsx-a11y/aria-unsupported-elements': 'error',
  'jsx-a11y/role-has-required-aria-props': 'error',
  'jsx-a11y/role-supports-aria-props': 'error',
};

const NO_CLOCK = 'the domain takes `now` as an argument.';

// The domain is pure: no clock, environment, storage or network.
const DOMAIN_RULES = {
  'no-restricted-properties': [
    'error',
    { object: 'Date', property: 'now', message: `Date.now() reads the clock; ${NO_CLOCK}` },
  ],
  'no-restricted-syntax': [
    'error',
    {
      selector: "NewExpression[callee.name='Date'][arguments.length=0]",
      message: `new Date() reads the clock; ${NO_CLOCK}`,
    },
  ],
  'no-restricted-globals': [
    'error',
    { name: 'process', message: 'The domain reads no environment.' },
    { name: 'localStorage', message: 'The domain reads no storage.' },
    { name: 'fetch', message: 'The domain makes no requests.' },
  ],
};

export default [
  { ignores: ['dist/**', 'coverage/**', 'src/api/schema.d.ts'] },
  // ESLint's cache keys on this config, not on the code of the local rules: their hash here makes a
  // change to any of them lint every file again.
  { settings: { ruleInputs: ruleInputsKey(import.meta.dirname) } },
  ...tseslint.configs.recommended.map((config) => ({ ...config, files: ['**/*.{ts,tsx}'] })),
  { files: ['**/*.{ts,tsx}'], ...reactHooks.configs.flat.recommended },
  {
    files: ['**/*.{ts,tsx}'],
    plugins: { react, 'jsx-a11y': jsxA11y },
    settings: { react: { version: 'detect' } },
    rules: REACT_RULES,
  },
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
  { files: ['src/domain/**/*.ts'], rules: DOMAIN_RULES },
  // A test file is a list of cases: a long describe block or file is not a design smell.
  {
    files: ['**/*.test.{js,mjs,ts,tsx}'],
    rules: { 'gate/max-lines-per-function': 'off', 'gate/max-lines': 'off' },
  },
];
