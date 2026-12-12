import type { ComponentProps } from 'react';

import type { FormErrors } from '../domain/form';

const errorId = (at: string) => `td-err-${at.replaceAll('.', '-')}`;

/** What ties an input to the error told for its place in the form. */
export const errorProps = (errors: FormErrors, at: string) =>
  errors[at] ? { 'aria-invalid': true, 'aria-describedby': errorId(at) } : {};

export const FieldError = ({ errors, at }: { errors: FormErrors; at: string }) =>
  errors[at] && (
    <span className="field-hint td-bad" id={errorId(at)}>
      {errors[at]}
    </span>
  );

interface TextFieldProps extends Omit<ComponentProps<'input'>, 'onChange'> {
  label: string;
  at: string;
  errors: FormErrors;
  onText: (text: string) => void;
}

export const TextField = ({ label, at, errors, onText, ...rest }: TextFieldProps) => (
  <input
    className="input"
    aria-label={label}
    onChange={(e) => onText(e.target.value)}
    {...errorProps(errors, at)}
    {...rest}
  />
);

interface SelectProps<T extends string> extends Omit<ComponentProps<'select'>, 'onChange'> {
  label: string;
  options: [value: T, text: string][];
  onPick: (value: T) => void;
}

export const Select = <T extends string>({
  label,
  options,
  onPick,
  className = '',
  ...rest
}: SelectProps<T>) => (
  <select
    className={`input ${className}`.trim()}
    aria-label={label}
    onChange={(e) => onPick(e.target.value as T)}
    {...rest}
  >
    {options.map(([value, text]) => (
      <option key={value} value={value}>
        {text}
      </option>
    ))}
  </select>
);
