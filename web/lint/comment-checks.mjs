// One check per comment rule: it reads a file's analysis and reports through the rule's callback.
import { existsSync, readFileSync, statSync } from 'node:fs';
import { resolve } from 'node:path';

import {
  ALLOW,
  ALLOW_MIN_REASON,
  identifierWords,
  lineLoc,
  locOf,
  nextCodeLine,
  open,
  openEntries,
  untagged,
  words,
} from './comment-analysis.mjs';

const MAX_BLOCK = 2;
const MAX_DOC = 6;
const DENSITY_PERCENT = 15;
const DENSITY_MIN_CODE = 40;
const RESTATE_RATIO = 0.6;
const RESTATE_MIN_WORDS = 2;
const TAGS = ['why:', 'invariant:', 'trap:', 'see: ', 'debt:'];
const NARRATION = new RegExp(
  [
    String.raw`^now\b`,
    String.raw`\bnow (?:we|uses?|returns?|handles?|supports?)\b`,
    String.raw`\b(?:was|were|has been|have been|is now) (?:added|fixed|changed|updated|removed)\b`,
    String.raw`\bfixed (?:a |the )?bug\b`,
    String.raw`\bpreviously\b|\bupdated to\b|\bfor now\b`,
    String.raw`\breview(?:er)? (?:round|finding)\b`,
  ].join('|'),
  'i',
);
const TODO = /\b(?:TODO|FIXME|XXX)\b/;
const LINK = /https?:\/\/\S+|docs\/\S+\.md/;
const PONYTAIL = /^ponytail:/i;
const LEDGER_LINK = String.raw`(docs\/([\w.-]+)\/` + String.raw`debt\.md#([a-z0-9][a-z0-9-]*))`;
const DEBT_FORM = new RegExp(String.raw`^debt: [^,]+, .+ — ${LEDGER_LINK}$`);
const DIVIDER = /^[-=~*#_/]{3,}/;
const CODE_ENDING = /[;{})]\s*$/;
const TYPE_AWARE = new Set(['project', 'projectService', 'programs']);
const DOC_TAG = /@\w+/g;
const ledgers = new Map();

function checkMaxLines({ analysis, report }) {
  for (const block of open(analysis)) {
    const limit = block.first.doc ? MAX_DOC : MAX_BLOCK;
    if (block.size > limit) report(locOf(block.first), { n: block.size, limit });
  }
}

function checkNarration({ analysis, report }) {
  for (const entry of openEntries(analysis)) {
    if (entry.content.some(({ text }) => NARRATION.test(untagged(text)))) report(locOf(entry));
  }
}

function parseSnippet(parser, text, options) {
  try {
    return parser.parseForESLint
      ? parser.parseForESLint(text, options).ast
      : parser.parse(text, options);
  } catch {
    return null;
  }
}

function isProseExpression(expression, text) {
  if (['Identifier', 'Literal'].includes(expression.type)) return true;
  if (expression.type === 'CallExpression')
    return /\s/.test(text.slice(expression.callee.range[1], expression.range[1])[0]);
  if (expression.type === 'NewExpression')
    return expression.arguments.length === 0 && !text.includes('(');
  if (expression.type === 'UnaryExpression')
    return (
      ['typeof', 'void'].includes(expression.operator) && expression.argument.type === 'Identifier'
    );
  if (expression.type === 'BinaryExpression') return expression.operator === 'in';
  return false;
}

function isProse(statement, text) {
  if (statement.type === 'ExpressionStatement')
    return isProseExpression(statement.expression, text);
  if (statement.type === 'BlockStatement')
    return statement.body.every((inner) => isProse(inner, text));
  return statement.type === 'LabeledStatement' || statement.type === 'EmptyStatement';
}

function looksLikeCode(text, parse) {
  if (!CODE_ENDING.test(text)) return false;
  return [text, `${text}}`, `{${text}`, `{${text}}`].some((candidate) => {
    const body = parse(candidate)?.body ?? [];
    return body.length > 0 && !body.some((statement) => isProse(statement, candidate));
  });
}

function snippetParser(context) {
  const { parser, ecmaVersion, sourceType, parserOptions = {} } = context.languageOptions;
  const plain = Object.fromEntries(
    Object.entries(parserOptions).filter(([key]) => !TYPE_AWARE.has(key)),
  );
  const options = {
    ecmaVersion,
    sourceType,
    ...plain,
    filePath: context.filename,
    range: true,
    loc: true,
  };
  return (text) => parseSnippet(parser, text, options);
}

function checkCommentedCode({ analysis, context, report }) {
  const parse = snippetParser(context);
  for (const entry of openEntries(analysis)) {
    for (const { line, text, example } of entry.content) {
      if (!example && looksLikeCode(text, parse)) report(lineLoc(line));
    }
  }
}

function checkTodo({ analysis, report }) {
  for (const block of open(analysis)) {
    if (!TODO.test(block.text) || LINK.test(block.text)) continue;
    report(locOf(block.entries.find((entry) => entry.content.some(({ text }) => TODO.test(text)))));
  }
}

function checkDensity({ analysis, report }) {
  const lines = analysis.blocks.flatMap((block) => block.content);
  const code = analysis.codeLines.length;
  const excess = lines.length - Math.floor((code * DENSITY_PERCENT) / 100);
  if (code < DENSITY_MIN_CODE || excess <= 0) return;
  const pct = Math.round((100 * lines.length) / code);
  for (const { line } of lines.slice(-excess)) report(lineLoc(line), { pct });
}

function restates(names, said) {
  const identifiers = identifierWords(names);
  const shared = [...said].filter((word) => identifiers.has(word)).length;
  return shared / said.size >= RESTATE_RATIO;
}

function checkRestates({ analysis, report }) {
  for (const block of open(analysis)) {
    const said = words(untagged(block.text));
    const skip =
      block.first.jsdoc ||
      block.size > MAX_BLOCK ||
      said.size < RESTATE_MIN_WORDS ||
      DIVIDER.test(block.text);
    const names = analysis.names.get(nextCodeLine(analysis.codeLines, block)) ?? [];
    if (!skip && restates(names, said)) report(locOf(block.first));
  }
}

function checkDocOnInternal({ analysis, report }) {
  for (const block of open(analysis)) {
    if (block.first.jsdoc && !block.first.doc) report(locOf(block.first));
  }
}

function checkSignatureRestates({ analysis, report }) {
  for (const block of open(analysis)) {
    if (!block.signature || DIVIDER.test(block.text)) continue;
    const said = words(untagged(block.text.replace(DOC_TAG, '')));
    if (said.size > 0 && restates(block.signature, said)) report(locOf(block.first));
  }
}

function checkNeedsTag({ analysis, report }) {
  for (const block of open(analysis)) {
    const { body, doc, inFunction } = block.first;
    const tagged = TAGS.some((tag) => body.startsWith(tag)) || PONYTAIL.test(body);
    if (inFunction && !doc && !tagged) report(locOf(block.first));
  }
}

function checkPonytail({ analysis, report }) {
  for (const entry of openEntries(analysis)) {
    if (PONYTAIL.test(entry.body)) report(locOf(entry));
  }
}

const slugify = (text) =>
  text
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-|-$/g, '');

function ledgerSlugs(path) {
  const mtime = statSync(path).mtimeMs;
  if (ledgers.get(path)?.mtime !== mtime) {
    const slugs = new Set();
    let inRows = false;
    let fenced = false;
    for (const line of readFileSync(path, 'utf8').split(/\r?\n/)) {
      if (line.startsWith('```')) fenced = !fenced;
      else if (fenced) continue;
      else if (line.startsWith('## ')) inRows = line.slice(3).trim() === 'Rows';
      else if (inRows && line.startsWith('### ')) slugs.add(slugify(line.slice(4)));
    }
    ledgers.set(path, { mtime, slugs });
  }
  return ledgers.get(path).slugs;
}

function debtProblem(block, { repoName, ledger }) {
  if (block.size > 1) return `debt: spans ${block.size} lines.`;
  const match = DEBT_FORM.exec(block.first.body);
  if (!match) return 'debt: needs a ceiling, a trigger and a ledger link.';
  if (repoName && match[2] !== repoName)
    return `debt: points to ${match[2]}'s ledger, not ${repoName}'s.`;
  if (ledger && !ledgerSlugs(ledger).has(match[3]))
    return `#${match[3]} is not a heading in ${ledger}.`;
  return null;
}

function checkDebt({ analysis, context, options, report }) {
  const path = options.ledgerPath ? resolve(context.cwd, options.ledgerPath) : null;
  const ledger = path && existsSync(path) ? path : null;
  for (const block of open(analysis)) {
    if (!block.first.body.startsWith('debt:')) continue;
    const problem = debtProblem(block, { repoName: options.repoName, ledger });
    if (problem) report(locOf(block.first), { problem });
  }
}

function checkAllow({ analysis, report }) {
  for (const entry of analysis.blocks.flatMap((block) => block.entries)) {
    const match = ALLOW.exec(entry.content.map((part) => part.text).join(' '));
    if (match && match[1].trim().length < ALLOW_MIN_REASON) report(locOf(entry));
  }
}

export const checks = {
  'max-lines': checkMaxLines,
  'no-narration': checkNarration,
  'no-commented-code': checkCommentedCode,
  'todo-needs-link': checkTodo,
  density: checkDensity,
  'restates-code': checkRestates,
  'doc-on-internal': checkDocOnInternal,
  'doc-restates-signature': checkSignatureRestates,
  'needs-tag': checkNeedsTag,
  'no-ponytail': checkPonytail,
  'debt-needs-link': checkDebt,
  'allow-needs-reason': checkAllow,
};
