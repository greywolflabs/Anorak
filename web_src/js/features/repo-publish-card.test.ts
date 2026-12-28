import {publishBusy, publishShownState, renderPublishCard, shellArg} from './repo-publish-card.ts';
import type {PublishState} from './repo-publish-card.ts';

const texts: Record<string, string> = {
  state_published: 'Published', state_paused: 'Published · paused', state_pushing: 'Published · pushing…',
  state_stopping: 'Stopping', sync_default: 'Every push to %s, and tags', last_push: 'last push %s',
  never_pushed: 'not pushed yet', pushes_as_you: 'pushes as %s, with your %s sign-in',
  pushes_as_user: "pushes as %s, with %s's %s sign-in", push_now: 'Push now', change: 'Change',
  stop: 'Stop publishing', stop_hint: 'Stop leaves GitHub alone.', publish_again: 'Publish again',
  diverged_how: 'By hand:', diverged_private: 'GitHub asks you to sign in.', diverged_after: 'Then it carries on.',
  not_secret: 'Not a secret', commit_message: 'commit message', more_findings: 'and %d more',
  push_without_check: 'Push once without the check', tags_not_moved: 'Tags not moved on %s: %s',
  branch_commits: 'On %s, %s has %d commit(s):', more_commits: 'and %d more', commits_unreadable: "Can't read %s's commits on %s.",
  bring_in: 'Bring them in', bringing_in: 'Bringing them in…', see_commits: 'See the commits',
  not_merged: "Couldn't: %s. By hand:", conflict_files: 'Both sides: %s', by_hand: 'Do it by hand',
  take_over: 'Use my sign-in', take_over_hint: 'Yours from now on.',
  state_getting_ready: 'Published · getting ready', state_held: 'Published · held', before_line: 'before each push: %s, runs as %s',
  before_default_model: '%s · its default model', attempt_running: 'Agent running on %s new commit(s) of %s · %s · pushes when done',
  attempt_running_tag: 'Agent checking %s · %s', attempt_starting: 'About to check %s.', attempt_said_no: 'The agent said no to %s: “%s” Nothing was pushed.',
  attempt_held: '%s is held: %s', attempt_waiting: 'Yes to %s; it goes next.', attempt_skipped: '%s went: %s let it go, %s.',
  watch_it: 'Watch it', see_what_it_said: 'See what it said', see_the_run: 'See the run', skip_this_time: 'Skip this time',
  push_anyway: 'Push anyway', check_again_attempt: 'Check again', run_it_as_me: 'Run it as me', actions_settings: 'Actions settings',
  before_line_commits: 'before each push: %s, runs as %s, may add commits', attempt_running_task: 'Agent working on %s new commit(s) of %s · %s',
  see_its_task: 'See its task', attempt_branch_kept: 'Its branch %s is kept.', attempt_landed: 'The agent added commits to %s in task %s.',
};
const opts = {texts, me: 'alice', defaultBranch: 'main'};
const base: PublishState = {
  published: true, owner: 'octo', name: 'app', url: 'https://github.com/octo/app', sync: 'default',
  state: 'published', last_push: '2026-12-26T10:00:00Z', pushes_as: 'octo-gh', pushes_with: 'account', pushes_for: 'alice',
};

function card(state: PublishState): HTMLElement {
  document.body.innerHTML = renderPublishCard(state, opts);
  return document.body;
}

const actions = (el: HTMLElement) => Array.from(el.querySelectorAll('button[data-action]'), (b) => b.getAttribute('data-action'));

test('published: the address, how it keeps up to date, whose sign-in and the three buttons', () => {
  const el = card(base);
  expect(el.querySelector('a')!.getAttribute('href')).toBe('https://github.com/octo/app');
  expect(el.textContent).toContain('Every push to main, and tags · last push');
  expect(el.textContent).toContain('pushes as octo-gh, with your GitHub sign-in');
  expect(el.querySelector('relative-time')!.getAttribute('datetime')).toBe('2026-12-26T10:00:00Z');
  expect(actions(el)).toEqual(['push', 'change', 'stop']);
  expect(card({...base, pushes_for: 'bob'}).textContent).toContain("with bob's GitHub sign-in");
});

test('published on a GitLab: its address, and its name where the card names the host', () => {
  const gitlab: PublishState = {...base, host: 'gitlab', base_url: 'https://git.example.com', host_name: 'GitLab', address: 'git.example.com',
    url: 'https://git.example.com/acme/web/app', owner: 'acme/web', state: 'paused', reason: 'diverged',
    branches: [{name: 'main', ours: 'a', theirs: 'b', commit_count: 2, commits: []}]};
  const el = card(gitlab);
  expect(el.querySelector('a')!.textContent).toContain('git.example.com/acme/web/app');
  expect(el.textContent).toContain('pushes as octo-gh, with your GitLab sign-in');
  expect(el.textContent).toContain('On main, GitLab has 2 commit(s):');
  expect(el.querySelector('pre')!.textContent).toBe('git switch main\ngit pull https://git.example.com/acme/web/app.git main\ngit push origin main');
});

test('paused diverged: the message and the commands per branch, with the private hint', () => {
  const el = card({...base, state: 'paused', reason: 'diverged', private: true, message: 'github has commits Anorak doesn\'t on 1 branch(es)',
    branches: [{name: 'main', ours: 'a', theirs: 'b'}]});
  expect(el.querySelector('.message')!.textContent).toBe('Github has commits Anorak doesn\'t on 1 branch(es).');
  expect(el.querySelector('pre')!.textContent).toBe('git switch main\ngit pull https://github.com/octo/app.git main\ngit push origin main');
  expect(el.textContent).toContain('GitHub asks you to sign in.');
});

test('paused secrets: each finding has Not a secret, never the secret; markup in values is escaped', () => {
  const el = card({...base, state: 'paused', reason: 'secrets', message: 'found one: nothing was pushed', more_findings: 2,
    findings: [{rule: 'aws', rule_name: 'AWS key <b>', path: 'a.env', line: 3, commit: '0123456789abcdef'}, {rule: 'pw', rule_name: '', path: '', line: 1, commit: 'fedcba9876'}]});
  expect(actions(el)).toEqual(['not-secret', 'not-secret', 'push', 'change', 'stop']);
  expect(el.querySelector('b')).toBeNull();
  expect(el.textContent).toContain('a.env:3 · 0123456789');
  expect(el.textContent).toContain('commit message');
  expect(el.textContent).toContain('and 2 more');
});

test('paused host_gone offers Publish again instead of Push now; check_failed offers the one push without it', () => {
  expect(actions(card({...base, state: 'paused', reason: 'host_gone', message: 'gone', publish_again_allowed: true}))).toEqual(['publish-again', 'change', 'stop']);
  expect(actions(card({...base, state: 'paused', reason: 'check_failed', message: 'x'}))).toEqual(['push', 'push-without-check', 'change', 'stop']);
});

test('stopping has no buttons and is busy; pushing hides the last push', () => {
  const stopping = {...base, state: 'stopping'};
  expect(actions(card(stopping))).toEqual([]);
  expect(publishBusy(stopping)).toBe(true);
  expect(publishBusy(base)).toBe(false);
  expect(card({...base, state: 'pushing'}).textContent).not.toContain('last push');
  expect(card({...base, tags_not_moved: ['v1', 'v2']}).textContent).toContain('Tags not moved on GitHub: v1, v2');
});

test('a branch name with shell characters is quoted in the commands', () => {
  expect(shellArg('feature/x-1.2')).toBe('feature/x-1.2');
  expect(shellArg("a;rm$(x)'b")).toBe(`'a;rm$(x)'\\''b'`);
  const el = card({...base, state: 'paused', reason: 'diverged', message: 'm', branches: [{name: 'x;y', ours: 'a', theirs: 'b'}]});
  expect(el.querySelector('pre')!.textContent).toBe("git switch 'x;y'\ngit pull https://github.com/octo/app.git 'x;y'\ngit push origin 'x;y'");
});

test('paused diverged: each branch lists GitHub\'s commits with Bring them in and See the commits; pressing disables it', () => {
  const branches = [
    {name: 'main', ours: 'a', theirs: 'b', commit_count: 32, compare_url: 'https://github.com/octo/app/compare/c...b',
      commits: [{sha: '0123456789abcdef', summary: 'Merge pull request #7 <b>', author: 'Bo'}]},
    {name: 'dev', ours: 'c', theirs: 'd', fetch_failed: true},
  ];
  const el = card({...base, state: 'paused', reason: 'diverged', message: 'm', branches});
  expect(el.textContent).toContain('On main, GitHub has 32 commit(s):');
  expect(el.textContent).toContain('Merge pull request #7 <b>');
  expect(el.querySelector('b')).toBeNull();
  expect(el.textContent).toContain('0123456789 · Bo');
  expect(el.textContent).toContain('and 31 more');
  expect(el.textContent).toContain("Can't read GitHub's commits on dev.");
  const bring = Array.from(el.querySelectorAll<HTMLButtonElement>('button[data-action="bring-in"]'));
  expect(bring.map((b) => [b.getAttribute('data-branch'), b.getAttribute('data-theirs')])).toEqual([['main', 'b'], ['dev', 'd']]);
  expect(el.querySelector('a.button')!.getAttribute('href')).toBe('https://github.com/octo/app/compare/c...b');
  expect(el.querySelector('details > summary')!.textContent).toBe('Do it by hand');

  document.body.innerHTML = renderPublishCard({...base, state: 'paused', reason: 'diverged', message: 'm', branches}, opts, 'main');
  const pressed = Array.from(document.querySelectorAll<HTMLButtonElement>('button[data-action="bring-in"]'));
  expect(pressed.map((b) => [b.textContent, b.disabled])).toEqual([['Bringing them in…', true], ['Bring them in', true]]);
});

test('a branch Bring them in couldn\'t merge says why, lists the conflicts and shows its commands', () => {
  const el = card({...base, state: 'paused', reason: 'diverged', message: 'm', branches: [
    {name: 'main', ours: 'a', theirs: 'b', commits: [], not_merged: 'conflict', not_merged_message: "GitHub's main and Anorak's change the same lines", conflicts: ['a.go', 'b.go']},
  ]});
  const warn = el.querySelectorAll('.warning.message')[1];
  expect(warn.textContent).toContain("Couldn't: GitHub's main and Anorak's change the same lines. By hand:");
  expect(warn.textContent).toContain('Both sides: a.go, b.go');
  expect(warn.querySelector('pre')!.textContent).toBe('git switch main\ngit pull https://github.com/octo/app.git main\ngit push origin main');
});

test('a sign-in pause offers Use my sign-in first, then Publish again', () => {
  const el = card({...base, state: 'paused', reason: 'no_admin', message: 'x', publish_again_allowed: true, take_over_allowed: true});
  expect(actions(el)).toEqual(['take-over', 'publish-again', 'push', 'change', 'stop']);
  expect(el.querySelector('button[data-action="publish-again"]')!.classList.contains('primary')).toBe(false);
  expect(el.textContent).toContain('Yours from now on.');
});

test('before each push: getting ready shows the agent at work with Watch it and Skip this time, for that attempt', () => {
  const agent = {kind: 'agent', engine: 'claude', model: 'opus', runs_as: 'alice'};
  const running = {...base, before_push: agent, attempts: [{ref: 'refs/heads/main', name: 'main', attempt: 'k1', object: 'c1', commit: 'c1',
    state: 'running', commit_count: 3, started_at: '2026-12-26T10:00:00Z', run_url: '/octo/app/actions/runs/7'}]};
  const el = card(running);
  expect(publishShownState(running)).toBe('getting_ready');
  expect(publishBusy(running)).toBe(true);
  expect(el.querySelector('.repo-publish-state')!.textContent).toBe('Published · getting ready');
  expect(el.textContent).toContain('before each push: Claude · opus, runs as alice');
  expect(el.textContent).toContain('Agent running on 3 new commit(s) of main');
  expect(el.querySelector('a.button')!.getAttribute('href')).toBe('/octo/app/actions/runs/7');
  const skip = el.querySelector('button[data-action="skip"]')!;
  expect([skip.getAttribute('data-ref'), skip.getAttribute('data-attempt')]).toEqual(['refs/heads/main', 'k1']);
});

test('before each push: a no holds with the agent\'s reason, escaped; other holds say why and offer what fixes them', () => {
  const agent = {kind: 'agent', engine: 'claude', runs_as: 'bob'};
  const held = (reason: string, message: string) => ({...base, before_push: agent, attempts: [{ref: 'refs/heads/main', name: 'main',
    attempt: 'k2', object: 'c2', commit: 'c2', state: 'held', reason, message, run_url: '/r/8'}]});
  const no = held('said_no', 'A TODO in <b>save</b>');
  const el = card(no);
  expect(publishShownState(no)).toBe('held');
  expect(publishBusy(no)).toBe(false);
  expect(el.querySelector('b')).toBeNull();
  expect(el.textContent).toContain('The agent said no to main: “A TODO in <b>save</b>.” Nothing was pushed.');
  expect(el.querySelector('a.button')!.textContent).toBe('See what it said');
  expect(actions(el)).toEqual(['push-anyway', 'check-again', 'push', 'change', 'stop']);
  expect(el.textContent).toContain('Claude · its default model');

  const runsAs = card(held('runs_as', "bob isn't an admin here any more"));
  expect(actions(runsAs)).toEqual(['run-as-me', 'push-anyway', 'check-again', 'push', 'change', 'stop']);
  expect(runsAs.textContent).toContain("main is held: Bob isn't an admin here any more.");
});

test('before each push: an attempt let through says who did it; an approved one waiting for Push now says so', () => {
  const agent = {kind: 'agent', engine: 'codex', runs_as: 'alice'};
  const a = {ref: 'refs/tags/v1', name: 'v1', attempt: 'k3', object: 'o', commit: 'c', state: 'passed'};
  expect(card({...base, before_push: agent, attempts: [{...a, decision: 'pushed_anyway', decided_by: 'alice', decided_at: '2026-12-26T10:00:00Z'}]}).textContent).toContain('v1 went: alice let it go');
  const waiting = {...base, sync: 'manual', before_push: agent, attempts: [{...a, waiting_to_send: true}]};
  expect(card(waiting).textContent).toContain('Yes to v1; it goes next.');
  expect(publishShownState(waiting)).toBe('published');
});

test('before each push: an agent that may add commits works in a task, and its branch stays when protection holds them', () => {
  const agent = {kind: 'agent', engine: 'claude', mode: 'commits', runs_as: 'alice', warning: "Branch protection doesn't let alice push to <main>"};
  const a = {ref: 'refs/heads/main', name: 'main', attempt: 'k4', object: 'c4', commit: 'c4', task: 12, run_url: '/octo/app/agents/12'};
  const running = card({...base, before_push: agent, attempts: [{...a, state: 'running', commit_count: 2, started_at: '2026-12-26T10:00:00Z'}]});
  expect(running.textContent).toContain('before each push: Claude · its default model, runs as alice, may add commits');
  expect(running.querySelector('.repo-publish-warning')!.textContent).toBe("Branch protection doesn't let alice push to <main>");
  expect(running.textContent).toContain('Agent working on 2 new commit(s) of main');
  expect(running.querySelector('a.button')!.getAttribute('href')).toBe('/octo/app/agents/12');

  const held = card({...base, before_push: agent, attempts: [{...a, state: 'held', reason: 'protected', message: "Branch protection refused the agent's commits", branch: 'publish-<x>'}]});
  expect(held.textContent).toContain('Its branch publish-<x> is kept.');
  expect(held.querySelector('a.button')!.textContent).toBe('See its task');
  expect(actions(held)).toEqual(['push-anyway', 'check-again', 'push', 'change', 'stop']);

  const landed = card({...base, before_push: agent, attempts: [{...a, state: 'passed', landed: 'l1'}]});
  expect(landed.querySelector('.repo-publish-landed')!.textContent).toBe('The agent added commits to main in task #12.');
  expect(landed.querySelector('.repo-publish-landed a')!.getAttribute('href')).toBe('/octo/app/agents/12');
});
