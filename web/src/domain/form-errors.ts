import { PARAM_TEXT } from './catalog';
import type { FormErrors, FormModel, Row } from './form';

const PLACE =
  /^(symbols|name|condition)(?:\.(?:all|any)\[(\d+)\])?(?:\.(left|op|right))?(?:\.indicator\.(\w+))?[^:]*:\s*(.+)$/s;

interface Place {
  index: string;
  part: string;
  param: string;
  reason: string;
}

function hasParam(row: Row, part: string, param: string) {
  if (part === 'op') return false;
  const side = part === 'right' ? row.right : row.left;
  return side.kind === 'indicator' && Object.hasOwn(side.params, param);
}

function rowErrors(row: Row, { index, part, param, reason }: Place): FormErrors {
  const at = `${Number(index)}.${part}`;
  return hasParam(row, part, param)
    ? { [`${at}.${param}`]: `${PARAM_TEXT[param] ?? param}: ${reason}` }
    : { [at]: reason };
}

/** The engine names the place, as in "condition.all[1].right: missing". */
export function placeEngineError(
  message: string,
  model: FormModel,
): { errors: FormErrors } | { failed: string } {
  const [, root, index = '0', part = 'left', param = '', reason = ''] = PLACE.exec(message) ?? [];
  if (root && root !== 'condition') return { errors: { [root]: reason } };
  const row = model.rows[Number(index)];
  if (!root || !row) return { failed: `The engine refused the rule: ${message}` };
  return { errors: rowErrors(row, { index, part, param, reason }) };
}
