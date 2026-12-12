// The failure format the policy asks of every gate: what failed, the fix in one line and the
// policy note.

/** Gives a rule written elsewhere that format. */
export function withPolicy(rule, { fix, policy }) {
  const messages = Object.fromEntries(
    Object.entries(rule.meta.messages).map(([id, text]) => [
      id,
      `${text} Fix: ${fix} Policy: ${policy}`,
    ]),
  );
  return { ...rule, meta: { ...rule.meta, messages } };
}
