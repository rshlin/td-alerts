// Reads a file's comments once per lint run and groups them into blocks the comment rules judge.
export const ALLOW_MIN_REASON = 10;
export const ALLOW = /lint-allow-comment\b:?(.*)/;

const STEM_MIN_LENGTH = 3;
const DECLARATIONS = new Set([
  'ExportNamedDeclaration',
  'ExportDefaultDeclaration',
  'FunctionDeclaration',
  'TSDeclareFunction',
  'ClassDeclaration',
  'VariableDeclaration',
  'TSInterfaceDeclaration',
  'TSTypeAliasDeclaration',
  'TSEnumDeclaration',
  'TSEnumMember',
  'TSModuleDeclaration',
  'MethodDefinition',
  'TSAbstractMethodDefinition',
  'PropertyDefinition',
  'TSAbstractPropertyDefinition',
  'TSPropertySignature',
  'TSMethodSignature',
]);
const DIRECTIVE = /^(?:eslint\b|eslint-|@ts-|prettier-ignore|istanbul |c8 |v8 |\/\s*<reference)/;
const BLOCK_DIRECTIVE = /^(?:globals?|exported)\s/;
const TAG = /^(?:why|invariant|trap|see|debt):/;
const LICENCE = /SPDX-License-Identifier|Copyright/i;
const STOP_WORDS = new Set(
  'a an and are as at be by for from if in into is it its of on or so that the then this to we with'.split(
    ' ',
  ),
);
const FUNCTIONS = new Set(['FunctionDeclaration', 'FunctionExpression', 'ArrowFunctionExpression']);
const EXPORTS = new Set(['ExportNamedDeclaration', 'ExportDefaultDeclaration']);
const MEMBER_BODIES = new Set([
  'ClassBody',
  'TSInterfaceBody',
  'TSTypeLiteral',
  'TSEnumBody',
  'TSEnumDeclaration',
]);

const analyses = new WeakMap();

export function analyze(sourceCode) {
  if (!analyses.has(sourceCode)) analyses.set(sourceCode, buildAnalysis(sourceCode));
  return analyses.get(sourceCode);
}

function buildAnalysis(sourceCode) {
  const all = sourceCode.getAllComments().map((comment) => entryOf(comment, sourceCode));
  const entries = all.filter((entry) => !isExempt(entry));
  const blocks = blocksOf(entries, sourceCode);
  const codeStart = sourceCode.ast.tokens[0]?.range[0] ?? Infinity;
  const leading = blocks[0] && blocks[0].last.comment.range[1] <= codeStart;
  return {
    blocks: leading && LICENCE.test(blocks[0].text) ? blocks.slice(1) : blocks,
    directives: all.filter(isDirective).map(directiveReason),
    ...tokenLines(sourceCode.ast.tokens),
  };
}

function tokenLines(tokens) {
  const codeLines = new Set();
  const names = new Map();
  for (const { type, value, loc } of tokens) {
    for (let line = loc.start.line; line <= loc.end.line; line++) codeLines.add(line);
    if (type !== 'Identifier' && type !== 'JSXIdentifier') continue;
    names.set(loc.start.line, [...(names.get(loc.start.line) ?? []), value]);
  }
  return { codeLines: [...codeLines].sort((a, b) => a - b), names };
}

function contentOf(comment) {
  if (comment.type !== 'Block')
    return [{ line: comment.loc.start.line, text: comment.value.trim() }];
  let example = false;
  return comment.value
    .split(/\r?\n/)
    .map((raw, offset) => {
      const text = raw.replace(/^\s*\*+/, '').trim();
      if (text.startsWith('@')) example = text.startsWith('@example');
      else if (text.startsWith('```')) example = !example;
      return {
        line: comment.loc.start.line + offset,
        text,
        example: example || text.startsWith('```'),
      };
    })
    .filter(({ text }) => text !== '');
}

function entryOf(comment, sourceCode) {
  const content = contentOf(comment);
  const before = sourceCode.lines[comment.loc.start.line - 1].slice(0, comment.loc.start.column);
  const jsdoc = comment.type === 'Block' && comment.value.startsWith('*');
  return {
    comment,
    content,
    body: content[0]?.text ?? '',
    standalone: before.trim() === '',
    jsdoc,
    doc: jsdoc && isDocTarget(comment, sourceCode),
    inFunction: inFunctionBody(comment, sourceCode),
  };
}

function isDocTarget(comment, sourceCode) {
  const target = sourceCode.getTokenAfter(comment);
  if (target?.loc.start.line !== comment.loc.end.line + 1) return false;
  if (target.value === 'export') return true;
  if (target.value === '@') return isExported(decoratedAt(sourceCode, target.range[0]));
  const node = sourceCode.getNodeByRangeIndex(comment.range[0]);
  return MEMBER_BODIES.has(node?.type) && isExported(node);
}

function isExported(node) {
  for (let ancestor = node; ancestor; ancestor = ancestor.parent) {
    if (EXPORTS.has(ancestor.type)) return true;
    if (FUNCTIONS.has(ancestor.type)) return false;
  }
  return false;
}

function inFunctionBody(comment, sourceCode) {
  for (let node = sourceCode.getNodeByRangeIndex(comment.range[0]); node; node = node.parent) {
    const body = FUNCTIONS.has(node.type) ? node.body.range : null;
    if (body && body[0] <= comment.range[0] && comment.range[1] <= body[1]) return true;
  }
  return false;
}

function isDirective({ comment }) {
  const value = comment.value.trim();
  return (
    comment.type !== 'Shebang' &&
    (DIRECTIVE.test(value) || (comment.type === 'Block' && BLOCK_DIRECTIVE.test(value)))
  );
}

function isExempt(entry) {
  const { comment } = entry;
  if (comment.type === 'Shebang' || isDirective(entry)) return true;
  return comment.type === 'Block' && comment.value.startsWith('!');
}

function directiveReason({ comment }) {
  const value = comment.value.trim();
  const reason = value.startsWith('eslint')
    ? (value.split(/\s--\s/)[1] ?? '')
    : value.replace(/^\S+/, '');
  return { comment, text: reason.trim() };
}

// why: a decorator before `export` lies outside the export's range, so no range lookup finds it.
function decoratedAt(sourceCode, index) {
  const stack = [sourceCode.ast];
  while (stack.length > 0) {
    const node = stack.pop();
    if (node.type === 'Decorator' && node.range[0] === index) return node.parent;
    const children = (sourceCode.visitorKeys[node.type] ?? []).flatMap((key) => node[key] ?? []);
    stack.push(...children.filter((child) => child?.type));
  }
  return null;
}

function outermostAt(sourceCode, token) {
  let node =
    token.value === '@'
      ? decoratedAt(sourceCode, token.range[0])
      : sourceCode.getNodeByRangeIndex(token.range[0]);
  while (node?.parent && node.parent.type !== 'Program' && node.parent.range[0] === token.range[0])
    node = node.parent;
  return node;
}

const variableSignatureEnd = (node) => {
  const { init } = node.declarations.at(-1);
  if (!init) return node.range[1];
  return FUNCTIONS.has(init.type) ? init.body.range[0] : init.range[0];
};

const SIGNATURE_ENDS = {
  ExportNamedDeclaration: (node) =>
    node.declaration ? signatureEnd(node.declaration) : node.range[1],
  ExportDefaultDeclaration: (node) => signatureEnd(node.declaration),
  VariableDeclaration: variableSignatureEnd,
  MethodDefinition: (node) => node.value.body?.range[0] ?? node.range[1],
  PropertyDefinition: (node) => node.value?.range[0] ?? node.range[1],
};

function signatureEnd(node) {
  const end = SIGNATURE_ENDS[node.type];
  if (end) return end(node);
  return node.body?.range && node.type !== 'TSModuleDeclaration'
    ? node.body.range[0]
    : node.range[1];
}

function declarationNames(block, sourceCode) {
  const { comment, standalone } = block.last;
  const target = sourceCode.getTokenAfter(comment, { includeComments: true });
  if (!standalone || target?.loc.start.line !== comment.loc.end.line + 1) return null;
  if (target.type === 'Block' || target.type === 'Line') return null;
  const node = outermostAt(sourceCode, target);
  if (!DECLARATIONS.has(node?.type)) return null;
  const end = signatureEnd(node);
  return sourceCode
    .getTokens(node)
    .filter(({ type, range }) => range[1] <= end && /Identifier$/.test(type))
    .map(({ value }) => value);
}

function joinsBlock(last, entry) {
  const lineComments = last.comment.type === 'Line' && entry.comment.type === 'Line';
  const adjacent = entry.comment.loc.start.line === last.comment.loc.start.line + 1;
  return lineComments && last.standalone && entry.standalone && adjacent;
}

function blocksOf(entries, sourceCode) {
  const groups = [];
  for (const entry of entries) {
    const group = groups.at(-1);
    if (group && joinsBlock(group.at(-1), entry)) group.push(entry);
    else groups.push([entry]);
  }
  return groups.map((group) => {
    const content = group.flatMap((entry) => entry.content);
    const text = content.map((part) => part.text).join(' ');
    const allow = ALLOW.exec(text);
    const suppressed = Boolean(allow && allow[1].trim().length >= ALLOW_MIN_REASON);
    const block = {
      entries: group,
      first: group[0],
      last: group.at(-1),
      content,
      size: content.length,
      text,
      suppressed,
    };
    return { ...block, signature: declarationNames(block, sourceCode) };
  });
}

const stem = (word) =>
  word.length > STEM_MIN_LENGTH && word.endsWith('s') && !word.endsWith('ss')
    ? word.slice(0, -1)
    : word;

export function words(text) {
  return new Set(
    (text.toLowerCase().match(/[a-z]+/g) ?? []).filter((word) => !STOP_WORDS.has(word)).map(stem),
  );
}

export function identifierWords(names) {
  const spaced = names
    .join(' ')
    .replace(/([a-z0-9])([A-Z])/g, '$1 $2')
    .replaceAll('_', ' ');
  return new Set((spaced.toLowerCase().match(/[a-z]+/g) ?? []).map(stem));
}

export function nextCodeLine(codeLines, block) {
  const { comment, standalone } = block.last;
  return standalone
    ? codeLines.find((line) => line > comment.loc.end.line)
    : codeLines.find((line) => line >= comment.loc.start.line);
}

export const open = (analysis) => analysis.blocks.filter((block) => !block.suppressed);
export const openEntries = (analysis) => open(analysis).flatMap((block) => block.entries);
export const locOf = (entry) => entry.comment.loc;
export const lineLoc = (line) => ({ start: { line, column: 0 }, end: { line, column: 0 } });
export const untagged = (text) => text.replace(TAG, '').trim();
