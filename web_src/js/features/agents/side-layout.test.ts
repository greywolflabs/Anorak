import {completeOrder, foldLine, gitCards, moveShown, ownOrder, placeAt, saveQueue, sideCards, sideRows, type LayoutChange, type SideCard, type SideRow, type TaskLayout} from './side-layout.ts';

const ids = (s: string) => s.split(' ') as SideCard[];
const line = (rows: SideRow[]) => rows.map((r) => (r.kind === 'card' ? `${r.fold ? '  ' : ''}${r.id}${r.ghost ? '?' : ''}${r.off ? '-' : ''}` : r.kind === 'fold' ? `[${r.ids.join(' ')}]` : `${r.fold ? '  ' : ''}note`));
const has = (s: string) => Object.fromEntries(ids(s).map((id) => [id, true]));

test('an order is completed, moved and placed as the server does it', () => {
  expect(completeOrder([])).toEqual([...sideCards]);
  expect(completeOrder(['pull', 'nope', 'issues', 'pull']).slice(0, 5)).toEqual(ids('artifacts epic pull ci upstream'));
  expect(ownOrder(completeOrder([]))).toBe(false);
  expect(ownOrder(completeOrder(['pull', 'issues']))).toBe(true);
  expect(moveShown(ids('artifacts epic issues branch commits'), ids('commits artifacts branch'))).toEqual(ids('commits epic issues artifacts branch'));
  expect(placeAt(ids('issues branch commits'), 'commits', 0)).toEqual(ids('commits issues branch'));
});

test('the column lists the cards the task has something for, and every card in Customize', () => {
  const task = has('issues branch commits changes pull context');
  expect(line(sideRows(sideCards, task, {all: false, folds: false, note: false, away: []}))).toEqual(ids('issues branch commits changes pull context'));
  expect(line(sideRows(sideCards, task, {all: true, folds: false, note: false, away: []}))).toEqual(ids('artifacts? epic? issues repos? project? branch commits changes pull ci? upstream? runs? agents? context mcp?'));
  // the Git part's line: above the first Git card, or where the first would be while there is none
  expect(line(sideRows(sideCards, task, {all: false, folds: false, note: true, away: []}))).toEqual(ids('issues note branch commits changes pull context'));
  expect(line(sideRows(sideCards, has('issues context'), {all: false, folds: false, note: true, away: []}))).toEqual(ids('issues note context'));
});

test('stacked with the chat, Git cards that are neighbours share a fold line and a card between them splits it', () => {
  const task = has('issues branch commits changes pull agents');
  expect(line(sideRows(sideCards, task, {all: false, folds: true, note: true, away: []}))).toEqual(['issues', '[branch commits changes pull]', '  note', '  branch', '  commits', '  changes', '  pull', 'agents']);
  const own = placeAt(sideCards, 'issues', 6); // Linked issues between Commits and Changes
  expect(line(sideRows(own, task, {all: false, folds: true, note: false, away: []}))).toEqual(['[branch commits]', '  branch', '  commits', 'issues', '[changes pull]', '  changes', '  pull', 'agents']);
  // a card the task doesn't show splits nothing
  expect(line(sideRows(placeAt(sideCards, 'artifacts', 4), task, {all: false, folds: true, note: false, away: []}))).toContain('[branch commits changes pull]');
});

test('a hidden card is away outside Customize, and its neighbours share a fold line', () => {
  const task = has('issues repos commits changes pull context');
  const rows = (away: string, opts = {}) => line(sideRows(sideCards, task, {all: false, folds: false, note: true, away: ids(away), ...opts}));
  expect(rows('commits branch')).toEqual(ids('issues note repos changes pull context')); // Branch hidden: Repos stays
  expect(rows('repos')).toEqual(ids('issues note commits changes pull context'));
  expect(rows('commits runs', {all: true, note: false}).slice(3, 13)).toEqual(ids('repos project? branch? commits- changes pull ci? upstream? runs?- agents?'));
  expect(rows('commits', {folds: true, note: false})).toEqual(['issues', '[repos changes pull]', '  repos', '  changes', '  pull', 'context']);
  expect(line(sideRows(placeAt(sideCards, 'issues', 5), task, {all: false, folds: true, note: false, away: ids('issues')}))).toContain('[repos commits changes pull]');
  // nothing left of the Git part: no fold line and none of its own lines
  expect(rows('repos commits changes pull', {folds: true})).toEqual(ids('issues context'));
  const loading = (away: readonly SideCard[]) => line(sideRows(sideCards, has('issues'), {all: false, folds: true, note: true, away}));
  expect(loading(ids('repos branch'))).toEqual(ids('issues note'));
  expect(loading(gitCards)).toEqual(['issues']);
});

test('the only fold reads as it always did, and a split one names all its cards', () => {
  const short = {branch: 'task/1', commits: '2 commits'}; // no pull request and no checks yet
  const all = (run: string, only = false) => foldLine(ids(run), only, short, (id) => id.toUpperCase());
  expect(all('branch commits changes pull upstream', true)).toBe('task/1 · 2 commits');
  expect(all('branch upstream')).toBe('task/1 · UPSTREAM');
  expect(all('commits changes pull')).toBe('2 commits · CHANGES · PULL');
  expect(all('changes pull', true)).toBe('CHANGES · PULL'); // the ones with a short part are hidden
});

test('saves go one at a time in order, and a failed one drops the rest and takes the server\'s layout', async () => {
  const sent: LayoutChange[] = [];
  const answers: Array<(a: TaskLayout | null) => void> = [];
  const done: Array<[TaskLayout | null, boolean]> = [];
  let stored: TaskLayout | null = {order: ['mcp']}; // another tab's change
  const queue = saveQueue<LayoutChange, TaskLayout>((change) => {
    sent.push(change);
    return new Promise((resolve) => { answers.push(resolve) });
  }, () => Promise.resolve(stored), (server, failed) => { done.push([server, failed]) });
  const move = (name: SideCard): LayoutChange => ({kind: 'move', list: 'cards', names: [name]});
  queue.send(move('pull'));
  queue.send(move('issues'));
  expect(sent).toEqual([move('pull')]); // the second waits for the first's answer
  answers[0]({order: ['pull']});
  await vi.waitFor(() => expect(sent).toEqual([move('pull'), move('issues')]));
  queue.send(move('mcp'));
  answers[1](null);
  await vi.waitFor(() => expect(done).toEqual([[{order: ['mcp']}, true]]));
  expect(sent).toHaveLength(2); // the one still waiting was dropped
  queue.send(move('agents'));
  await vi.waitFor(() => expect(sent).toHaveLength(3));
  answers[2]({order: ['agents']});
  await vi.waitFor(() => expect(done[1]).toEqual([{order: ['agents']}, false]));
  stored = null; // the server can't be asked either: the last layout it answered
  queue.send(move('epic'));
  answers[3](null);
  await vi.waitFor(() => expect(done[2]).toEqual([{order: ['agents']}, true]));
});
