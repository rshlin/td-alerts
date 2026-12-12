import { buildRule, sidesOf, toOperand, type FormModel, type Row, type Side } from './form';
import { classOf, pace } from './rule-class';
import { operandText, operatorText } from './rule-text';

const SURPRISE = 'earnings.earnings.0.surprise_prc';

// A side still being typed reads as "…".
const sideText = (s: Side) =>
  s.kind === 'field' && !s.field ? '…' : operandText(toOperand(s)).replaceAll('NaN', '…');

const rowText = ({ left, op, right }: Row) =>
  `${sideText(left)} ${operatorText(op)} ${sideText(right)}`;

const classOfForm = (model: FormModel) => classOf(buildRule(model).condition);

export function sentence(model: FormModel): string {
  const cls = classOfForm(model);
  const words = model.rows.map(rowText).join(model.join === 'all' ? ' and ' : ' or ');
  const tail = cls === 'mixed' ? '' : `, ${pace(cls)}.`;
  return `${model.symbols.join(', ') || '…'} ${words}${tail}`;
}

function firstFiring(holds: boolean, crossings: number, daily: boolean) {
  if (holds)
    return daily
      ? 'If this is already true on the latest candle, it fires right after you create it.'
      : 'If this is already true, it fires on the next tick.';
  return daily && crossings
    ? 'If it crossed on the latest closed candle, it fires right after you create it.'
    : '';
}

function crossingsTogether(crossings: number, daily: boolean) {
  const which = crossings > 2 ? 'All' : 'Both';
  return `${which} crossings must happen on the same ${daily ? 'daily candle' : 'tick'}. For one of them “is above” or “is below” is usually what you want.`;
}

const candleUsed = (sides: Side[]) =>
  sides.some((s) => s.kind === 'price')
    ? 'Price means the close of the latest closed daily candle. Today’s open candle is not used.'
    : 'Today’s open candle is not used.';

function ruleRemarks({ rows, join }: FormModel, daily: boolean) {
  const sides = sidesOf(rows);
  const crossings = rows.filter((row) => row.op.startsWith('crosses')).length;
  // why: without a needed crossing the condition may be true from the start
  const holds = join === 'any' ? crossings < rows.length : !crossings;
  return [
    firstFiring(holds, crossings, daily),
    crossings > 1 && join === 'all' ? crossingsTogether(crossings, daily) : '',
    daily ? candleUsed(sides) : '',
    sides.some((s) => s.kind === 'field' && s.field === SURPRISE)
      ? 'It does not report every release: if the next report also passes the threshold, there is no second alert.'
      : '',
  ];
}

export function formRemarks(model: FormModel): string[] {
  const cls = classOfForm(model);
  return [
    ...(cls === 'mixed' ? [] : ruleRemarks(model, cls === 'daily')),
    model.symbols.length > 1 ? 'Each symbol is watched and fires on its own.' : '',
  ].filter(Boolean);
}
