import {agentGroups, firstAgent, pickable, startAgent} from './agent-chip.ts';
import {createBody} from '../repo-agents-new.ts';

const signIn = {model_server: '', model_server_source: ''};
const agents = [
  {id: 1, name: 'Gemini', engine: 'gemini', model: '', effort: '', ...signIn},
  {id: 2, name: 'Quick fixes', engine: 'codex', model: '', effort: '', ...signIn},
  {id: 3, name: 'Go backend', engine: 'claude', model: 'opus', effort: 'high', ...signIn},
];
const engines = [{name: 'claude', connected: true, signed_in: true, models: [], efforts: []}, {name: 'codex', connected: false, signed_in: false, models: [], efforts: []}];

test('agents group by the host engines in its order, and the chip starts on the first one signed in', () => {
  expect(agentGroups(agents, engines).map((g) => [g.engine.name, g.agents.map((a) => a.id)])).toEqual([['claude', [3]], ['codex', [2]]]);
  expect(firstAgent(agents, engines)!.id).toBe(3);
  expect(firstAgent(agents, [{...engines[0], connected: false, signed_in: false}])).toBeUndefined();
});

test("the chip starts on the doer's pick, then their default for the repo, while their engine is signed in", () => {
  const both = [...engines, {name: 'gemini', connected: true, signed_in: true, models: [], efforts: []}];
  expect(startAgent(agents, both, '', 1)!.id).toBe(1);
  expect(startAgent(agents, both, '3', 1)!.id).toBe(3);
  expect(startAgent(agents, engines, '', 2)!.id).toBe(3); // codex isn't signed in: the first that can run
  expect(startAgent(agents, engines, '2', 0)!.id).toBe(3);
  expect(startAgent(agents, engines, '', 9)!.id).toBe(3); // a default that's gone
});

test('an agent on a model server runs while its server answers, whatever the sign-in', () => {
  const local = {id: 4, name: 'Local coder', engine: 'codex', model: 'qwen3', effort: '', model_server: 'Home-Ollama', model_server_source: 'own'};
  const groups = [{server: 'home-ollama', source: 'own', answers: true, checked: 1, models: []}, {server: 'gpu', source: 'admin', answers: false, checked: 1, models: []}];
  const codex = [{...engines[1], connected: true, groups}];
  expect(pickable(local, codex)).toBe(true);
  expect(pickable(agents[1], codex)).toBe(false); // not signed in
  expect(pickable({...local, model_server_source: 'admin'}, codex)).toBe(false); // the admin's of that name is another server
  expect(pickable({...local, model_server: 'gpu', model_server_source: 'admin'}, codex)).toBe(false); // doesn't answer
  expect(firstAgent([agents[1], local], codex)!.id).toBe(4);
});

test('a create sends the agent as a number, and none without one', () => {
  const fields = new FormData();
  fields.set('text', ' Add a retry ');
  fields.set('agent', '');
  expect(createBody(fields, [])).toEqual({title: '', base_branch: '', text: 'Add a retry', mode: '', attachments: []});
  fields.set('agent', '3');
  expect(createBody(fields, ['u'])).toMatchObject({agent: 3, attachments: ['u']});
});
