import {svg} from '../../svg.ts';
import manifest from './menu-languages.json' with {type: 'json'};
import type {LanguageDescription} from '@codemirror/language';

// The code box's language menu (rule 11): the open repository's languages, then Common, and search for the rest.
// It writes one fixed word per language (rule 12), from menu-languages.json: the editor's languages whose word the
// chat's colouring (Chroma) knows too; the tests hold that file to both lists.

export type MenuTexts = {search: string, in_repo: string, common: string, rest: string, none: string, plain_text: string, languages: string};

// what {repo}/agents/languages answers: the repository's language names, biggest first, and an icon per file asked
export type LanguageAnswer = {name: string, languages: string[], icons: Record<string, number>, svgs: string[]};
// null: no repository to ask about
export type LanguageSource = (files: string[]) => Promise<LanguageAnswer | null>;

export type MenuLanguage = {editor: string | null, label: string, word: string | null, file: string, aliases: readonly string[]};

type Matcher = Pick<typeof LanguageDescription, 'matchLanguageName'>;

const commonOrder = [null, 'Shell', 'CSS', 'diff', 'Dockerfile', 'Go', 'HTML', 'JavaScript', 'JSON', 'Python', 'TypeScript'];

// iconFile is the file name whose icon a language gets in Anorak's file lists
function iconFile(desc: LanguageDescription): string {
  if (desc.extensions.length) return `x.${desc.extensions[0]}`;
  return desc.name.replace(/[^\w.-]/g, '');
}

// menuLanguages is the menu's list over the editor's: Plain text first, then the offered ones in the file's order
export function menuLanguages(list: LanguageDescription[], plainText: string): MenuLanguage[] {
  const byName = new Map(list.map((d) => [d.name, d]));
  const out: MenuLanguage[] = [{editor: null, label: plainText, word: null, file: 'x.txt', aliases: ['text', 'plain']}];
  for (const o of manifest.offered) {
    const desc = byName.get(o.editor);
    if (desc) out.push({editor: o.editor, label: o.label, word: o.word, file: iconFile(desc), aliases: desc.alias});
  }
  return out;
}

// labelOf is a fence word's name as the box and the menu show it, or null when the editor doesn't know the word
export function labelOf(languages: MenuLanguage[], list: LanguageDescription[], match: Matcher, word: string): {label: string, lang: MenuLanguage | null} | null {
  if (!word) return {label: languages[0].label, lang: languages[0]};
  const desc = match.matchLanguageName(list, word, true);
  if (!desc) return null;
  const lang = languages.find((l) => l.editor === desc.name) ?? null;
  return {label: lang?.label ?? desc.name, lang};
}

// repoLanguages are up to three of the answer's languages the menu offers, biggest first
export function repoLanguages(languages: MenuLanguage[], list: LanguageDescription[], match: Matcher, names: string[]): MenuLanguage[] {
  const out: MenuLanguage[] = [];
  for (const name of names) {
    const desc = match.matchLanguageName(list, name, false);
    const lang = desc && languages.find((l) => l.editor === desc.name);
    if (lang && !out.includes(lang)) out.push(lang);
    if (out.length === 3) break;
  }
  return out;
}

// search ranks a label's start first, then a word or alias's start, then anywhere
export function searchLanguages(languages: MenuLanguage[], query: string): MenuLanguage[] {
  const q = query.trim().toLowerCase();
  const rank = (l: MenuLanguage) => {
    const label = l.label.toLowerCase();
    const words = [l.word ?? '', ...l.aliases];
    if (label.startsWith(q)) return 0;
    if (words.some((w) => w.startsWith(q))) return 1;
    if (label.includes(q) || words.some((w) => w.includes(q))) return 2;
    return -1;
  };
  return languages.map((l) => ({l, r: rank(l)})).filter((x) => x.r >= 0).sort((a, b) => a.r - b.r).map((x) => x.l);
}

// iconHTML is the icon a language's row gets: its file icon from the answer, or the plain one
export function iconHTML(answer: LanguageAnswer | null, file: string): string {
  const n = answer?.icons[file];
  const html = n === undefined ? undefined : answer!.svgs[n];
  return html ? html.replace(/^<svg id="[^"]*"/, '<svg') : svg('octicon-file', 16, 'git-entry-icon');
}

export type MenuOptions = {
  anchor: HTMLElement,
  languages: MenuLanguage[],
  list: LanguageDescription[],
  match: Matcher,
  current: MenuLanguage | null,
  source?: LanguageSource,
  texts: MenuTexts,
  touch: boolean,
  onAnswer?: (answer: LanguageAnswer | null) => void,
  onPick: (lang: MenuLanguage) => void,
  onClose: (how: 'escape' | 'tab' | 'outside') => void,
};

export type OpenMenu = {element: HTMLElement, close: () => void};

let menus = 0;

// openLanguageMenu shows the menu under its anchor, or as a sheet from the bottom at phone width
export function openLanguageMenu(opts: MenuOptions): OpenMenu {
  const id = `agent-code-menu-${++menus}`;
  const menu = document.createElement('div');
  menu.className = 'agent-code-menu';
  menu.setAttribute('role', 'dialog');
  menu.setAttribute('aria-label', opts.texts.languages);
  const scrim = document.createElement('div');
  scrim.className = 'agent-code-menu-scrim';
  const searchRow = document.createElement('label');
  searchRow.className = 'agent-code-menu-search';
  searchRow.innerHTML = svg('octicon-search', 13);
  const input = document.createElement('input');
  input.type = 'text';
  input.placeholder = opts.texts.search;
  input.setAttribute('aria-label', opts.texts.search);
  input.setAttribute('role', 'combobox');
  input.setAttribute('aria-expanded', 'true');
  input.setAttribute('aria-autocomplete', 'list');
  input.setAttribute('aria-controls', `${id}-list`);
  input.autocomplete = 'off';
  input.spellcheck = false;
  searchRow.append(input);
  const listbox = document.createElement('div');
  listbox.className = 'agent-code-menu-list';
  listbox.id = `${id}-list`;
  listbox.setAttribute('role', 'listbox');
  listbox.setAttribute('aria-label', opts.texts.languages);
  listbox.tabIndex = -1;
  const foot = document.createElement('div');
  foot.className = 'agent-code-menu-foot';
  foot.textContent = opts.texts.rest;
  menu.append(scrim, searchRow, listbox, foot);

  let answer: LanguageAnswer | null = null;
  let rows: Array<{lang: MenuLanguage, el: HTMLElement}> = [];
  let active = -1;
  let closed = false;
  let heads = 0;

  const setActive = (n: number) => {
    rows[active]?.el.classList.remove('active');
    active = n;
    const row = rows[n];
    if (!row) {
      input.removeAttribute('aria-activedescendant');
      listbox.removeAttribute('aria-activedescendant');
      return;
    }
    row.el.classList.add('active');
    input.setAttribute('aria-activedescendant', row.el.id);
    listbox.setAttribute('aria-activedescendant', row.el.id);
    row.el.scrollIntoView({block: 'nearest'});
  };
  const row = (lang: MenuLanguage) => {
    const el = document.createElement('div');
    el.className = 'agent-code-menu-item';
    el.id = `${id}-${rows.length}`;
    el.setAttribute('role', 'option');
    el.setAttribute('aria-selected', String(lang === opts.current));
    const name = document.createElement('span');
    name.className = 'agent-code-menu-name';
    name.textContent = lang.label;
    el.innerHTML = iconHTML(answer, lang.file);
    el.append(name);
    if (lang === opts.current) el.insertAdjacentHTML('beforeend', svg('octicon-check', 14, 'agent-code-menu-check'));
    rows.push({lang, el});
    return el;
  };
  const group = (head: string, langs: MenuLanguage[]) => {
    const g = document.createElement('div');
    g.setAttribute('role', 'group');
    const h = document.createElement('div');
    h.className = 'agent-code-menu-head';
    h.id = `${id}-head-${++heads}`;
    h.textContent = head;
    g.setAttribute('aria-labelledby', h.id);
    g.append(h, ...langs.map(row));
    return g;
  };
  const draw = () => {
    const keep = rows[active]?.lang;
    rows = [];
    active = -1;
    const query = input.value.trim();
    if (query) {
      const found = searchLanguages(opts.languages, query);
      listbox.replaceChildren(...found.map(row));
      if (!found.length) {
        const none = document.createElement('div');
        none.className = 'agent-code-menu-none';
        none.textContent = opts.texts.none;
        listbox.append(none);
      }
    } else {
      const inRepo = answer ? repoLanguages(opts.languages, opts.list, opts.match, answer.languages) : [];
      const common = commonOrder.map((name) => opts.languages.find((l) => l.editor === name)).filter((l): l is MenuLanguage => l !== undefined && !inRepo.includes(l));
      listbox.replaceChildren(...(inRepo.length ? [group(opts.texts.in_repo.replace('%s', () => answer!.name), inRepo)] : []), group(opts.texts.common, common));
    }
    foot.hidden = Boolean(query);
    const again = rows.findIndex((r) => r.lang === (query ? undefined : keep ?? opts.current));
    setActive(again >= 0 ? again : (rows.length ? 0 : -1));
  };

  const stop = new AbortController();
  const finish = (how: 'escape' | 'tab' | 'outside' | 'pick') => {
    if (closed) return;
    closed = true;
    stop.abort();
    if (menu.matches(':popover-open')) menu.hidePopover();
    menu.remove();
    if (how !== 'pick') opts.onClose(how);
  };
  const pick = (n: number) => {
    const r = rows[n];
    if (!r) return;
    finish('pick');
    opts.onPick(r.lang);
  };

  const place = () => {
    if (closed) return;
    if (!opts.anchor.isConnected) {
      finish('outside');
      return;
    }
    if (window.matchMedia('(max-width: 640px)').matches) { // the sheet: CSS places it
      menu.style.removeProperty('left');
      menu.style.removeProperty('top');
      menu.style.removeProperty('max-height');
      return;
    }
    const r = opts.anchor.getBoundingClientRect();
    const gap = 6;
    const below = window.innerHeight - r.bottom - gap - 8;
    const above = r.top - gap - 8;
    const height = menu.scrollHeight;
    const up = height > below && above > below;
    menu.style.maxHeight = `${Math.max(160, up ? above : below)}px`;
    menu.style.left = `${Math.max(8, Math.min(r.left, window.innerWidth - menu.offsetWidth - 8))}px`;
    menu.style.top = `${up ? Math.max(8, r.top - gap - Math.min(height, above)) : r.bottom + gap}px`;
  };

  menu.addEventListener('keydown', (e) => {
    if (e.isComposing) return;
    const inInput = e.target === input;
    switch (e.key) {
      case 'ArrowDown':
      case 'ArrowUp':
        e.preventDefault();
        if (rows.length) setActive((active + (e.key === 'ArrowDown' ? 1 : -1) + rows.length) % rows.length);
        return;
      case 'Home':
      case 'End':
        if (inInput || !rows.length) return;
        e.preventDefault();
        setActive(e.key === 'Home' ? 0 : rows.length - 1);
        return;
      case 'Enter':
        e.preventDefault(); // the menu's Enter never sends (rule 7)
        e.stopPropagation();
        pick(active);
        return;
      case 'Escape':
        e.preventDefault();
        e.stopPropagation();
        finish('escape');
        return;
      case 'Tab':
        finish('tab'); // the focus is back on the language button, and the browser's Tab goes on from there
        return;
      default:
        if (!inInput && e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) input.focus(); // the key goes to search
    }
  }, {signal: stop.signal});
  input.addEventListener('input', draw, {signal: stop.signal});
  listbox.addEventListener('mousedown', (e) => e.preventDefault(), {signal: stop.signal}); // the focus stays where it is
  listbox.addEventListener('click', (e) => {
    const el = (e.target as Element).closest('.agent-code-menu-item');
    const n = rows.findIndex((r) => r.el === el);
    if (n >= 0) pick(n);
  }, {signal: stop.signal});
  listbox.addEventListener('mousemove', (e) => {
    const el = (e.target as Element).closest('.agent-code-menu-item');
    const n = rows.findIndex((r) => r.el === el);
    if (n >= 0 && n !== active) setActive(n);
  }, {signal: stop.signal});
  scrim.addEventListener('click', () => finish('outside'), {signal: stop.signal});
  document.addEventListener('pointerdown', (e) => {
    if (!menu.contains(e.target as Node) && !opts.anchor.contains(e.target as Node)) finish('outside');
  }, {capture: true, signal: stop.signal});
  menu.addEventListener('focusout', (e) => {
    const to = e.relatedTarget as Node | null;
    if (to && !menu.contains(to) && !opts.anchor.contains(to)) finish('outside');
  }, {signal: stop.signal});
  const sizes = new ResizeObserver(place); // the page's width, and the box the anchor is in
  sizes.observe(document.documentElement);
  sizes.observe(opts.anchor);
  stop.signal.addEventListener('abort', () => sizes.disconnect());
  window.addEventListener('scroll', (e) => {
    if (!menu.contains(e.target as Node)) place();
  }, {capture: true, passive: true, signal: stop.signal});

  draw();
  menu.popover = 'manual'; // the top layer: over the page, never cut off by the prompt box's scroll, outside its form
  document.body.append(menu);
  menu.showPopover();
  place();
  (opts.touch ? listbox : input).focus({preventScroll: true}); // on a touch screen no keyboard comes up over the sheet

  if (opts.source) {
    const source = opts.source;
    (async () => {
      let got: LanguageAnswer | null;
      try {
        got = await source(opts.languages.map((l) => l.file));
      } catch {
        got = null; // Common and search with plain icons (rule 11)
      }
      if (closed) return;
      answer = got;
      opts.onAnswer?.(got);
      draw();
      place();
    })();
  }

  return {element: menu, close: () => finish('outside')};
}
