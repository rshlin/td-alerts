import { useRef, useState } from 'react';
import { flushSync } from 'react-dom';

import type { DeskStore } from '../desk/store';
import { titleOf } from '../domain/rule-text';
import type { Rule } from '../domain/types';
import { Button, Note } from './parts';
import { useFocusTrap } from './use-focus-trap';

const YES = { ask: 'Delete rule', deleting: 'Deleting…', kept: 'Try again', unknown: 'Try again' };

const NOTES = {
  kept: 'The rule was not deleted and is still watching.',
  unknown: 'The engine does not answer, so it is not known yet whether the rule was deleted.',
};

interface DeleteDialogProps {
  store: DeskStore;
  rule: Rule;
  // The delete had no answer, and the rules were not read since.
  unsure: boolean;
  onKeep: () => void;
  onDeleted: () => void;
}

export function DeleteDialog({ store, rule, unsure, onKeep, onDeleted }: DeleteDialogProps) {
  const [step, setStep] = useState<keyof typeof YES>('ask');
  const box = useRef<HTMLElement>(null);
  const yes = useRef<HTMLButtonElement>(null);
  const deleting = step === 'deleting';
  const noted = step === 'unknown' && !unsure ? 'kept' : step;

  useFocusTrap(box, true, () => {
    if (!deleting) onKeep();
  });

  async function remove() {
    setStep('deleting');
    const removed = await store.remove(rule.rule_id);
    if (removed === 'deleted') onDeleted();
    if (removed !== 'kept' && removed !== 'unknown') return;
    flushSync(() => setStep(removed));
    yes.current?.focus();
  }

  return (
    <div className="td-ask">
      <section
        ref={box}
        className="td-dialog"
        role="alertdialog"
        aria-modal="true"
        aria-label="Delete rule"
        tabIndex={-1}
      >
        <h2 className="page-title">{`Delete “${titleOf(rule)}”?`}</h2>
        <p>It stops firing. Its past alerts stay. This cannot be undone.</p>
        <div>
          {(noted === 'kept' || noted === 'unknown') && <Note tone="warning">{NOTES[noted]}</Note>}
        </div>
        <div className="td-actions">
          <Button data-autofocus disabled={deleting} onClick={onKeep}>
            Keep it
          </Button>
          <Button ref={yes} look="btn-danger" disabled={deleting} onClick={() => void remove()}>
            {YES[step]}
          </Button>
        </div>
      </section>
    </div>
  );
}
