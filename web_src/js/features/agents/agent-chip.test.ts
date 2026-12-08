import {agentGroups, firstAgent, startAgent} from './agent-chip.ts';
import {createBody} from '../repo-agents-new.ts';

const agents = [
  {id: 1, name: 'Gemini', engine: 'gemini', model: '', effort: ''},
  {id: 2, name: 'Quick fixes', engine: 'codex', model: '', effort: ''},
  {id: 3, name: 'Go backend', engine: 'claude', model: 'opus', effort: 'high'},
];
const engines = [{name: 'claude', connected: true, models: [], efforts: []}, {name: 'codex', connected: false, models: [], efforts: []}];

test('agents group by the host engines in its order, and the chip starts on the first one signed in', () => {
  expect(agentGroups(agents, engines).map((g) => [g.engine.name, g.agents.map((a) => a.id)])).toEqual([['claude', [3]], ['codex', [2]]]);
  expect(firstAgent(agents, engines)!.id).toBe(3);
  expect(firstAgent(agents, [{...engines[0], connected: false}])).toBeUndefined();
});

test("the chip starts on the doer's pick, then their default for the repo, while their engine is signed in", () => {
  const both = [...engines, {name: 'gemini', connected: true, models: [], efforts: []}];
  expect(startAgent(agents, both, '', 1)!.id).toBe(1);
  expect(startAgent(agents, both, '3', 1)!.id).toBe(3);
  expect(startAgent(agents, engines, '', 2)!.id).toBe(3); // codex isn't signed in: the first that can run
  expect(startAgent(agents, engines, '2', 0)!.id).toBe(3);
  expect(startAgent(agents, engines, '', 9)!.id).toBe(3); // a default that's gone
});

test('a create sends the agent as a number, and none without one', () => {
  const fields = new FormData();
  fields.set('text', ' Add a retry ');
  fields.set('agent', '');
  expect(createBody(fields, [])).toEqual({title: '', base_branch: '', text: 'Add a retry', mode: '', attachments: []});
  fields.set('agent', '3');
  expect(createBody(fields, ['u'])).toMatchObject({agent: 3, attachments: ['u']});
});
