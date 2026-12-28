import {Idiomorph} from 'idiomorph';
import {page} from 'vitest/browser';
import {askText, composeKey, initAgentsHome, overviewKey} from './agents-home.ts';
import type {StartRepo} from './agents-home-composer.ts';
import {localUserSettings} from '../modules/user-settings.ts';

const picks: Array<(repo: StartRepo | undefined) => void> = [];
const morphed: Array<() => void> = [];
vi.mock('./agents-home-composer.ts', () => ({initHomeComposer: (_wrap: HTMLElement, onPick: (repo: StartRepo | undefined) => void) => {
  picks.push(onPick);
  return {reconcile: () => {}, add: () => {}};
}}));
vi.mock('./agents/live-fragment.ts', () => ({liveFragment: (_el: HTMLElement, _url: string, _events: string[], onMorph: () => void) => {
  morphed.push(onMorph);
  return vi.fn();
}}));

const removed: Array<(done: boolean) => void> = [];
vi.mock('./agents/focus.ts', () => ({focusEvent: 'agent-focus', setFocus: () => new Promise((resolve) => { removed.push(resolve) })}));

const press = (key: string, more: Partial<KeyboardEvent> = {}, target: Element = document.body) =>
  composeKey({key, target, ctrlKey: false, altKey: false, metaKey: false, isComposing: false, defaultPrevented: false, ...more});

test('/ goes to the prompt box, but not while typing, with a modifier, or from the box and the sidebar', () => {
  expect([press('/'), press('j'), press('e'), press('Enter')]).toEqual([true, false, false, false]);
  expect(press('/', {ctrlKey: true})).toBe(false);
  document.body.innerHTML = '<textarea></textarea><div id="agents-home-composer"><div class="ui dropdown" tabindex="0"></div></div><aside id="agent-sidebar"><a href="/a/b/agents/1">Task</a></aside>';
  for (const el of document.querySelectorAll('textarea, .ui.dropdown, #agent-sidebar a')) expect(press('/', {}, el)).toBe(false);
});

const content = (open = false) => `<div class="agents-home-grid">
  <h1 id="agents-home-ask" data-ask="What should we build in %s?" data-ask-any="What should we build?">What should we build in repo1?</h1>
  <div id="agents-home-composer"></div>
  <button type="button" class="agents-home-tab" data-overview-toggle aria-controls="agents-home-overview" aria-expanded="${open}">Overview</button>
  <aside id="agents-home-overview"><div class="agents-home-side-head"><button type="button" class="agents-home-side-x" data-overview-toggle aria-expanded="${open}">x</button></div><a href="#">row</a></aside>
</div>`;

const setUp = () => {
  picks.length = 0;
  morphed.length = 0;
  document.body.innerHTML = `<div id="agents-home-content" data-url="/user/agents/home">${content()}</div>`;
  initAgentsHome();
  return document.querySelector<HTMLElement>('#agents-home-content')!;
};

test('the question names what the prompt box picks', () => {
  setUp();
  const ask = document.querySelector<HTMLElement>('#agents-home-ask')!;
  picks[0]({id: 2, name: 'user2/repo2', short: 'repo2'} as StartRepo);
  expect(ask.textContent).toBe('What should we build in repo2?');
  picks[0](undefined);
  expect(ask.textContent).toBe('What should we build?');
  expect(askText(ask, {short: 'General <Questions>'} as StartRepo)).toBe('What should we build in General <Questions>?');
});

test('Overview opens and closes from its tab and its button, is remembered, and stays open across a refresh', async () => {
  await page.viewport(1280, 900);
  localUserSettings.setBoolean(overviewKey, false);
  const el = setUp();
  const tab = el.querySelector<HTMLButtonElement>('.agents-home-tab')!;
  tab.click();
  expect(el.classList.contains('overview-open')).toBe(true);
  expect(tab.getAttribute('aria-expanded')).toBe('true');
  expect(localUserSettings.getBoolean(overviewKey)).toBe(true);
  Idiomorph.morph(el, content(), {morphStyle: 'innerHTML'}); // the server draws it closed
  morphed[0]();
  expect(el.classList.contains('overview-open')).toBe(true);
  expect(el.querySelector('.agents-home-tab')!.getAttribute('aria-expanded')).toBe('true');
  const row = el.querySelector<HTMLElement>('#agents-home-overview a')!;
  row.focus();
  row.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}));
  expect(el.classList.contains('overview-open')).toBe(false);
  expect(document.activeElement).toBe(el.querySelector('.agents-home-tab'));
  expect(localUserSettings.getBoolean(overviewKey)).toBe(false);
  el.querySelector<HTMLButtonElement>('.agents-home-tab')!.click();
  el.querySelector<HTMLButtonElement>('.agents-home-side-x')!.click();
  expect(el.classList.contains('overview-open')).toBe(false);
});

test('on a phone Overview opens full screen only when asked, which a computer doesn\'t take as its choice', async () => {
  await page.viewport(414, 896);
  localUserSettings.setBoolean(overviewKey, true);
  const el = setUp();
  expect(el.classList.contains('overview-open')).toBe(false);
  el.querySelector<HTMLButtonElement>('.agents-home-tab')!.click();
  expect(el.classList.contains('overview-open')).toBe(true);
  el.querySelector<HTMLButtonElement>('.agents-home-side-x')!.click();
  expect(localUserSettings.getBoolean(overviewKey)).toBe(true);
});

test('a chip\'s × leaves the keyboard on the next chip\'s ×, found again after a refresh redrew the chips, else on the prompt box', async () => {
  const chip = (id: number) => `<span class="agents-home-focus-chip"><button type="button" class="agents-home-focus-x" id="agents-home-focus-x-${id}" data-focus-remove="${id}">×</button></span>`;
  const el = setUp();
  el.querySelector('.agents-home-grid')!.insertAdjacentHTML('afterbegin', `<div class="agents-home-focus" data-failed="failed">${chip(1)}${chip(2)}</div><textarea id="agents-home-text"></textarea>`);
  const x = (id: number) => document.querySelector<HTMLElement>(`#agents-home-focus-x-${id}`)!;
  x(1).focus();
  x(1).click();
  Idiomorph.morph(el.querySelector('.agents-home-focus')!, chip(2), {morphStyle: 'innerHTML'}); // the refresh lands first
  removed.shift()!(true);
  await vi.waitFor(() => expect(document.activeElement).toBe(x(2)));
  x(2).click();
  removed.shift()!(true);
  await vi.waitFor(() => expect(document.activeElement!.id).toBe('agents-home-text'));
});
