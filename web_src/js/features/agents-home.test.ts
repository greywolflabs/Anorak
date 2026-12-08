import {inboxKey} from './agents-home.ts';

const press = (key: string, more: Partial<KeyboardEvent> = {}, target: Element = document.body) =>
  inboxKey({key, target, ctrlKey: false, altKey: false, metaKey: false, isComposing: false, defaultPrevented: false, ...more});

test('the inbox keys move, open and complete, but not while typing or with a modifier', () => {
  expect([press('j'), press('k'), press('Enter'), press('e'), press('x')]).toEqual(['next', 'prev', 'open', 'done', null]);
  expect(press('j', {ctrlKey: true})).toBeNull();
  expect(press('e', {isComposing: true})).toBeNull();
  const input = document.createElement('textarea');
  document.body.append(input);
  expect(press('j', {}, input)).toBeNull();
});

test('/ goes to the prompt box, whose own keys stay its own', () => {
  expect(press('/')).toBe('compose');
  document.body.innerHTML = '<div id="agents-home-composer"><div class="ui dropdown" tabindex="0"></div></div>';
  expect(press('Enter', {}, document.querySelector('.ui.dropdown')!)).toBeNull();
  expect(press('e', {}, document.querySelector('.ui.dropdown')!)).toBeNull();
});

test('the sidebar\'s rows keep their keys', () => {
  document.body.innerHTML = '<aside id="agent-sidebar"><a href="/a/b/agents/1">Task</a></aside><a class="agents-inbox-title" href="/a/b/agents/2">Task</a>';
  expect(press('j', {}, document.querySelector('#agent-sidebar a')!)).toBeNull();
  expect(press('e', {}, document.querySelector('#agent-sidebar a')!)).toBeNull();
  expect(press('j', {}, document.querySelector('.agents-inbox-title')!)).toBe('next');
});
