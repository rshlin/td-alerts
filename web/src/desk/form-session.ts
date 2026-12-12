import { isListed } from '../domain/catalog';
import {
  blankForm,
  buildRule,
  checkForm,
  fromRule,
  isMixed,
  type FormErrors,
  type FormModel,
} from '../domain/form';
import { placeEngineError } from '../domain/form-errors';
import type { RuleInput } from '../domain/types';
import { sameRule } from './pending';
import type { Created, DeskStore, Pending } from './store';

export interface FormSnapshot {
  model: FormModel;
  errors: FormErrors;
  tried: boolean;
  sending: boolean;
  failed: string;
  /** The id of the rule, once it is made. */
  done: string | null;
}

export interface FormSession {
  subscribe(fn: () => void): () => void;
  getSnapshot(): FormSnapshot;
  /** `key` names the place the change is about. With `later` a press holds the notification, not the change. */
  edit(change: (model: FormModel) => FormModel, key?: string, later?: boolean): void;
  isDirty(): boolean;
  /** A create is out, or got no answer and may have made its rule. */
  isUnanswered(): boolean;
  submit(): Promise<void>;
  dispose(): void;
}

export interface FormStart {
  rule: RuleInput;
  example?: boolean;
}

// How long the note about a symbol we do not list is on show before Create goes through.
const NOTE_MS = 800;

const CHECK_SYMBOL =
  'Check the symbol first: it is not in our short list. If it is right, press Create rule again.';
const EARLIER =
  'The rule you sent before was created after all and is being watched. What you see here is a changed version; creating it makes a second rule.';
const MISSING =
  'The engine did not answer, and the rule is not in your list yet. This page keeps checking; if it does not appear, try again.';
const UNKNOWN =
  'The engine does not answer, so it is not known yet whether the rule was created. This page checks as soon as the engine is back.';

const contentOf = ({ symbols, join, rows }: FormModel) => JSON.stringify([symbols, join, rows]);

const isBlank = ({ symbols, name, rows }: FormModel) =>
  !symbols.length && !name.trim() && JSON.stringify(rows) === JSON.stringify(blankForm().rows);

const addsUnlisted = (was: FormModel, next: FormModel) =>
  next.symbols.some((symbol) => !isListed(symbol) && !was.symbols.includes(symbol));

function errorsAfter(errors: FormErrors, was: FormModel, next: FormModel, key?: string) {
  // why: the rows below a removed one move up, and the keys name rows by number
  if (next.rows.length < was.rows.length) return {};
  const left = Object.entries(errors).filter(([at]) => at !== key && !at.startsWith(`${key}.`));
  const kept = Object.fromEntries(left);
  // why: EVAL: symbols are wrong only beside a daily side
  if (key !== undefined && /^\d/.test(key) && !checkForm(next).symbols) delete kept.symbols;
  return kept;
}

function outcome(result: Created, model: FormModel): Partial<FormSnapshot> {
  switch (result.kind) {
    case 'created':
      return { done: result.id };
    case 'earlier':
      return { failed: EARLIER };
    case 'refused':
      return placeEngineError(result.message, model);
    case 'failed':
      return {
        failed: `The engine could not create the rule: ${result.message}. Nothing you entered is lost; try again.`,
      };
    case 'missing':
      return { failed: MISSING };
    case 'unknown':
      return { failed: UNKNOWN };
    case 'stale':
      return {};
  }
}

const startOf = (rule?: RuleInput): FormSnapshot => ({
  model: rule ? fromRule(rule) : blankForm(),
  errors: {},
  tried: false,
  sending: false,
  failed: '',
  done: null,
});

class Session implements FormSession {
  private readonly listeners = new Set<() => void>();
  private readonly user: string;
  private readonly unsubscribe: () => void;
  private state: FormSnapshot;
  private example: string | null;
  private pending: Pending | null = null;
  private closed = false;
  // Infinity while a symbol we do not list is in the model and its note is not on show yet.
  private notedAt = 0;

  constructor(
    private readonly store: DeskStore,
    start?: FormStart,
  ) {
    this.user = store.getSnapshot().user;
    this.state = startOf(start?.rule);
    this.example = start?.example ? contentOf(this.state.model) : null;
    this.unsubscribe = store.subscribe(() => {
      if (store.getSnapshot().user === this.user) this.settle();
      else this.dispose();
    });
  }

  subscribe = (fn: () => void) => {
    this.listeners.add(fn);
    return () => void this.listeners.delete(fn);
  };

  getSnapshot = () => this.state;

  edit = (change: (model: FormModel) => FormModel, key?: string, later?: boolean) => {
    if (this.state.sending || this.state.done) return;
    const was = this.state.model;
    const model = this.named(change(was));
    if (addsUnlisted(was, model)) this.notedAt = Infinity;
    const errors = errorsAfter(this.state.errors, was, model, key);
    this.state = { ...this.state, model, errors, failed: '' };
    if (later) this.store.press.after(this.notify);
    else this.notify();
  };

  isDirty = () => {
    const { done, model } = this.state;
    return !done && this.example !== contentOf(model) && !isBlank(model);
  };

  isUnanswered = () => this.state.sending || this.pending !== null;

  submit = async () => {
    if (this.closed || this.state.sending || this.state.done) return;
    const refused = this.refusal();
    this.set({ tried: true, failed: '', errors: {}, sending: !refused, ...refused });
    if (refused) return;
    const result = await this.store.create(buildRule(this.state.model), this.pending);
    this.pending = 'pending' in result ? result.pending : null;
    this.set({ sending: false, tried: false, ...outcome(result, this.state.model) });
    this.settle();
  };

  dispose = () => {
    this.closed = true;
    this.unsubscribe();
  };

  private readonly notify = () => {
    if (this.notedAt === Infinity) this.notedAt = Date.now();
    for (const fn of [...this.listeners]) fn();
  };

  private set(patch: Partial<FormSnapshot>) {
    this.state = { ...this.state, ...patch };
    this.notify();
  }

  // An example's name describes the example; a changed rule does not keep it.
  private named(next: FormModel): FormModel {
    if (next.name !== this.state.model.name) this.example = null;
    if (this.example === null || this.example === contentOf(next)) return next;
    this.example = null;
    return { ...next, name: '' };
  }

  // Why the rule is not sent, or null when it can be.
  private refusal(): Partial<FormSnapshot> | null {
    const errors = checkForm(this.state.model);
    if (Object.keys(errors).length) return { errors };
    if (isMixed(this.state.model)) return {};
    if (Date.now() - this.notedAt >= NOTE_MS) return null;
    this.notedAt = 0;
    return { failed: CHECK_SYMBOL };
  }

  private settle() {
    const { pending } = this;
    if (!pending || this.closed || this.state.sending || this.state.done) return;
    // trap: findPending notifies this session again before it returns
    this.pending = null;
    const id = this.store.findPending(pending);
    if (!id) this.pending = pending;
    else if (sameRule(pending.rule, buildRule(this.state.model)))
      this.set({ done: id, failed: '' });
    else this.set({ failed: EARLIER });
  }
}

export const createFormSession = (store: DeskStore, start?: FormStart): FormSession =>
  new Session(store, start);
