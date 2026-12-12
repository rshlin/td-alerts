export const idsOf = (row: HTMLElement) => JSON.parse(row.dataset.ids ?? '[]') as string[];

/** An alert may have joined a group since: then the group's row stands for its own. */
export function refocus(target: HTMLElement) {
  if (target.isConnected) return target.focus();
  const ids = idsOf(target);
  const rows = [...document.querySelectorAll<HTMLElement>('.td-alert')];
  rows.find((row) => idsOf(row).some((id) => ids.includes(id)))?.focus({ preventScroll: true });
}
