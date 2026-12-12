import type { FormSession, FormSnapshot } from '../desk/form-session';
import { FIELDS, INDICATORS, INTERVALS, PARAM_TEXT, indicatorSpec } from '../domain/catalog';
import {
  blankIndicator,
  changeKind,
  changeRow,
  operatorsFor,
  type FormErrors,
  type Row,
  type Side,
  type SideKind,
  type SideName,
} from '../domain/form';
import { FieldError, Select, TextField } from './fields';
import { Icon } from './icons';

const TITLES = Object.entries(INDICATORS).map(([name, { title }]): [string, string] => [
  name,
  title,
]);
const PATHS: [string, string][] = [...FIELDS, ['', 'Other, by path…']];

function kindsFor(side: SideName, { left }: Row): [SideKind, string][] {
  const isLeft = side === 'left';
  return [
    ...(isLeft ? [] : [['value', 'Number'] satisfies [SideKind, string]]),
    ...(isLeft || left.kind !== 'price' ? [['price', 'Price'] satisfies [SideKind, string]] : []),
    ['indicator', 'Indicator'],
    ['field', 'Fundamental'],
  ];
}

interface PartProps<S extends Side> {
  at: string;
  value: S;
  errors: FormErrors;
  // `key` is the place the change is about; without it no error goes.
  onChange: (next: Side, key?: string) => void;
}

function IndicatorPart({ at, value, errors, onChange }: PartProps<Side & { kind: 'indicator' }>) {
  const lines = indicatorSpec(value.name)?.lines;
  return (
    <>
      <Select
        label="Indicator"
        options={TITLES}
        value={value.name}
        onPick={(name) => onChange(blankIndicator(name, value.interval), at)}
      />
      <Select
        label="Interval"
        options={INTERVALS}
        value={value.interval}
        onPick={(interval) => onChange({ ...value, interval }, at)}
      />
      {Object.entries(value.params).map(([param, text]) => (
        <label key={param} className="td-param">
          <span>{PARAM_TEXT[param] ?? param}</span>
          <TextField
            label={PARAM_TEXT[param] ?? param}
            at={`${at}.${param}`}
            errors={errors}
            inputMode="decimal"
            value={text}
            onText={(next) =>
              onChange({ ...value, params: { ...value.params, [param]: next } }, `${at}.${param}`)
            }
          />
        </label>
      ))}
      {lines && (
        <Select
          label="Line"
          options={lines}
          value={value.output}
          onPick={(output) => onChange({ ...value, output })}
        />
      )}
    </>
  );
}

function FundamentalPart({ at, value, errors, onChange }: PartProps<Side & { kind: 'field' }>) {
  return (
    <>
      <Select
        label="Fundamental"
        className="td-grow"
        options={PATHS}
        value={value.custom ? '' : value.field}
        onPick={(field) => onChange({ kind: 'field', field, custom: !field }, at)}
      />
      {value.custom && (
        <>
          <TextField
            label="Path"
            className="input td-full num"
            at={at}
            errors={errors}
            placeholder="income_statement.income_statement.1.sales"
            value={value.field}
            onText={(field) => onChange({ ...value, field }, at)}
          />
          <span className="field-hint td-full">
            A path that does not exist is not an error: the comparison is just never true.
          </span>
        </>
      )}
    </>
  );
}

interface ConditionFieldProps {
  session: FormSession;
  form: FormSnapshot;
  index: number;
  row: Row;
}

function SideField({ session, form, index, row, side }: ConditionFieldProps & { side: SideName }) {
  const { errors } = form;
  const value = row[side];
  const at = `${index}.${side}`;
  const isLeft = side === 'left';
  const change = (next: Side, key?: string) =>
    session.edit((model) => changeRow(model, index, { [side]: next }), key);
  const places = [
    at,
    ...(value.kind === 'indicator' ? Object.keys(value.params).map((key) => `${at}.${key}`) : []),
  ];
  return (
    <div className="td-side">
      <Select
        label={isLeft ? 'What to watch' : 'Compare with'}
        data-autofocus={(isLeft && index === 0) || undefined}
        options={kindsFor(side, row)}
        value={value.kind}
        onPick={(kind) => session.edit((model) => changeKind(model, index, side, kind), at)}
      />
      {value.kind === 'value' && (
        <TextField
          label="Number"
          at={at}
          errors={errors}
          inputMode="decimal"
          placeholder={row.left.kind === 'price' ? '1.085' : ''}
          value={value.value}
          onText={(text) => change({ kind: 'value', value: text }, at)}
        />
      )}
      {value.kind === 'indicator' && (
        <IndicatorPart at={at} value={value} errors={errors} onChange={change} />
      )}
      {value.kind === 'field' && (
        <FundamentalPart at={at} value={value} errors={errors} onChange={change} />
      )}
      {isLeft && (
        <Select
          label="Comparison"
          className="td-op"
          options={operatorsFor(row)}
          value={row.op}
          onPick={(op) => session.edit((model) => changeRow(model, index, { op }), `${index}.op`)}
        />
      )}
      {places
        .filter((place) => errors[place])
        .map((place) => (
          <div key={place} className="td-full">
            <FieldError errors={errors} at={place} />
          </div>
        ))}
    </div>
  );
}

export function ConditionField({
  onRemove,
  ...props
}: ConditionFieldProps & { onRemove?: () => void }) {
  const title = `condition ${props.index + 1}`;
  return (
    <fieldset className="cell td-cond">
      <legend className="td-sr">{`Condition ${props.index + 1}`}</legend>
      <SideField {...props} side="left" />
      <FieldError errors={props.form.errors} at={`${props.index}.op`} />
      <SideField {...props} side="right" />
      {onRemove && (
        <button type="button" className="td-drop" aria-label={`Remove ${title}`} onClick={onRemove}>
          <Icon name="trash" />
        </button>
      )}
    </fieldset>
  );
}
