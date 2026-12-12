// The comment rules of web/lint/README.md#comments, as an ESLint plugin.
import eslintComments from '@eslint-community/eslint-plugin-eslint-comments';

import { analyze } from './comment-analysis.mjs';
import { checks } from './comment-checks.mjs';
import { withPolicy } from './policy.mjs';

const POLICY = 'web/lint/README.md#comments';

const MESSAGES = {
  'max-lines':
    'Comment is {{n}} lines, over {{limit}}. Keep the line that says why; the rest goes in git.',
  'no-narration':
    'Comment narrates the change. Git holds history: delete it, or say why the code is so.',
  'no-commented-code': 'Commented-out code. Delete it: git keeps the old version.',
  'todo-needs-link': 'TODO without a link. Add an issue URL or an docs/ path, or do it now.',
  density:
    'Comments, doc comments included, are {{pct}}% of code lines, over 15%. Delete what the code says; prefer better names.',
  'restates-code': 'Comment repeats the code it sits on. Delete it, or say why instead of what.',
  'doc-on-internal':
    'Doc comment not on the line above an exported name. Delete it; if the code is unclear, rename or retype it.',
  'doc-restates-signature':
    'Comment restates the signature below it. Delete it, or state what the types cannot: units, side effects, throws.',
  'needs-tag':
    'In a function body start with why:, invariant:, trap:, see: or debt:, or delete the comment.',
  'no-ponytail':
    'Rewrite as `debt: <ceiling>, <upgrade trigger> — <ledger link>` and add a ledger row.',
  'debt-needs-link':
    '{{problem}} Use one line: `debt: <ceiling>, <trigger> — <repo ledger link>#<slug>`.',
  'allow-needs-reason':
    'Give lint-allow-comment a reason of 10+ characters: `lint-allow-comment: <why>`.',
};

const EXTRA_OPTIONS = {
  'debt-needs-link': { repoName: { type: 'string' }, ledgerPath: { type: 'string' } },
};

function commentRule(name, check) {
  return {
    meta: {
      type: 'suggestion',
      docs: { description: MESSAGES[name] },
      messages: { [name]: `${MESSAGES[name]} Policy: ${POLICY}{{url}}` },
      schema: [
        {
          type: 'object',
          properties: { policyUrl: { type: 'string' }, ...EXTRA_OPTIONS[name] },
          additionalProperties: false,
        },
      ],
    },
    create(context) {
      const options = context.options[0] ?? {};
      const url = options.policyUrl ? ` (${options.policyUrl})` : '';
      const report = (loc, data = {}) =>
        context.report({ loc, messageId: name, data: { ...data, url } });
      return {
        'Program:exit'() {
          check({ analysis: analyze(context.sourceCode), context, options, report });
        },
      };
    },
  };
}

const disableRule = (name, fix) => withPolicy(eslintComments.rules[name], { fix, policy: POLICY });

const plugin = {
  meta: { name: 'eslint-plugin-comment', version: '1.0.0' },
  rules: {
    ...Object.fromEntries(
      Object.entries(checks).map(([name, check]) => [name, commentRule(name, check)]),
    ),
    'disable-needs-reason': disableRule(
      'require-description',
      'end the directive with `-- <reason>`.',
    ),
    'disable-needs-rule': disableRule(
      'no-unlimited-disable',
      'name the rules: `eslint-disable-next-line <rule> -- <reason>`.',
    ),
  },
};

export default plugin;
