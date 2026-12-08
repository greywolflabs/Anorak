import {reactive} from 'vue';
import {alreadyTakes, alsoTakes, body, kindDraft, newDraft, presetFor, problemsOf, ready, type DeployForm, type DeployResult} from './AddRunnersDialog.utils.ts';

const ubuntu = {labels: ['ubuntu-latest', 'ubuntu-24.04'], from: 'docker.gitea.com/runner-images:ubuntu-24.04', cpu: '2', memory: '3G', lifetime: 'long-lived'};
const form: DeployForm = {
  repo: 'alex/fleet', repo_id: 7, repo_link: '/alex/fleet', new_repo: false, head: 'abc', refused: '',
  presets: [
    {id: 'ubuntu', name: 'ubuntu', fields: ubuntu},
    {id: 'ubuntu-22-04', name: 'ubuntu-22-04', fields: {...ubuntu, labels: ['ubuntu-22.04']}},
    {id: 'custom', name: '', fields: {labels: [], from: '', cpu: '2', memory: '3G', lifetime: 'long-lived'}},
  ],
  kinds: [
    {name: 'ubuntu', count: 3, form: ubuntu, editable: true},
    {name: 'deploy', count: 1, form: null, editable: false},
  ],
};

test('a new kind starts from the first preset the fleet doesn\'t have', () => {
  const d = newDraft(form);
  expect(d.preset).toBe('ubuntu-22-04');
  expect(body(form, d, true, form.kinds)).toMatchObject({name: 'ubuntu-22-04', labels: ['ubuntu-22.04'], repo_id: 7, head: 'abc', check: true});
  expect(newDraft({...form, kinds: []}).count).toBe(3);
  expect(newDraft(reactive(structuredClone(form))).fields.labels).toEqual(['ubuntu-22.04']); // the form is reactive in the dialog
});

test('a kind sends its fields only when they changed, and one the form can\'t show sends its count only', () => {
  const d = kindDraft(form.kinds[0]);
  d.count = 5;
  expect(body(form, d, false, form.kinds)).toEqual({
    repo_id: 7, head: 'abc', count: 5, remove: [], check: false, confirm_limits: false, confirm_capacity: false, template: 'ubuntu',
  });
  d.fields.lifetime = 'per-job';
  expect(body(form, d, false, form.kinds)).toMatchObject({template: 'ubuntu', lifetime: 'per-job', labels: ubuntu.labels});
  const locked = kindDraft(form.kinds[1]);
  locked.fields.cpu = '8';
  expect(body(form, locked, false, form.kinds)).not.toHaveProperty('cpu');
});

test('a clash names the labels whose jobs lose their runner, and the preset that takes them', () => {
  const c = {id: 1, name: 'anorak-container-0123456789ab', label: 'ubuntu-latest', labels: ['ubuntu-latest', 'ubuntu-24.04', 'ubuntu-22.04:docker://x'], busy: false, removable: true, problem: 'p'};
  expect(alsoTakes(c, ubuntu.labels)).toEqual(['ubuntu-22.04']);
  expect(alreadyTakes(c, ubuntu.labels)).toEqual(['ubuntu-latest', 'ubuntu-24.04']);
  expect(presetFor(form.presets, 'ubuntu-22.04')?.id).toBe('ubuntu-22-04');
});

test('Deploy waits for nothing in the way, and the clash box keeps its problems', () => {
  const res: DeployResult = {
    repo: 'alex/fleet', template: 'ubuntu', count: 3, was_count: 0, problems: [], refusals: ['p'], needs: [], removed: [], remove_errors: [],
    clashes: [{id: 1, name: 'x', label: 'ubuntu-latest', labels: [], busy: false, removable: true, problem: 'p'}],
  };
  expect(ready(res)).toBe(false);
  expect(problemsOf(res)).toEqual([]);
  expect(problemsOf({...res, problems: [{file: 'f', field: 'labels', message: 'bad'}]})).toEqual(['labels: bad']);
  expect(ready({...res, refusals: []})).toBe(true);
});
