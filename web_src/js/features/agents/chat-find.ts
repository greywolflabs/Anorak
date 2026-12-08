import type {ChatRow} from './chat-model.ts';

// The find bar a conversation search hit opens on its task:
// the rows whose text holds every word of the search, as the search's index reads the conversation.

const wordPattern = /[\p{L}\p{N}\p{M}]+/gu; // the index's words: letters and digits, "." and "_" breaking them too
const fold = (word: string) => word.normalize('NFC').toLowerCase();

export function findWords(query: string): string[] {
  return [...new Set(Array.from(query.matchAll(wordPattern), (m) => fold(m[0])))];
}

// rowText is what the index reads of a row: people's messages, the agent's replies, plans and reviews
export function rowText(row: ChatRow): string {
  if (row.type === 'user' || row.type === 'agent' || row.type === 'plan') return row.text;
  if (row.type === 'review') return [row.summary, ...row.findings.map((f) => f.text)].join('\n');
  return '';
}

// findRows lists, in chat order, the keys of the rows holding every word, whole, as the index matches them
export function findRows(rows: ChatRow[], words: string[]): string[] {
  if (!words.length) return [];
  return rows.filter((row) => {
    const held = new Set(Array.from(rowText(row).matchAll(wordPattern), (m) => fold(m[0])));
    return words.every((w) => held.has(w));
  }).map((row) => row.key);
}

// wordRanges lists where the words occur whole in text, as [start, end) pairs in text order
export function wordRanges(text: string, words: string[]): Array<[number, number]> {
  const wanted = new Set(words);
  return Array.from(text.matchAll(wordPattern)).filter((m) => wanted.has(fold(m[0]))).map((m) => [m.index, m.index + m[0].length]);
}

// highlightRanges are the ranges of each word inside el's text, which a CSS custom highlight marks without touching
// the page's elements
export function highlightRanges(el: Element, words: string[]): Range[] {
  const ranges: Range[] = [];
  const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    for (const [start, end] of wordRanges(node.textContent ?? '', words)) {
      const range = document.createRange();
      range.setStart(node, start);
      range.setEnd(node, end);
      ranges.push(range);
    }
  }
  return ranges;
}
