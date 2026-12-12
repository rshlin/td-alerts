import { useRef, useState, type FormEvent } from 'react';

function refusal(user: string) {
  if (!user) return 'Enter a user id';
  return /^\.{1,2}$/.test(user) ? 'This id cannot be used, choose another' : '';
}

export function Enter({ onEnter }: { onEnter: (user: string) => void }) {
  const [error, setError] = useState('');
  const input = useRef<HTMLInputElement>(null);

  function submit(e: FormEvent) {
    e.preventDefault();
    const user = input.current?.value.trim() ?? '';
    const reason = refusal(user);
    if (!reason) return onEnter(user);
    setError(reason);
    input.current?.focus();
  }

  return (
    <div className="td-scroll">
      <div className="td-enter">
        <form className="td-enter-box" onSubmit={submit}>
          <h1 className="page-title">Open your alert desk</h1>
          <label className="field">
            User id
            <input
              ref={input}
              className="input"
              autoComplete="username"
              placeholder="For example trader-7"
              required
              autoFocus
              aria-invalid={error ? true : undefined}
              aria-describedby={error ? 'user-id-error' : undefined}
            />
            {error && (
              <span id="user-id-error" className="field-hint td-bad">
                {error}
              </span>
            )}
          </label>
          <p className="td-dim">
            This is a name, not a password. Anyone who enters it sees and can change the same rules
            and alerts.
          </p>
          <button type="submit" className="btn btn-primary">
            Open desk
          </button>
        </form>
      </div>
    </div>
  );
}
