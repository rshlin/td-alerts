/** What was typed, and whether any of the texts holds it. */
export interface Search {
  text: string;
  hit: (...texts: string[]) => boolean;
}

export function searchFor(text: string): Search {
  const query = text.trim().toLowerCase();
  return { text, hit: (...texts) => texts.some((t) => t.toLowerCase().includes(query)) };
}
