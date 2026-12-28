import {showProgress} from './admin-upgrade.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn(), POST: vi.fn()}));
vi.mock('../modules/worker.ts', () => ({onUserEvent: vi.fn()}));

const row = (done: string, from = '', restore = false) => `<li${restore ? ' class="tw-hidden" data-only-from' : ''} data-from="${from}" data-done="${done}"><span data-now="${done} now" data-past="${done}"></span></li>`;

test('the current step follows the helper, and a restore takes over from the upgrade', () => {
  document.body.innerHTML = `<div class="admin-upgrade-progress"><ul class="admin-upgrade-steps">${row('downloaded')}${row('stopped', 'stopping')}${row('backed-up', 'stopping')}${row('switched')}${row('started')}${row('finished', 'restoring', true)}</ul></div>`;
  const page = document.querySelector<HTMLElement>('.admin-upgrade-progress')!;
  const now = () => [...page.querySelectorAll('li.now')].map((li) => li.getAttribute('data-done'));
  const done = () => [...page.querySelectorAll('li.done')].map((li) => li.getAttribute('data-done'));

  showProgress(page, {state: 'running', version: '0.3.0-beta.5', outcome: 'running', steps: ['accepted', 'downloaded', 'stopping'], html: ''});
  expect(done()).toEqual(['downloaded']);
  expect(now()).toEqual(['stopped']);
  showProgress(page, {state: 'running', version: '0.3.0-beta.5', outcome: 'running', steps: ['accepted', 'downloaded', 'stopping', 'stopped'], html: ''});
  expect(done()).toEqual(['downloaded', 'stopped']);
  expect(page.querySelector('li.now span')!.textContent).toBe('backed-up now…');

  showProgress(page, {state: 'running', version: '0.3.0-beta.5', outcome: 'running', steps: ['accepted', 'downloaded', 'stopping', 'backed-up', 'switched', 'restoring'], html: ''});
  expect(done()).toEqual(['downloaded', 'stopped', 'backed-up', 'switched']);
  expect(now()).toEqual(['finished']);
});
