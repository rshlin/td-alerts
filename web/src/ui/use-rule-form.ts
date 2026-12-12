import { useEffect, useRef, useState } from 'react';

import { createFormSession, type FormSession, type FormStart } from '../desk/form-session';
import type { DeskStore } from '../desk/store';
import type { RuleInput } from '../domain/types';

interface OpenForm {
  key: number;
  session: FormSession;
  // It was closed unfinished before.
  kept: boolean;
}

const MADE = 'Rule created. It is being watched.';
const NOT_CONFIRMED = 'The rule was not confirmed. Open New rule to see what you entered.';

const rowOf = (id: string) =>
  document.querySelector<HTMLElement>(`[data-rule="${CSS.escape(id)}"]`);

export interface RuleFormControl {
  form: OpenForm | null;
  open: (example?: RuleInput) => void;
  close: () => void;
  startOver: () => void;
}

interface Outcomes {
  onMade: (id: string) => void;
  onFailed: () => void;
}

function follow(session: FormSession, { onMade, onFailed }: Outcomes) {
  let sending = false;
  const stop = session.subscribe(() => {
    const now = session.getSnapshot();
    const answered = sending && !now.sending;
    sending = now.sending;
    if (now.done !== null) {
      stop();
      onMade(now.done);
    } else if (answered) onFailed();
  });
}

/** The one rule form: opened, closed with its draft kept, and followed until its rule is made. */
export function useRuleForm(store: DeskStore, say: (message: string) => void, onMade: () => void) {
  const [form, setForm] = useState<OpenForm | null>(null);
  const [made, setMade] = useState<string | null>(null);
  const shown = useRef<FormSession | null>(null);
  const draft = useRef<FormSession | null>(null);
  const opened = useRef(0);

  // why: an effect runs after the closed drawer has given the focus back
  useEffect(() => {
    if (made !== null) rowOf(made)?.focus({ preventScroll: true });
  }, [made]);

  function show(session: FormSession | null, kept = false) {
    shown.current = session;
    opened.current += 1;
    setForm(session && { key: opened.current, session, kept });
  }

  function finish(session: FormSession, id: string) {
    if (draft.current === session) draft.current = null;
    if (shown.current === session) {
      show(null);
      onMade();
      setMade(id);
    }
    session.dispose();
    say(MADE);
  }

  function create(start?: FormStart) {
    const session = createFormSession(store, start);
    follow(session, {
      onMade: (id) => finish(session, id),
      onFailed: () => {
        if (shown.current === session) return;
        draft.current = session;
        say(NOT_CONFIRMED);
      },
    });
    return session;
  }

  function open(example?: RuleInput) {
    const kept = example ? null : draft.current;
    if (kept) draft.current = null;
    show(kept ?? create(example && { rule: example, example: true }), kept !== null);
  }

  function close() {
    const session = shown.current;
    // why: leaving the symbol field accepts what was typed there
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    show(null);
    if (!session) return;
    const { sending, failed } = session.getSnapshot();
    if (session.isDirty()) draft.current = session;
    else if (!sending && !failed) session.dispose();
  }

  function startOver() {
    shown.current?.dispose();
    show(create());
  }

  return { form, open, close, startOver };
}
