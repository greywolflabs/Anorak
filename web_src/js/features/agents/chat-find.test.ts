import {findRows, findWords, highlightRanges, wordRanges} from './chat-find.ts';
import type {ChatRow} from './chat-model.ts';

test('rows holding every word, in chat order', () => {
  const rows = [
    {type: 'user', key: 'e1', text: 'The flaky upload test fails'},
    {type: 'agent', key: 'e2', text: 'Retrying the upload'},
    {type: 'review', key: 'e3', summary: 'ok', findings: [{severity: 'low', text: 'still FLAKY on upload'}]},
    {type: 'system', key: 'e4', kind: 'turn_failed'},
    {type: 'plan', key: 'e5', text: 'Fix the flaky upload'},
  ] as unknown as ChatRow[];
  expect(findRows(rows, findWords('  Flaky,  "upload" '))).toEqual(['e1', 'e3', 'e5']);
  expect(findRows(rows, findWords('flak'))).toEqual([]); // whole words, as the index
  expect(findRows(rows, [])).toEqual([]);
});

test('word ranges, every whole occurrence, in text order', () => {
  expect(wordRanges('Upload, upload and flaky uploads', ['flaky', 'upload'])).toEqual([[0, 6], [8, 14], [19, 24]]);
  expect(wordRanges('docs_search.go', findWords('search'))).toEqual([[5, 11]]);
});

test('highlight ranges inside an element', () => {
  const el = document.createElement('div');
  el.innerHTML = 'the <b>flaky</b> upload';
  expect(highlightRanges(el, ['flaky', 'upload']).map((r) => r.toString())).toEqual(['flaky', 'upload']);
});
