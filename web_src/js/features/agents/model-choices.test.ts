import {effortOptions, matches, modelEfforts, modelGroups, modelOptions, parseValue, serverModelLabel, serverValue, type EngineChoices} from './model-choices.ts';

const texts = {default: 'Default', default_named: 'Default (%[1]s)', unlisted: '%[1]s (not listed)'};
const claude: EngineChoices = {name: 'claude', efforts: ['low', 'high', 'max'], models: [
  {id: 'opus', name: 'Opus 5.5', efforts: ['low', 'high'], default: true},
  {id: 'claude-haiku-4-5', name: 'Haiku 4.5', efforts: []},
]};

test('modelEfforts', () => {
  expect(modelEfforts(claude, '')).toEqual(['low', 'high']); // the default model's
  expect(modelEfforts(claude, 'claude-haiku-4-5')).toEqual([]); // it takes none
  expect(modelEfforts(claude, 'gone')).toEqual(['low', 'high', 'max']); // the engine's
  expect(modelEfforts({...claude, models: []}, '')).toEqual(['low', 'high', 'max']);
  expect(modelEfforts(undefined, 'opus')).toEqual([]);
});

test('modelOptions', () => {
  expect(modelOptions(claude, 'opus', texts)).toEqual([
    {value: '', label: 'Default (Opus 5.5)'},
    {value: 'opus', label: 'Opus 5.5', model: 'opus'},
    {value: 'claude-haiku-4-5', label: 'Haiku 4.5', model: 'claude-haiku-4-5'},
  ]);
  expect(modelOptions(claude, 'gpt-5', texts, true)).toEqual([
    {value: 'opus', label: 'Opus 5.5', model: 'opus'},
    {value: 'claude-haiku-4-5', label: 'Haiku 4.5', model: 'claude-haiku-4-5'},
    {value: 'gpt-5', label: 'gpt-5 (not listed)', model: 'gpt-5', unlisted: true},
  ]);
  expect(modelOptions(undefined, '', texts)).toEqual([{value: '', label: 'Default'}]);
});

test('effortOptions', () => {
  expect(effortOptions(['low', 'high'], 'high', texts)).toEqual([{value: '', label: 'Default'}, {value: 'low', label: 'low'}, {value: 'high', label: 'high'}]);
  expect(effortOptions(['low'], 'max', texts, (e) => `${e} effort`)).toEqual([
    {value: '', label: 'Default'}, {value: 'low', label: 'low effort'}, {value: 'max', label: 'max effort (not listed)', unlisted: true},
  ]);
  expect(effortOptions([], '', texts)).toEqual([]);
});

test('matches', () => {
  const haiku = {value: 'claude:claude-haiku-4-5', label: 'Haiku 4.5', model: 'claude-haiku-4-5'};
  expect(matches(haiku, 'haiku')).toBe(true);
  expect(matches(haiku, '4-5')).toBe(true);
  expect(matches(haiku, 'claude:')).toBe(false); // not by the picker's own value
  expect(matches({value: 'list:0', label: 'Claude · opus · high effort'}, 'list')).toBe(false);
  expect(matches({value: 'opus', label: 'Opus 5.5'}, 'son')).toBe(false);
  expect(matches({value: 'opus', label: 'Opus 5.5'}, ' ')).toBe(true);
});

test('modelGroups', () => {
  const serverTexts = {...texts, sign_in: '%[1]s sign-in', yours: 'Yours', admin: 'From your admin'};
  const qwen = {id: 'qwen3-coder:30b', name: 'qwen3-coder:30b', efforts: []};
  const withServers: EngineChoices = {...claude, groups: [
    {server: 'gpu', source: 'own', answers: true, checked: 100, models: [qwen]},
    {server: 'gpu', source: 'admin', answers: false, checked: 90, models: [{id: 'glm-4.6', name: 'glm-4.6', efforts: []}]},
  ]};
  const own = {model: 'qwen3-coder:30b', server: 'gpu', source: 'own'};
  expect(serverValue(own)).toBe('qwen3-coder:30b@own:gpu');
  expect(parseValue('qwen3-coder:30b@admin:GPU: big')).toEqual({model: 'qwen3-coder:30b', source: 'admin', server: 'GPU: big'});
  expect(parseValue('opus')).toEqual({model: 'opus', server: '', source: ''});
  expect(modelGroups('Claude', claude, {model: 'opus', server: '', source: ''}, serverTexts)).toEqual([{label: 'Claude', options: modelOptions(claude, 'opus', texts)}]);
  const groups = modelGroups('Claude', withServers, own, serverTexts);
  expect(groups.map((g) => [g.label, g.badge, g.checked])).toEqual([['Claude sign-in', undefined, undefined], ['gpu', 'Yours', undefined], ['gpu', 'From your admin', 90]]);
  expect(groups[0].options[0]).toEqual({value: '', label: 'Default (Opus 5.5)'}); // the sign-in's default isn't the server model picked
  expect(groups[1].options).toEqual([{value: 'qwen3-coder:30b@own:gpu', label: 'qwen3-coder:30b', model: 'qwen3-coder:30b', server: 'gpu', disabled: false}]);
  expect(groups[2].options[0]).toMatchObject({value: 'glm-4.6@admin:gpu', disabled: true}); // the admin's gpu doesn't answer
  const gone = modelGroups('Claude', claude, {model: 'qwen3', server: 'home-ollama', source: 'own'}, serverTexts);
  expect(gone[1]).toEqual({label: 'home-ollama', badge: 'Yours', source: 'own', checked: 0, options: [
    {value: 'qwen3@own:home-ollama', label: 'qwen3 (not listed)', model: 'qwen3', server: 'home-ollama', unlisted: true},
  ]}); // a saved pick of a server that's gone stays as it is
  expect(serverModelLabel(withServers, own)).toBe('qwen3-coder:30b · gpu');
});
