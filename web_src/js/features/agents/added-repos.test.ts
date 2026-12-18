import {addBody, mergeWait, moved, pickLabel, repoPickerUrl, repoRows, runProgress, type RepoPick} from './added-repos.ts';
import type {GitTaskRepo, TaskGit} from './task-git.ts';

const texts: Record<string, string> = {
  repos_wait_hidden: 'hidden', repos_wait_no_pull: 'no pull %[1]s', repos_wait_closed: 'closed %[1]s #%[2]d',
  repos_wait_conflict: 'conflict %[1]s %[2]s', repos_wait_failed: 'failed %[1]s', repos_wait_checks: 'checks %[1]s',
  repos_why_no_push: 'no push', repos_why_private_home_open: '%[1]s is open', repos_why_other: 'other',
  repos_vis_public: 'public', repos_vis_private: 'private', repos_label_more_open: '%[1]s · plain', repos_label_same: '%[1]s · same',
};

const added = (id: number, name: string, extra: Partial<GitTaskRepo> = {}): GitTaskRepo => ({
  repo: `acme/${name}`, repo_id: id, repo_url: '', branch: `orders/task/1-x`, url: '', base: 'main', compare_url: '', state: 'ready',
  position: id, ahead: 1, behind: 0, ...extra,
});
const pull = (index: number, state = 'open', checks = 'success') => ({index, title: '', state, url: `/pulls/${index}`, checks, approvals: 0, changes_requested: 0});

function git(repos: GitTaskRepo[], order: number[], extra: Partial<TaskGit> = {}): TaskGit {
  return {
    branch: {name: 'task/1-x', base: 'main', state: 'ok', head_sha: '', ahead: 3, behind: 0, url: '', base_url: '', compare_url: '', commits_url: ''},
    commits: [], more: 0, settling: false, pull: pull(12), merge: {state: 'clean', files: [], more_files: false},
    repos, merge_all: {order, complete: true, may_reorder: true}, ...extra,
  };
}

test('repoRows follows the merge order, home among them', () => {
  const rows = repoRows(git([added(2, 'ledger', {pull: pull(7)}), added(3, 'web')], [3, 1, 2]), 1, 'acme/orders');
  expect(rows.map((r) => [r.name, r.home])).toEqual([['web', false], ['orders', true], ['ledger', false]]);
  expect(rows[1].mergeable).toBe(true);
  // a repo the order doesn't name yet goes last, home first of those
  expect(repoRows(git([added(2, 'ledger')], []), 1, 'acme/orders').map((r) => r.name)).toEqual(['orders', 'ledger']);
});

test('mergeWait names the first thing that keeps Merge all off', () => {
  const wait = (repos: GitTaskRepo[], extra: Partial<TaskGit> = {}) => {
    const g = git(repos, [1, ...repos.map((r) => r.repo_id)], extra);
    return mergeWait(repoRows(g, 1, 'acme/orders'), g.merge_all, texts);
  };
  expect(wait([added(2, 'ledger', {pull: pull(7)})])).toBe('');
  expect(wait([added(2, 'ledger')])).toBe('no pull ledger');
  expect(wait([added(2, 'ledger', {ahead: 0})])).toBe(''); // nothing to merge there
  expect(wait([added(2, 'ledger', {pull: pull(7, 'closed')})])).toBe('closed ledger #7');
  expect(wait([added(2, 'ledger', {pull: pull(7, 'open', 'pending')})])).toBe('checks ledger');
  expect(wait([added(2, 'ledger', {pull: pull(7, 'open', 'failure')})])).toBe('failed ledger');
  expect(wait([added(2, 'ledger', {pull: pull(7), merge: {state: 'conflict', files: [], more_files: false}})])).toBe('conflict ledger main');
  expect(wait([added(2, 'ledger', {pull: pull(7)})], {merge_all: {order: [], complete: false, may_reorder: false}})).toBe('hidden');
});

test('moved and runProgress', () => {
  expect(moved([1, 2, 3], 0, 2)).toEqual([2, 3, 1]);
  expect(moved([1, 2, 3], 2, 0)).toEqual([3, 1, 2]);
  const g = git([added(2, 'ledger', {pull: pull(7, 'merged')}), added(3, 'web', {pull: pull(30)})], [1, 2, 3], {pull: pull(12, 'merged')});
  expect(runProgress(repoRows(g, 1, 'acme/orders'), {...g.merge_all!, merged: ['acme/orders', 'acme/ledger']})).toEqual({done: 2, total: 3});
});

test('a more open repo sends its name and the name it was shown', () => {
  const pick: RepoPick = {id: 3, full_name: 'acme/web', owner: 'acme', name: 'web', visibility: 'public', more_open: true, public_name: '17-refunds'};
  expect(addBody({pick, name: ''}, 'refunds')).toEqual({repo: 'acme/web', name: 'refunds', expect: '17-refunds'});
  expect(addBody({pick: {...pick, more_open: false}, name: 'x'}, 'refunds')).toEqual({repo: 'acme/web'});
  expect(pickLabel(pick, texts, 'acme/orders')).toBe('public · plain');
  expect(pickLabel({...pick, more_open: false, visibility: 'private'}, texts, 'acme/orders')).toBe('private · same');
  expect(pickLabel({...pick, why_not: 'private_home_open'}, texts, 'acme/orders')).toBe('orders is open');
  expect(pickLabel({...pick, why_not: 'new_reason'}, texts, 'acme/orders')).toBe('other');
});

test('repoPickerUrl', () => {
  const pick: RepoPick = {id: 3, full_name: 'acme/web', owner: 'acme', name: 'web', visibility: 'public'};
  expect(repoPickerUrl('/sub', {home: 1, task: 4, q: 'bill', picked: [{pick, name: 'my name'}], text: 'Add refunds\nmore', issues: [5, 6]}))
    .toBe('/sub/user/agents/repo-picker?home=1&task=4&q=bill&pick=3%3Amy+name&text=Add+refunds&issues=5%2C6');
});
