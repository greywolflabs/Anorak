import {promptSurface, upgradePrompt} from './prompt-surface.ts';
import {loadPromptEditor} from '../../modules/prompt-editor/prompt-editor.ts';

afterEach(() => {
  promptSurface(document.querySelector('textarea')!).editor()?.destroy();
  document.body.replaceChildren();
});

const texts = {plain_text: 'Plain text', hint_new_line: 'new line', hint_leaves: 'leaves the box', remove: 'Make it plain text', empty: 'Type it'};

function box(text = 'hello world') {
  document.body.innerHTML = `<form><div class="agent-prompt"><label for="t">Prompt</label><textarea id="t" name="text" required data-enter-sends></textarea>
    <button class="agent-code tw-hidden" type="button" data-texts='${JSON.stringify(texts)}'></button></div></form><button id="other">Other</button>`;
  const field = document.querySelector('textarea')!;
  field.value = text;
  const button = document.querySelector<HTMLButtonElement>('.agent-code')!;
  return {field, button, form: document.querySelector('form')!, surface: promptSurface(field)};
}

// a loader that answers when told
function heldLoader() {
  let release!: () => void;
  const held = new Promise<void>((resolve) => release = resolve);
  return {load: async () => {
    const create = await loadPromptEditor();
    await held;
    return create;
  }, release};
}

test('the swap keeps the text and the selection, takes no focus it didn\'t have, and keeps the one it had', async () => {
  const {field, button, surface} = box();
  field.setSelectionRange(2, 7, 'backward');
  document.querySelector<HTMLButtonElement>('#other')!.focus();
  expect(await upgradePrompt(surface, {button, onSend: () => {}})).toBe(true);
  expect(surface.editor()).not.toBeNull();
  expect(surface.selection()).toEqual({from: 2, to: 7});
  expect(surface.editor()!.view.state.selection.main.anchor).toBe(7); // still selected backwards
  expect(document.activeElement).toBe(document.querySelector('#other'));
  expect([field.classList.contains('tw-hidden'), field.required, document.querySelector('label')!.hasAttribute('for')]).toEqual([true, false, false]);
  expect(button.classList.contains('tw-hidden')).toBe(false);

  const again = box('typed');
  again.field.focus();
  again.field.setSelectionRange(5, 5);
  expect(await upgradePrompt(again.surface, {button: again.button, onSend: () => {}})).toBe(true);
  expect(again.surface.hasFocus()).toBe(true);
  expect(document.querySelector('.cm-content')!.getAttribute('aria-labelledby')).toBe('t-label');
});

test('the swap waits while text is composed, a send is on its way, or voice typing listens', async () => {
  const {field, button, form, surface} = box();
  const {load, release} = heldLoader();
  field.dispatchEvent(new CompositionEvent('compositionstart'));
  form.setAttribute('aria-busy', 'true');
  form.setAttribute('data-voice', 'listening');
  const swapped = upgradePrompt(surface, {button, onSend: () => {}, load});
  release();
  await new Promise((r) => setTimeout(r, 50));
  expect(surface.editor()).toBeNull();
  form.removeAttribute('aria-busy');
  form.removeAttribute('data-voice');
  await new Promise((r) => setTimeout(r, 20));
  expect(surface.editor()).toBeNull(); // still composing
  field.dispatchEvent(new CompositionEvent('compositionend'));
  expect(await swapped).toBe(true);
});

test('the plain box stays and works when the editor fails to load or to start', async () => {
  const {field, button, surface} = box();
  vi.spyOn(console, 'error').mockImplementation(() => {});
  expect(await upgradePrompt(surface, {button, onSend: () => {}, load: () => Promise.reject(new Error('offline'))})).toBe(false);
  field.focus();
  expect(await upgradePrompt(surface, {button, onSend: () => {}, load: () => Promise.resolve(() => { throw new Error('broken') })})).toBe(false);
  expect([surface.editor(), field.classList.contains('tw-hidden'), field.required, document.activeElement === field]).toEqual([null, false, true, true]);
  expect(document.querySelector('label')!.getAttribute('for')).toBe('t');
  surface.setValue('still typing');
  expect(field.value).toBe('still typing');
});

test('the surface writes, selects and inserts the same in both forms, each write an input event', async () => {
  for (const upgraded of [false, true]) {
    const {field, button, surface} = box('ab');
    if (upgraded) await upgradePrompt(surface, {button, onSend: () => {}});
    const inputs = vi.fn();
    field.addEventListener('input', inputs);
    surface.setValue('abc', 'end');
    surface.select(1);
    surface.insert('X');
    expect([surface.value(), surface.selection(), inputs.mock.calls.length]).toEqual(['aXbc', {from: 2, to: 2}, 2]);
    surface.editor()?.destroy();
  }
});

test('a new repository closes an open language menu, so it never offers the old one\'s languages', async () => {
  const menuTexts = {...texts, language: 'Language: %s', languages: 'Languages', search: 'Search', in_repo: 'In %s', common: 'Common', rest: 'rest', none: 'none'};
  const {button, form, surface} = box('```go\nx\n```');
  button.setAttribute('data-texts', JSON.stringify(menuTexts));
  form.setAttribute('data-action', '/a/repo/agents');
  expect(await upgradePrompt(surface, {button, onSend: () => {}, languages: () => Promise.resolve(null)})).toBe(true);
  document.querySelector<HTMLButtonElement>('.agent-code-lang')!.click();
  expect(document.querySelector('.agent-code-menu')).not.toBeNull();
  form.setAttribute('data-action', '/b/repo/agents');
  await new Promise((r) => setTimeout(r, 0));
  expect(document.querySelector('.agent-code-menu')).toBeNull();
});

test('a reply box outside any form: its host holds the swap while busy, and an aborted swap puts the plain box back', async () => {
  document.body.innerHTML = `<div class="agent-composer"><div><label for="r" class="tw-sr-only">Message</label><textarea id="r"></textarea></div>
    <button class="agent-code tw-hidden" type="button" data-texts='${JSON.stringify(texts)}'></button></div>`;
  const host = document.querySelector<HTMLElement>('.agent-composer')!;
  const field = document.querySelector('textarea')!;
  const button = document.querySelector<HTMLButtonElement>('.agent-code')!;
  const surface = promptSurface(field);
  host.setAttribute('aria-busy', 'true');
  const stop = new AbortController();
  const swapped = upgradePrompt(surface, {host, button, onSend: () => {}, signal: stop.signal});
  await new Promise((r) => setTimeout(r, 50));
  expect(surface.editor()).toBeNull();
  host.removeAttribute('aria-busy');
  expect(await swapped).toBe(true);
  expect(document.querySelector('.cm-content')!.getAttribute('aria-labelledby')).toBe('r-label');
  surface.setValue('kept');
  stop.abort();
  expect([surface.editor(), document.querySelector('.cm-editor'), field.classList.contains('tw-hidden'), button.classList.contains('tw-hidden'), field.value])
    .toEqual([null, null, false, true, 'kept']);
  expect(document.querySelector('label')!.getAttribute('for')).toBe('r');

  const early = new AbortController();
  const never = upgradePrompt(surface, {host, button, onSend: () => {}, signal: early.signal});
  early.abort();
  expect(await never).toBe(false);
  await new Promise((r) => setTimeout(r, 50));
  expect(surface.editor()).toBeNull();
});
