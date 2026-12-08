import {effortOptions, matches, modelEfforts, modelOptions, type EngineChoices} from './model-choices.ts';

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
