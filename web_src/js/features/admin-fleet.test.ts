import {createElementFromHTML, morphElementWithProtection} from '../utils/dom.ts';
import {readFleetState, restoreFleetState, showStopError} from './admin-fleet.ts';

const status = (commit: string) => `<div id="fleet-status">
  <form class="fl-apply" data-commit="${commit}">
    <input type="checkbox" name="confirm_limits" required><input type="checkbox" name="confirm_capacity" required>
    <button type="submit" disabled>Apply</button>
  </form>
  <details data-fleet-key="tpl-go"><summary>go</summary>its runners</details>
</div>`;

test('a poll keeps the ticks while the commit stays and the open rows', () => {
  document.body.innerHTML = status('abc');
  let el = document.querySelector('#fleet-status')!;
  const poll = (commit: string) => {
    const state = readFleetState(el);
    el = morphElementWithProtection(el, createElementFromHTML(status(commit)), {morphStyle: 'outerHTML'});
    restoreFleetState(el, state);
  };
  const box = (name: string) => el.querySelector<HTMLInputElement>(`[name=${CSS.escape(name)}]`)!;
  box('confirm_limits').checked = true;
  el.querySelector('details')!.open = true;
  poll('abc');
  expect(box('confirm_limits').checked).toBe(true);
  expect(el.querySelector('details')!.open).toBe(true);
  expect(el.querySelector('button')!.disabled).toBe(true); // a box is still needed

  box('confirm_capacity').checked = true;
  poll('abc');
  expect(el.querySelector('button')!.disabled).toBe(false);

  poll('def'); // the head moved: its changes need confirming again
  expect([box('confirm_limits').checked, box('confirm_capacity').checked]).toEqual([false, false]);
  expect(el.querySelector('button')!.disabled).toBe(true);
  expect(el.querySelector('details')!.open).toBe(true);
});

test('a failed Stop stays on its row while the trial keeps its state', () => {
  const page = (state: string) => `<div id="fleet-status"><div data-trial="7" data-trial-state="${state}"><button data-fleet-stop>Stop</button></div></div>`;
  document.body.innerHTML = page('run running');
  let el = document.querySelector('#fleet-status')!;
  const poll = (state: string) => {
    const saved = readFleetState(el);
    el = morphElementWithProtection(el, createElementFromHTML(page(state)), {morphStyle: 'outerHTML'});
    restoreFleetState(el, saved);
  };
  const error = () => el.querySelector('[data-fleet-stop-error]')?.textContent ?? '';
  showStopError(el.querySelector('[data-trial]')!, 'the trial has ended already');
  showStopError(el.querySelector('[data-trial]')!, 'the trial has ended already'); // once, however often it fails
  expect(el.querySelectorAll('[data-fleet-stop-error]')).toHaveLength(1);
  poll('run running');
  expect(error()).toBe('the trial has ended already');
  poll('mute stopped');
  expect(error()).toBe('');
});
