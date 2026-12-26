import {badges, changeSummary, copyName, deleteLines, engineLetter, isDirty, mergeAfterDelete, modelAgent, modelLabel, nameError, ordinal, savePayload, tileClass, uniqueName, usedIn, valid, type Agent, type CardState} from './agent-profiles.ts';

const agent = (id: number, name: string, more: Partial<Agent> = {}): Agent => ({id, name, engine: 'claude', model: '', effort: '', model_server: '', model_server_source: '', instructions: '', ...more});
const texts: Record<string, string> = {
  ordinal_one: '%[1]dst', ordinal_two: '%[1]dnd', ordinal_few: '%[1]drd', ordinal_other: '%[1]dth',
  delete_coding: 'Coding (%[1]s): %[2]s', delete_reviewers: 'Reviewers (%[1]s): %[2]s', delete_becomes_default: '%[1]s becomes default',
  delete_next_agent: 'next agent up', delete_next_reviewer: 'next reviewer up', delete_leaves: 'leaves', delete_empty: 'empty',
  delete_empty_reviewers: 'empty, no reviewers', delete_tasks_one: '%[1]d open task keeps %[2]s (deleted)',
  delete_tasks_other: '%[1]d open tasks keep %[2]s (deleted)', delete_repo_coding: '%[1]s coding: default',
  used_in: 'In: %[1]s', used_coding: 'Coding agents (%[1]s)', used_reviewers: 'Reviewers (%[1]s)', badge_none: 'In no list',
  summary_new_one: '%[1]d new agent', summary_new_other: '%[1]d new agents', summary_edited_one: '%[1]d agent changed',
  summary_edited_other: '%[1]d agents changed', summary_coding: 'Coding agents changed', summary_reviewers: 'Reviewers changed',
  delete_repo_reviewers_one: '%[1]s: %[2]s stays', delete_repo_reviewers_other: '%[1]s: %[2]s stay', delete_repo_reviewers_empty: '%[1]s: empty',
  delete_repo_pull_reviews: '%[1]s pull reviews: gone',
};

test('rows: badges, labels, engine letters', () => {
  const lists = {coding: [1, 2], reviewers: [2, 3]};
  expect(badges(1, lists)).toEqual(['default']);
  expect(badges(2, lists)).toEqual(['coding', 'reviewer']);
  expect(badges(4, lists)).toEqual(['none']);
  expect(badges(-1, {coding: [], reviewers: [-1]})).toEqual(['reviewer', 'new']);
  expect([engineLetter('claude'), engineLetter('codex'), engineLetter('gemini')]).toEqual(['C', 'X', 'G']);
  expect([tileClass('codex'), tileClass('claude', true)]).toEqual(['agent-eng-codex', 'agent-eng-claude agent-eng-server']);
  const choices = [{name: 'claude', efforts: [], models: [{id: 'opus', name: 'Opus 5.5', efforts: ['high'], default: true}, {id: 'sonnet', name: '', efforts: []}]}];
  const signIn = {model_server: '', model_server_source: ''};
  expect(modelLabel({engine: 'claude', model: 'opus', effort: 'high', ...signIn}, choices, 'Default')).toBe('Opus 5.5 · high');
  expect(modelLabel({engine: 'claude', model: '', effort: '', ...signIn}, choices, 'Default')).toBe('Opus 5.5');
  expect(modelLabel({engine: 'claude', model: 'sonnet', effort: '', ...signIn}, choices, 'Default')).toBe('sonnet');
  expect(modelLabel({engine: 'codex', model: '', effort: 'low', ...signIn}, choices, 'Default')).toBe('Default · low');
  expect(modelLabel({engine: 'claude', model: 'qwen3', effort: '', model_server: 'home-ollama', model_server_source: 'own'}, choices, 'Default')).toBe('qwen3 · home-ollama');
});

test('names: unique, checked like the server', () => {
  const agents = [agent(1, 'New agent'), agent(2, 'new agent 2')];
  expect(uniqueName('New agent', agents)).toBe('New agent 3');
  const long = '😀'.repeat(64);
  expect(copyName(long, '%[1]s copy', [])).toBe(`${'😀'.repeat(56)} copy`); // room for " copy" and a number
  expect(copyName(long, '%[1]s copy', [agent(1, `${'😀'.repeat(56)} copy`)])).toBe(`${'😀'.repeat(56)} copy 2`);
  expect(uniqueName('x'.repeat(64), [agent(1, 'x'.repeat(64))])).toBe(`${'x'.repeat(62)} 2`);
  expect(nameError(agent(3, '  '), agents)).toBe('name_needed');
  expect(nameError(agent(3, 'NEW AGENT'), agents)).toBe('name_taken');
  expect(nameError(agent(1, 'New agent'), agents)).toBe('');
  expect(nameError(agent(3, '😀'.repeat(64)), agents)).toBe(''); // characters, not UTF-16 units
  expect(nameError(agent(3, 'x'.repeat(65)), agents)).toBe('name_too_long');
  const gpt = {id: 'gpt-5', name: 'GPT-5', efforts: ['low']};
  expect(modelAgent('codex', gpt, [agent(1, 'gpt-5')])).toEqual({name: 'GPT-5 2', engine: 'codex', model: 'gpt-5', effort: '', model_server: '', model_server_source: '', instructions: ''});
  expect(modelAgent('codex', {...gpt, name: ' '}, []).name).toBe('gpt-5');
  expect(modelAgent('codex', {...gpt, name: 'GPT\u202E5'}, []).name).toBe('gpt-5');
  expect(modelAgent('codex', {...gpt, name: 'GPT\u{E0041}'}, []).name).toBe('gpt-5');
  expect(valid({agents: [agent(1, 'A', {instructions: 'x'.repeat(8001)})], lists: {coding: [], reviewers: []}})).toBe(false);
});

test('save: only changed and new agents, trimmed, with the lists', () => {
  const saved: CardState = {agents: [agent(1, 'A'), agent(2, 'B')], lists: {coding: [1], reviewers: []}};
  const working: CardState = structuredClone(saved);
  expect(isDirty(saved, working)).toBe(false);
  working.agents[1].instructions = 'Docs only.';
  working.agents.push(agent(-1, ' C '));
  working.lists.reviewers.push(-1);
  expect(isDirty(saved, working)).toBe(true);
  expect(savePayload(saved, working)).toEqual({
    agents: [agent(2, 'B', {instructions: 'Docs only.'}), agent(-1, 'C')],
    lists: {reviewers: [-1]}, // only the list it changed
  });
  const moved = structuredClone(saved);
  moved.lists.coding = [];
  expect(isDirty(saved, moved)).toBe(true);
});

test('delete: keeps unsaved edits and new agents, takes the server lists unless changed', () => {
  const saved: CardState = {agents: [agent(1, 'A'), agent(2, 'B'), agent(3, 'C')], lists: {coding: [1, 2], reviewers: [3]}};
  const next: CardState = {agents: [agent(1, 'A'), agent(3, 'C')], lists: {coding: [1], reviewers: [3]}};
  const working: CardState = structuredClone(saved);
  working.agents[2].name = 'C edited';
  working.agents.push(agent(-1, 'Draft'));
  expect(mergeAfterDelete(saved, working, 2, next)).toEqual({
    agents: [agent(1, 'A'), agent(3, 'C edited'), agent(-1, 'Draft')],
    lists: {coding: [1], reviewers: [3]},
  });
  working.lists.reviewers = [3, 2, -1];
  expect(mergeAfterDelete(saved, working, 2, next).lists).toEqual({coding: [1], reviewers: [3, -1]});
  const starters: CardState = {agents: [agent(9, 'Claude')], lists: {coding: [9], reviewers: []}};
  const last: CardState = {agents: [agent(1, 'A')], lists: {coding: [1], reviewers: []}};
  expect(mergeAfterDelete(last, structuredClone(last), 1, starters)).toEqual(starters); // the starter agent comes back
  const changed: CardState = structuredClone(last);
  changed.agents.push(agent(-1, 'Draft'));
  changed.lists.coding = [1, -1];
  expect(mergeAfterDelete(last, changed, 1, starters)).toEqual({agents: [agent(9, 'Claude'), agent(-1, 'Draft')], lists: {coding: [-1, 9], reviewers: []}});
  const full: CardState = structuredClone(last);
  full.lists.coding = [];
  for (let i = 1; i <= 16; i++) {
    full.agents.push(agent(-i, `Draft ${i}`));
    full.lists.coding.push(-i);
  }
  const merged = mergeAfterDelete(last, full, 1, starters);
  expect(merged.lists.coding).toEqual(full.lists.coding); // a full list keeps its own agents
  expect(valid(merged)).toBe(true);
  expect(valid({...merged, lists: {coding: [...merged.lists.coding, 9], reviewers: []}})).toBe(false);
});

test('delete dialog: what happens in each list', () => {
  const saved: CardState = {agents: [agent(1, 'A'), agent(2, 'B'), agent(3, 'C')], lists: {coding: [1, 2], reviewers: [3, 1]}};
  expect(deleteLines({coding_place: 1, reviewer_place: 2}, saved, texts, 'en')).toEqual(['Coding (1st): B becomes default', 'Reviewers (2nd): leaves']);
  expect(deleteLines({coding_place: 2, reviewer_place: 0}, saved, texts, 'en')).toEqual(['Coding (2nd): leaves']);
  expect(deleteLines({coding_place: 0, reviewer_place: 1}, saved, texts, 'en')).toEqual(['Reviewers (1st): next reviewer up']);
  const only: CardState = {agents: [agent(1, 'A')], lists: {coding: [1], reviewers: [1]}};
  expect(deleteLines({coding_place: 1, reviewer_place: 1}, only, texts, 'en')).toEqual(['Coding (1st): empty', 'Reviewers (1st): empty, no reviewers']);
  expect(deleteLines({coding_place: 0, reviewer_place: 0}, saved, texts, 'en')).toEqual([]);
  expect(deleteLines({coding_place: 0, reviewer_place: 1, open_tasks: 2}, saved, texts, 'en', 'C')).toEqual(['Reviewers (1st): next reviewer up', '2 open tasks keep C (deleted)']);
  expect(deleteLines({coding_place: 0, reviewer_place: 0, open_tasks: 1}, saved, texts, 'en', 'A')).toEqual(['1 open task keeps A (deleted)']);
  const middle: CardState = {agents: [agent(1, 'A'), agent(2, 'B'), agent(3, 'C')], lists: {coding: [1, 2, 3], reviewers: []}};
  expect(deleteLines({coding_place: 2, reviewer_place: 0}, middle, texts, 'en')).toEqual(['Coding (2nd): next agent up']);
  const repos = [
    {repository: 'o/a', coding: true, reviewer: true, reviewers_left: [2]},
    {repository: 'o/b', coding: false, reviewer: true, reviewers_left: [2, 3]},
    {repository: 'o/c', coding: false, reviewer: true, reviewers_left: []},
    {repository: 'o/d', coding: false, reviewer: false, reviewers_left: null, pull_reviews: true},
  ];
  expect(deleteLines({coding_place: 0, reviewer_place: 0, open_tasks: 1, repos}, saved, texts, 'en', 'A')).toEqual([
    'o/a coding: default', 'o/a: B stays', 'o/b: B and C stay', 'o/c: empty', 'o/d pull reviews: gone', '1 open task keeps A (deleted)',
  ]);
  expect([3, 11, 22, 103].map((n) => ordinal(n, 'en-US', texts))).toEqual(['3rd', '11th', '22nd', '103rd']);
  expect(ordinal(1, 'not a tag!', texts)).toBe('1th'); // a bad tag falls back to "other"
});

test('editor and save bar: where an agent is used, what changed', () => {
  const lists = {coding: [1, 2], reviewers: [3, 2]};
  expect(usedIn(2, lists, texts, 'en')).toBe('In: Coding agents (2nd), Reviewers (2nd)');
  expect(usedIn(1, lists, texts, 'en')).toBe('In: Coding agents (1st)');
  expect(usedIn(4, lists, texts, 'en')).toBe('In no list');
  const saved: CardState = {agents: [agent(1, 'A'), agent(2, 'B'), agent(3, 'C')], lists};
  expect(changeSummary(saved, saved, texts, 'en')).toBe('');
  const working: CardState = {agents: [agent(1, 'A2'), agent(2, 'B'), agent(3, 'C'), agent(-1, 'D')], lists: {coding: [1, 2], reviewers: [3, 2, -1]}};
  expect(changeSummary(saved, working, texts, 'en')).toBe('1 new agent, 1 agent changed, Reviewers changed');
  working.agents.push(agent(-2, 'E'));
  working.agents[1].name = 'B2';
  working.lists.coding.reverse();
  expect(changeSummary(saved, working, texts, 'en')).toBe('2 new agents, 2 agents changed, Coding agents changed, Reviewers changed');
});
