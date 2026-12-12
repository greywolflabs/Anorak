import {codingOptions, mergeRows, reviewerChoices, reviewerSummary, rowError, rowsDirty, rowsPayload, textParts, toggleReviewer, type Row} from './repo-defaults.ts';
import type {Agent} from './agent-profiles.ts';

const agent = (id: number, name: string, engine = 'claude'): Agent => ({id, name, engine, model: '', effort: '', model_server: '', model_server_source: '', instructions: ''});
const agents = [agent(1, 'Go'), agent(2, 'Sec'), agent(3, 'Docs'), agent(4, 'Perf', 'codex')];
const lists = {coding: [1], reviewers: [2, 3, 4]};
const texts = {your_default: 'Your default', your_reviewers: 'Your reviewers', reviewers_one: '%[1]d reviewer', reviewers_other: '%[1]d reviewers'};
const row = (repo: number, coding: number, reviewers: number[] | null, extra: Partial<Row> = {}): Row => ({repo_id: repo, repository: `o/r${repo}`, coding_agent: coding, reviewers, ...extra});

test('rows: summary, picker and checkboxes', () => {
  expect([null, [2], [2, 3]].map((r) => reviewerSummary(row(1, 0, r), texts, 'en'))).toEqual(['Your reviewers', '1 reviewer', '2 reviewers']);
  expect(codingOptions(agents, lists, texts, (a) => `${a.name} model`).map((o) => [o.value, o.hint])).toEqual([
    ['0', 'Go'], ['1', 'Go model'], ['2', 'Sec model'], ['3', 'Docs model'], ['4', 'Perf model'],
  ]);
  const own = row(1, 0, [1, 3]); // an agent of its own that isn't in the Reviewers list stays to be unticked
  expect(reviewerChoices(own, agents, lists).map((a) => a.id)).toEqual([2, 3, 4, 1]);
  expect(toggleReviewer(own, 2, true, reviewerChoices(own, agents, lists))).toEqual([2, 3, 1]);
  expect(toggleReviewer(own, 3, false, reviewerChoices(own, agents, lists))).toEqual([1]);
  expect([rowError(row(1, 0, [])), rowError(row(1, 0, null)), rowError(row(1, 0, [1, 2, 3, 4, 5, 6, 7, 8, 9]))]).toEqual(['only_none', '', 'only_limit']);
});

test('a save sends only the fields the card changed, and the rows it removed', () => {
  const saved = [row(1, 1, null), row(2, 0, [2]), row(3, 0, null)];
  const working = [row(1, 3, null), row(2, 0, [2, 3]), row(4, 0, null)];
  expect(rowsPayload(saved, working)).toEqual({
    rows: [{repo_id: 1, coding_agent: 3}, {repo_id: 2, reviewers_mode: 'only', reviewers: [2, 3]}, {repo_id: 4, coding_agent: 0, reviewers_mode: 'yours'}],
    removed: [3],
  });
  expect(rowsDirty(saved, saved.map((r) => ({...r})))).toBe(false);
});

test('after a delete, changed rows keep their changes and fall back as the server does', () => {
  const left = agents.filter((a) => a.id !== 3); // Docs was deleted
  const saved = [row(1, 1, null), row(2, 0, [2, 3]), row(3, 3, null), row(5, 0, null)];
  const working = [row(1, 3, null), row(2, 0, [3]), row(3, 3, null), row(6, 3, [3]), row(7, 2, [4])];
  const next = [row(1, 1, null), row(2, 0, [2]), row(3, 0, null, {coding_gone: 'Docs'}), row(5, 0, null)];
  const gone = new Map([[3, 'Docs'], [9, 'Old']]);
  expect(mergeRows(saved, working, next, left, gone)).toEqual([
    row(1, 0, null, {coding_gone: 'Docs'}), // its unsaved pick was Docs: Your default, with the card's warning
    row(2, 0, null, {reviewers_gone: 'Docs'}), // its unsaved list was only Docs: Your reviewers, likewise
    row(3, 0, null, {coding_gone: 'Docs'}), // unchanged: the server's, with its warning
    row(6, 0, null, {coding_gone: 'Docs', reviewers_gone: 'Docs'}), // added by the card, not saved yet
    row(7, 2, [4]), // added, naming agents that stay
  ]); // row 5 the card removed stays removed
  const both = [row(8, 0, [4, 3])]; // Docs went last, though Perf is last in the list
  expect(mergeRows([], both, [], agents.filter((a) => a.id !== 3 && a.id !== 4), new Map([[4, 'Perf'], [3, 'Docs']]))[0].reviewers_gone).toBe('Docs');
});

test('a text with its values marked', () => {
  expect(textParts('You deleted %[1]s, so %[2]s.', 'Old', 'Go')).toEqual([
    {text: 'You deleted ', value: false}, {text: 'Old', value: true}, {text: ', so ', value: false}, {text: 'Go', value: true}, {text: '.', value: false},
  ]);
});
