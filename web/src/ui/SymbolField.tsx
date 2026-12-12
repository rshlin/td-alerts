import { useRef, useState, type ClipboardEvent, type KeyboardEvent } from 'react';

import type { FormSession, FormSnapshot } from '../desk/form-session';
import { isListed, meantSymbol, suggestSymbols, type Instrument } from '../domain/catalog';
import { addSymbols, type FormModel } from '../domain/form';
import { FieldError, errorProps } from './fields';
import { LinkButton, Note } from './parts';

interface MenuProps {
  found: Instrument[];
  active: number;
  open: boolean;
  onPick: (symbol: string) => void;
}

const Menu = ({ found, active, open, onPick }: MenuProps) => (
  <div className="popover td-menu" id="td-menu" role="listbox" hidden={!open}>
    {found.map(({ symbol, name, type }, index) => (
      <button
        key={symbol}
        type="button"
        role="option"
        id={`td-opt-${index}`}
        tabIndex={-1}
        aria-selected={index === active}
        data-active={index === active || undefined}
        onMouseDown={(e) => {
          e.preventDefault();
          onPick(symbol);
        }}
      >
        <span className="ticker">{symbol}</span>
        <span className="td-main">{name}</span>
        <span className="td-dim">{type}</span>
      </button>
    ))}
  </div>
);

interface UnlistedProps {
  symbols: string[];
  onReplace: (symbol: string, meant: string) => void;
}

function Unlisted({ symbols, onReplace }: UnlistedProps) {
  const odd = symbols.filter((symbol) => !isListed(symbol));
  if (!odd.length) return null;
  const [are, were] = odd.length > 1 ? ['are', 'were'] : ['is', 'was'];
  return (
    <Note tone="warning">
      <p>
        {`${odd.join(', ')} ${are} not in our short list and ${were} not checked. A misspelt symbol never fires.`}
      </p>
      {odd.map((symbol) => {
        const meant = meantSymbol(symbol, symbols);
        return (
          meant && (
            <LinkButton key={symbol} onClick={() => onReplace(symbol, meant)}>
              {`Use ${meant} instead of ${symbol}`}
            </LinkButton>
          )
        );
      })}
    </Note>
  );
}

const CLOSED = { text: '', open: false, active: -1 };

function stepped(active: number, key: string, count: number) {
  if (!count) return -1;
  if (key === 'ArrowDown') return (active + 1) % count;
  return active > 0 ? active - 1 : count - 1;
}

function useSymbolInput(session: FormSession, symbols: string[]) {
  const [{ text, open, active }, setTyped] = useState(CLOSED);
  const found = suggestSymbols(text, symbols);
  const isOpen = open && found.length > 0;

  function add(raw: string, later = false) {
    setTyped(CLOSED);
    session.edit((model) => addSymbols(model, raw), 'symbols', later);
  }

  const keys: Record<string, (e: KeyboardEvent<HTMLInputElement>) => void> = {
    ArrowDown: step,
    ArrowUp: step,
    // why: Enter keeps what was typed; another instrument is taken only when it is highlighted
    Enter: (e) => accept(e, (isOpen && found[active]?.symbol) || text),
    ',': (e) => accept(e, (isOpen && text.trim() && found[active]?.symbol) || text),
    Backspace: (e) => {
      if (e.repeat || text || !symbols.length) return;
      session.edit((model) => ({ ...model, symbols: model.symbols.slice(0, -1) }), 'symbols');
    },
    Escape: (e) => {
      if (!isOpen) return;
      e.preventDefault();
      setTyped({ ...CLOSED, text });
    },
  };

  function step(e: KeyboardEvent) {
    e.preventDefault();
    setTyped({ text, open: true, active: stepped(isOpen ? active : -1, e.key, found.length) });
  }

  function accept(e: KeyboardEvent, raw: string) {
    if (!raw.trim()) return;
    e.preventDefault();
    add(raw);
  }

  return {
    menu: { found, active, open: isOpen, onPick: (symbol: string) => add(symbol) },
    input: {
      value: text,
      onClick: () => setTyped({ text, open: true, active: -1 }),
      onKeyDown: (e: KeyboardEvent<HTMLInputElement>) => keys[e.key]?.(e),
      onPaste: (e: ClipboardEvent) => {
        const pasted = e.clipboardData.getData('text');
        if (!/[,;\s]/.test(pasted.trim())) return;
        e.preventDefault();
        add(pasted);
      },
      onBlur: () => {
        // why: a switch of windows is not the end of typing
        if (document.hasFocus() && text.trim()) add(text, true);
        else setTyped({ ...CLOSED, text });
      },
    },
    type: (next: string) => setTyped({ text: next, open: true, active: -1 }),
  };
}

interface SymbolFieldProps {
  session: FormSession;
  form: FormSnapshot;
}

export function SymbolField({ session, form: { model, errors } }: SymbolFieldProps) {
  const { symbols } = model;
  const box = useRef<HTMLInputElement>(null);
  const { menu, input, type } = useSymbolInput(session, symbols);

  function change(next: (symbols: string[]) => string[]) {
    const edit = (was: FormModel) => ({ ...was, symbols: next(was.symbols) });
    session.edit(edit, 'symbols');
    box.current?.focus();
  }

  return (
    <div className="field td-symbols">
      <label htmlFor="td-symbol">Symbols</label>
      <div className="td-pop">
        <div className="input input-group input-chips" data-bad={!!errors.symbols || undefined}>
          {symbols.map((symbol) => (
            <span key={symbol} className="ticker td-chip" title={symbol}>
              <span>{symbol}</span>
              <button
                type="button"
                aria-label={`Remove ${symbol}`}
                onClick={() => change((all) => all.filter((other) => other !== symbol))}
              >
                ×
              </button>
            </span>
          ))}
          <input
            ref={box}
            id="td-symbol"
            className="td-symbol"
            autoComplete="off"
            role="combobox"
            aria-controls="td-menu"
            aria-expanded={menu.open}
            aria-activedescendant={
              menu.open && menu.active >= 0 ? `td-opt-${menu.active}` : undefined
            }
            data-autofocus={!symbols.length || undefined}
            placeholder={symbols.length ? 'Add another' : 'EUR/USD, BTC/USD, AAPL'}
            onChange={(e) => type(e.target.value)}
            {...errorProps(errors, 'symbols')}
            {...input}
          />
        </div>
        <Menu {...menu} />
      </div>
      <FieldError errors={errors} at="symbols" />
      <Unlisted
        symbols={symbols}
        onReplace={(symbol, meant) =>
          change((all) => all.map((other) => (other === symbol ? meant : other)))
        }
      />
    </div>
  );
}
