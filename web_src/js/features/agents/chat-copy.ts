import type {PlanStep} from './chat-model.ts';

// What a plan's copy button copies: its Markdown as written,
// then its steps as a numbered list, since the card shows them under it.
export function planMarkdown(text: string, steps: PlanStep[]): string {
  if (!steps.length) return text;
  const list = steps.map((st, i) => {
    const marker = `${i + 1}. `;
    return st.text ? `${marker}${st.title}\n${st.text.replace(/^/gm, ' '.repeat(marker.length))}` : `${marker}${st.title}`; // past 9, the text needs 4 spaces to stay in its step
  });
  return `${text}\n\n${list.join('\n')}`;
}
