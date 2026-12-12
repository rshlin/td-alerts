import { useEffect, useRef, useState, useSyncExternalStore, type SubmitEvent } from 'react';
import { flushSync } from 'react-dom';

import type { FormSession, FormSnapshot } from '../desk/form-session';
import { addRow, isMixed, removeRow, type FormModel } from '../domain/form';
import { ConditionField } from './ConditionField';
import { FieldError, TextField } from './fields';
import { Button, LinkButton, Segmented } from './parts';
import { RuleReads } from './RuleReads';
import { SymbolField } from './SymbolField';

const JOINS: [FormModel['join'], string][] = [
  ['all', 'All of these'],
  ['any', 'Any of these'],
];

interface ConditionsProps {
  session: FormSession;
  form: FormSnapshot;
  onFocusAdd: () => void;
  addRef: React.RefObject<HTMLButtonElement | null>;
}

function Conditions({ session, form, onFocusAdd, addRef }: ConditionsProps) {
  const { rows, join } = form.model;
  const list = useRef<HTMLDivElement>(null);
  const many = rows.length > 1;

  function add() {
    flushSync(() => session.edit(addRow));
    list.current?.querySelector<HTMLElement>('.td-cond:last-child select')?.focus();
  }

  function remove(index: number) {
    session.edit((model) => removeRow(model, index));
    onFocusAdd();
  }

  return (
    <div className="field">
      <div className="td-line">
        {many ? 'Fires when' : 'Condition'}
        {many && (
          <Segmented
            label="How the conditions combine"
            options={JOINS}
            value={join}
            onChange={(next) => session.edit((model) => ({ ...model, join: next }))}
          />
        )}
      </div>
      <div ref={list} className="cells">
        {rows.map((row, index) => (
          <ConditionField
            key={index}
            session={session}
            form={form}
            index={index}
            row={row}
            onRemove={many ? () => remove(index) : undefined}
          />
        ))}
      </div>
      <div>
        <LinkButton ref={addRef} onClick={add}>
          + Add condition
        </LinkButton>
      </div>
    </div>
  );
}

interface RuleFormProps {
  session: FormSession;
  onStartOver?: () => void;
}

export function RuleForm({ session, onStartOver }: RuleFormProps) {
  const form = useSyncExternalStore(session.subscribe, session.getSnapshot);
  const [answers, setAnswers] = useState(0);
  const fields = useRef<HTMLFormElement>(null);
  const create = useRef<HTMLButtonElement>(null);
  const addLink = useRef<HTMLButtonElement>(null);
  const { model, errors, sending } = form;
  const focusAdd = () => addLink.current?.focus();

  useEffect(() => {
    if (!answers) return;
    const wrong = fields.current?.querySelector<HTMLElement>('input[aria-invalid=true]');
    (wrong ?? create.current)?.focus();
  }, [answers]);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    await session.submit();
    setAnswers((count) => count + 1);
  }

  return (
    <>
      <form
        ref={fields}
        id="td-form"
        className="td-form"
        noValidate
        inert={sending}
        onSubmit={(e) => void submit(e)}
      >
        <div className="td-line">
          <h2 className="page-title">New rule</h2>
          {onStartOver && <LinkButton onClick={onStartOver}>Start over</LinkButton>}
        </div>
        <SymbolField session={session} form={form} />
        <Conditions session={session} form={form} onFocusAdd={focusAdd} addRef={addLink} />
        <label className="field">
          <span>
            Name <span className="td-dim">optional</span>
          </span>
          <TextField
            label="Name"
            at="name"
            errors={errors}
            value={model.name}
            onText={(name) => session.edit((was) => ({ ...was, name }), 'name')}
          />
          <FieldError errors={errors} at="name" />
        </label>
      </form>
      <aside className="td-reads">
        <RuleReads session={session} form={form} onFixed={focusAdd} />
        <div className="td-actions">
          <Button
            ref={create}
            type="submit"
            form="td-form"
            look="btn-primary"
            disabled={sending || isMixed(model)}
          >
            {sending ? 'Creating…' : 'Create rule'}
          </Button>
        </div>
      </aside>
    </>
  );
}
