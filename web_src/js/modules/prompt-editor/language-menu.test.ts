import {userEvent} from 'vitest/browser';
import {buildLanguageDescriptions} from '../codeeditor/main.ts';
import manifest from './menu-languages.json' with {type: 'json'};
import {menuLanguages, openLanguageMenu, repoLanguages, searchLanguages, type LanguageAnswer, type MenuOptions} from './language-menu.ts';
import type {LanguageDescription} from '@codemirror/language';

let list: LanguageDescription[];
let match: typeof LanguageDescription;
beforeAll(async () => {
  const [language, languageData, linguist] = await Promise.all([
    import('@codemirror/language'), import('@codemirror/language-data'), import('../../../../assets/codemirror-languages.json'),
  ]);
  list = buildLanguageDescriptions({language, languageData, linguistLanguages: linguist.default});
  match = language.LanguageDescription;
});
afterEach(() => document.body.replaceChildren());

const texts = {search: 'Search languages', in_repo: 'In %s', common: 'Common', rest: 'Search finds every other language', none: 'No language matches',
  plain_text: 'Plain text', languages: 'Languages'};
const answer: LanguageAnswer = {name: 'example-go-app', languages: ['Go', 'Shell', 'Dockerfile', 'Python'], icons: {'x.go': 0}, svgs: ['<svg id="svg-mfi-go" class="svg git-entry-icon"><path/></svg>']};

function open(over: Partial<MenuOptions> = {}) {
  const anchor = document.createElement('button');
  document.body.append(anchor);
  const picked = vi.fn();
  const closed = vi.fn();
  const languages = menuLanguages(list, 'Plain text');
  const menu = openLanguageMenu({anchor, languages, list, match, current: languages.find((l) => l.word === 'go')!, texts, touch: false, onPick: picked, onClose: closed, ...over});
  const names = (sel = '.agent-code-menu-item') => Array.from(menu.element.querySelectorAll(sel), (el) => el.textContent);
  return {menu, picked, closed, names, languages};
}

test('every word the menu writes is the editor\'s for its language; every editor language is offered or left out with a reason', () => {
  const offered = new Set(manifest.offered.map((o) => o.editor));
  const left = new Set(manifest.left_out.map((o) => o.editor));
  for (const desc of list) expect(offered.has(desc.name) !== left.has(desc.name), desc.name).toBe(true); // a new editor language: classify it
  expect(offered.size + left.size).toBe(list.length);
  for (const o of manifest.offered) expect(match.matchLanguageName(list, o.word, true)?.name, o.word).toBe(o.editor);
  for (const word of ['bash', 'js', 'ts', 'yml', 'sh']) expect(match.matchLanguageName(list, word, true), word).not.toBeNull(); // the usual words, typed
  expect(menuLanguages(list, 'Plain text').slice(0, 2).map((l) => [l.label, l.word])).toEqual([['Plain text', null], ['APL', 'apl']]);
});

test('the repository\'s languages: up to three the menu offers, biggest first, past any it doesn\'t know', () => {
  const languages = menuLanguages(list, 'Plain text');
  const names = Array.from({length: 12}, (_, i) => `Unknown${i}`).concat(['Rust', 'Go', 'Rust', 'Shell', 'YAML']);
  expect(repoLanguages(languages, list, match, names).map((l) => l.label)).toEqual(['Rust', 'Go', 'Bash']);
  expect(repoLanguages(languages, list, match, [])).toEqual([]);
});

test('the menu: In <repository>, then Common without those, a file icon per row, the current one ticked', async () => {
  const {menu, names} = open({source: () => Promise.resolve(answer)});
  await expect.poll(() => menu.element.querySelector('.agent-code-menu-head')!.textContent).toBe('In example-go-app');
  expect(names()).toEqual(['Go', 'Bash', 'Dockerfile', 'Plain text', 'CSS', 'Diff', 'HTML', 'JavaScript', 'JSON', 'Python', 'TypeScript']);
  expect(names('.agent-code-menu-head')).toEqual(['In example-go-app', 'Common']);
  const groups = Array.from(menu.element.querySelectorAll('[role=group]'), (g) => document.querySelector(`#${g.getAttribute('aria-labelledby')}`)!.textContent);
  expect(groups).toEqual(['In example-go-app', 'Common']); // each group named by its own head
  const go = menu.element.querySelector('.agent-code-menu-item')!;
  expect(go.getAttribute('aria-selected')).toBe('true');
  expect(go.querySelector('svg')!.outerHTML).toContain('git-entry-icon');
  expect(go.querySelector('svg')!.id).toBe(''); // one icon, many rows: no repeated ids
  expect(menu.element.querySelector('.agent-code-menu-foot')!.textContent).toBe('Search finds every other language');
  expect(document.activeElement).toBe(menu.element.querySelector('input'));
});

test('no languages, or a failed request: Common and search still work, with plain icons', async () => {
  const none = open({source: () => Promise.resolve({...answer, languages: []})});
  await new Promise((r) => setTimeout(r, 0));
  expect(none.names('.agent-code-menu-head')).toEqual(['Common']);
  none.menu.close();
  const failed = open({source: () => Promise.reject(new Error('down'))});
  await new Promise((r) => setTimeout(r, 0));
  expect(failed.names()).toHaveLength(11);
  expect(failed.menu.element.querySelector('.agent-code-menu-item svg')!.classList.contains('octicon-file')).toBe(true);
  await userEvent.keyboard('rus');
  expect(failed.names()).toEqual(['Rust']);
});

test('search finds languages outside Common; nothing found says so', async () => {
  const {names} = open();
  await userEvent.keyboard('yam');
  expect(names()).toEqual(['YAML']);
  await userEvent.keyboard('{Backspace}{Backspace}{Backspace}zzz');
  expect(names()).toEqual([]);
  expect(document.querySelector('.agent-code-menu-none')!.textContent).toBe('No language matches');
  expect(searchLanguages(menuLanguages(list, 'Plain text'), 'yml').map((l) => l.label)).toEqual(['YAML']); // by its alias too
});

test('keys: arrows move, Enter picks and never submits, Esc closes; a late answer for a closed menu is dropped', async () => {
  const late = Promise.withResolvers<LanguageAnswer>();
  const {menu, picked, closed} = open({source: () => late.promise});
  const submit = vi.fn((e: Event) => e.preventDefault());
  document.addEventListener('submit', submit);
  await userEvent.keyboard('{ArrowDown}{ArrowDown}{Enter}');
  expect(picked).toHaveBeenCalledWith(expect.objectContaining({label: 'JavaScript'})); // two down from Go, the current one, in Common
  expect(menu.element.isConnected).toBe(false);
  expect(submit).not.toHaveBeenCalled();
  late.resolve(answer);
  await new Promise((r) => setTimeout(r, 0));
  expect(document.querySelector('.agent-code-menu')).toBeNull();
  const again = open();
  await userEvent.keyboard('{Escape}');
  expect(again.closed).toHaveBeenCalledWith('escape');
  expect(closed).not.toHaveBeenCalled();
  document.removeEventListener('submit', submit);
});

test('on a touch screen the list takes the focus, not search; a typed letter goes to search', async () => {
  const {menu, names} = open({touch: true});
  const listbox = menu.element.querySelector('[role=listbox]')!;
  expect(document.activeElement).toBe(listbox);
  expect(listbox.getAttribute('aria-activedescendant')).toBe(menu.element.querySelector('[aria-selected=true]')!.id);
  await userEvent.keyboard('r');
  expect(document.activeElement).toBe(menu.element.querySelector('input'));
  expect(names()[0]).toBe('R');
});
