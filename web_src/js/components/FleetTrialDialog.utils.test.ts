import {pickTemplate, withBranch} from './FleetTrialDialog.utils.ts';

test('withBranch', () => {
  const listed = [{name: 'fleet/b', commit: 'bbb'}, {name: 'fleet/a', commit: 'aaa'}];
  expect(withBranch(listed)).toEqual({branches: listed, branch: 'fleet/b'});
  expect(withBranch(listed, 'fleet/a').branch).toBe('fleet/a');
  expect(withBranch(listed, 'fleet/gone')).toEqual({branches: [{name: 'fleet/gone', commit: ''}, ...listed], branch: 'fleet/gone'});
  expect(withBranch([])).toEqual({branches: [], branch: ''});
});

test('pickTemplate', () => {
  const templates = [{name: 'go', changed: false}, {name: 'maven', changed: true}];
  expect(pickTemplate(templates, 'go')).toBe('go');
  expect(pickTemplate(templates, 'gone')).toBe('maven');
  expect(pickTemplate([{name: 'go', changed: false}])).toBe('go');
  expect(pickTemplate([])).toBe('');
});
