import {svg} from '../../svg.ts';
import {buildLanguageDescriptions} from '../codeeditor/main.ts';
import {
  boxAround, boxLines, boxOfLine, canBox, isEmptyBox, languageWord, lastCodeLine, lengthenFences, lineOf, lineUnderLastBox,
  openBox, pastedRange, boxPasted, readDoc, removeBox, selectedLines, setLanguage, unbox, closesFence, type Box, type Doc, type Edit,
} from './fences.ts';
import {iconHTML, labelOf, menuLanguages, openLanguageMenu, type LanguageAnswer, type LanguageSource, type MenuLanguage, type MenuTexts, type OpenMenu} from './language-menu.ts';
import type {EditorState, Text, Transaction, TransactionSpec} from '@codemirror/state';
import type {DecorationSet, EditorView, ViewUpdate} from '@codemirror/view';
import type {LanguageDescription} from '@codemirror/language';

export type PromptEditorTexts = MenuTexts & {hint_new_line: string, hint_leaves: string, remove: string, language: string,
  pasted: string, offer_box: string, offer_dismiss: string};

export type PromptEditorOptions = {
  field: HTMLTextAreaElement, // the form's field: the editor writes its text there, with an input event per edit, and
  // follows its placeholder and disabled
  texts: PromptEditorTexts,
  labelId: string,
  required: boolean,
  touch: boolean, // Enter makes a new line, the hint isn't shown
  onSend: (e: KeyboardEvent) => void, // Enter, or Ctrl/⌘+Enter
  onBoxState: (state: {inBox: boolean, canBox: boolean}) => void, // for the </> button
  languageSource?: LanguageSource, // the open repository's languages and the icons, for the language menu
};

export type PromptEditor = {
  view: EditorView,
  dom: HTMLElement,
  setValue: (text: string, caret: 'end' | 'keep') => void,
  select: (from: number, to: number) => void,
  insert: (text: string) => void,
  readOnly: (on: boolean) => void,
  live: (range: {from: number, to: number} | null) => void,
  invalid: (on: boolean) => void,
  toggleBox: () => void, // the </> button
  closeMenu: () => void, // the language menu, as its repository changed
  destroy: () => void,
};

const docs = new WeakMap<Text, Doc>();
const docOf = (doc: Text): Doc => {
  let read = docs.get(doc);
  if (!read) docs.set(doc, read = readDoc(doc.toString()));
  return read;
};

// what the </> button and the hint follow: the caret's box, and whether the selection can be boxed
function boxState(state: EditorState): {box: Box | null, canBox: boolean} {
  const doc = docOf(state.doc);
  const {from, to, head} = state.selection.main;
  const box = boxOfLine(doc, lineOf(doc, head)) ?? boxAround(doc, lineOf(doc, head));
  const [first, last] = selectedLines(doc, from, to);
  return {box: box && from >= doc.starts[box.open] ? box : null, canBox: canBox(doc, first, last)};
}

const imeKey = (e: {keyCode: number}) => e.keyCode === 229; // Safari's Enter that confirms a candidate, after compositionend
const selectionOf = (field: HTMLTextAreaElement) => {
  const [from, to] = [Math.min(field.selectionStart, field.value.length), Math.min(field.selectionEnd, field.value.length)];
  return field.selectionDirection === 'backward' ? {anchor: to, head: from} : {anchor: from, head: to};
};
type Sink = {state: EditorState, dispatch: (spec: TransactionSpec) => void}; // a view, or a filter collecting what a key would do
const editSpec = (edit: Edit): TransactionSpec => ({changes: edit.changes, selection: {anchor: edit.select}, scrollIntoView: true});

async function importParts() {
  const [state, view, commands, language, highlight, lang, languageData, linguist] = await Promise.all([
    import('@codemirror/state'),
    import('@codemirror/view'),
    import('@codemirror/commands'),
    import('@codemirror/language'),
    import('@lezer/highlight'),
    import('@codemirror/lang-markdown'),
    import('@codemirror/language-data'),
    import('../../../../assets/codemirror-languages.json'),
  ]);
  return {state, view, commands, language, highlight, lang, languageData, linguistLanguages: linguist.default};
}
type Parts = Awaited<ReturnType<typeof importParts>> & {languages: LanguageDescription[]};

// loadPromptEditor fetches the editor's parts; what it gives makes an editor at once, so the box swaps in one step
export async function loadPromptEditor(): Promise<(opts: PromptEditorOptions) => PromptEditor> {
  const parts = await importParts();
  const languages = buildLanguageDescriptions(parts);
  return (opts) => createPromptEditor(opts, {...parts, languages});
}

function createPromptEditor(opts: PromptEditorOptions, {state, view, commands, language, highlight, lang, languages}: Parts): PromptEditor {
  const {Decoration, WidgetType, EditorView: View} = view;
  const menuLangs = menuLanguages(languages, opts.texts.plain_text);
  const languageName = (info: string) => {
    const word = languageWord(info);
    const found = labelOf(menuLangs, languages, language.LanguageDescription, word);
    return found ? {name: found.label, lang: found.lang, known: true} : {name: word, lang: null, known: false};
  };
  let answer: LanguageAnswer | null = null; // the last one, for the icons on the boxes
  let menu: OpenMenu | null = null;

  // the box's sideways offset, by its opening line's start, and the widths it scrolls within (rule 10)
  type Offsets = {by: Map<number, number>, charWidth: number, visible: number};
  const setOffset = state.StateEffect.define<{at: number, px: number}>();
  const setMetrics = state.StateEffect.define<{charWidth: number, visible: number}>();
  const setLive = state.StateEffect.define<{from: number, to: number} | null>();
  const setInvalid = state.StateEffect.define<boolean>();
  const setOpened = state.StateEffect.define<number>();
  const dismissOffer = state.StateEffect.define();
  const readOnly = new state.Compartment();
  const look = new state.Compartment();
  let readOnlyAsked = false; // voice typing's; a switched-off field is read-only too

  const columns = (line: string, upTo = line.length) => state.countColumn(line.slice(0, upTo), 4);
  const widest = (doc: Doc, box: Box) => Math.max(0, ...doc.lines.slice(box.open + 1, lastCodeLine(doc, box) + 1).map((l) => columns(l)));
  const maxOffset = (o: Offsets, doc: Doc, box: Box) => Math.max(0, Math.ceil(widest(doc, box) * o.charWidth - o.visible));

  const offsets = state.StateField.define<Offsets>({
    create: () => ({by: new Map(), charWidth: 0, visible: 0}),
    update(value, tr) {
      let next = value;
      if (tr.docChanged) next = {...next, by: new Map(Array.from(next.by, ([at, px]) => [tr.changes.mapPos(at, 1), px]))};
      for (const e of tr.effects) {
        if (e.is(setMetrics)) next = {...next, ...e.value};
        if (e.is(setOffset)) next = {...next, by: new Map(next.by).set(e.value.at, e.value.px)};
      }
      if (!next.charWidth || (!tr.docChanged && !tr.selection && next === value)) return next;
      const doc = docOf(tr.state.doc); // the caret stays in view, and no box scrolls past its widest line
      const head = tr.state.selection.main.head;
      const n = lineOf(doc, head);
      const caretBox = boxOfLine(doc, n);
      const by = new Map<number, number>();
      for (const box of doc.boxes) {
        const at = doc.starts[box.open];
        let px = Math.min(next.by.get(at) ?? 0, maxOffset(next, doc, box));
        if (box === caretBox && (tr.selection || tr.docChanged || tr.effects.some((e) => e.is(setMetrics)))) { // widths measured late too
          const x = columns(doc.lines[n], head - doc.starts[n]) * next.charWidth;
          if (x < px) px = Math.max(0, x - 2 * next.charWidth);
          else if (x > px + next.visible - next.charWidth) px = x - next.visible + 2 * next.charWidth;
        }
        if (px > 0) by.set(at, px);
      }
      return {...next, by};
    },
  });
  const live = state.StateField.define<{from: number, to: number} | null>({
    create: () => null,
    update(value, tr) {
      let next = value && {from: tr.changes.mapPos(value.from, -1), to: tr.changes.mapPos(value.to, 1)};
      for (const e of tr.effects) if (e.is(setLive)) next = e.value;
      return next;
    },
  });
  const invalid = state.StateField.define<boolean>({
    create: () => false,
    update(value, tr) {
      for (const e of tr.effects) if (e.is(setInvalid)) return e.value;
      return tr.docChanged ? false : value;
    },
  });

  // the paste the offer under the text would box (rule 14): set by a paste of two lines or more outside a box, or by
  // that much text typed at once, not composed (Android's keyboard pastes from its clipboard strip so); any other edit
  // takes it away
  type Pasted = {from: number, to: number, count: number};
  const pasted = state.StateField.define<Pasted | null>({
    create: () => null,
    update(value, tr) {
      if (tr.effects.some((e) => e.is(dismissOffer))) return null;
      if (!tr.docChanged) return value;
      if (!tr.isUserEvent('input.paste') && (!tr.isUserEvent('input.type') || tr.isUserEvent('input.type.compose'))) return null;
      const changes: Array<{from: number, to: number, lines: number}> = [];
      tr.changes.iterChanges((_fromA, _toA, from, to, inserted) => {
        changes.push({from, to, lines: inserted.lines});
      });
      if (changes.length !== 1 || changes[0].lines < 2) return null;
      return pastedRange(docOf(tr.state.doc), changes[0].from, changes[0].to);
    },
  });

  // the opening fence line of a box that was there, opened for typing from the box (←, Backspace, a click on the
  // language): Enter goes back into the box; a fence line being typed opens a new box on Enter
  const opened = state.StateField.define<number | null>({
    create: () => null,
    update(value, tr) {
      for (const e of tr.effects) if (e.is(setOpened)) return e.value;
      if (value === null) return null;
      const at = tr.changes.mapPos(value, 1);
      const line = tr.state.doc.lineAt(at);
      return tr.state.selection.main.head >= line.from && tr.state.selection.main.head <= line.to ? line.from : null;
    },
  });
  const run = (v: Sink, edit: Edit, userEvent: string) => {
    v.dispatch({...editSpec(edit), userEvent, annotations: commands.isolateHistory.of('full')}); // rule 2: one undo step of its own
    return true;
  };
  // the caret for after the menu: where it was when that is in the box's code, else the code's start
  const caretFor = (doc: Doc, box: Box, head: number) => {
    const n = lineOf(doc, head);
    if (n > box.open && n <= lastCodeLine(doc, box)) return head;
    return box.open + 1 < doc.lines.length ? doc.starts[box.open + 1] : doc.starts[box.open] + doc.lines[box.open].length;
  };
  const openMenu = (v: EditorView, at: number, anchor: HTMLButtonElement, current: MenuLanguage | null) => {
    if (menu || v.state.readOnly) return;
    anchor.setAttribute('aria-expanded', 'true');
    const boxAt = () => {
      const doc = docOf(v.state.doc);
      const box = boxAround(doc, lineOf(doc, at));
      return box && doc.starts[box.open] === at ? {doc, box} : null;
    };
    const done = () => {
      menu = null;
      anchor.setAttribute('aria-expanded', 'false');
    };
    menu = openLanguageMenu({
      anchor, languages: menuLangs, list: languages, match: language.LanguageDescription, current,
      source: opts.languageSource, texts: opts.texts, touch: opts.touch,
      onAnswer(got) {
        answer = got;
        for (const el of v.contentDOM.querySelectorAll<HTMLElement>('.agent-code-lang-icon[data-file]')) {
          const file = el.getAttribute('data-file')!;
          el.innerHTML = file && got ? iconHTML(got, file) : '';
        }
      },
      onPick(picked) {
        done();
        const found = boxAt();
        if (found && !v.state.readOnly) {
          const {doc, box} = found;
          run(v, setLanguage(doc, box, picked.word, caretFor(doc, box, v.state.selection.main.head)), 'input');
        }
        v.focus();
      },
      onClose(how) {
        done();
        if (how === 'tab' && anchor.isConnected) anchor.focus();
        if (how !== 'escape') return;
        const found = boxAt();
        if (found) v.dispatch({selection: {anchor: caretFor(found.doc, found.box, v.state.selection.main.head)}, scrollIntoView: true});
        v.focus();
      },
    });
  };

  class HeadWidget extends WidgetType {
    readonly at: number;
    readonly info: string;
    readonly inBox: boolean;
    constructor(at: number, info: string, inBox: boolean) {
      super();
      this.at = at;
      this.info = info;
      this.inBox = inBox;
    }
    override eq(other: HeadWidget) {
      return other.at === this.at && other.info === this.info && other.inBox === this.inBox;
    }
    toDOM(v: EditorView) {
      const wrap = document.createElement('div'); // its top gap, which CodeMirror measures as part of the widget
      wrap.className = this.inBox ? 'agent-code-head agent-code-in' : 'agent-code-head';
      wrap.setAttribute('data-at', String(this.at));
      const head = document.createElement('div');
      head.className = 'agent-code-row';
      wrap.append(head);
      const {name, lang: picked, known} = languageName(this.info);
      const lang = document.createElement('button');
      lang.type = 'button';
      lang.className = known ? 'agent-code-lang' : 'agent-code-lang agent-code-lang-unknown';
      lang.setAttribute('aria-haspopup', 'listbox');
      lang.setAttribute('aria-expanded', 'false');
      lang.setAttribute('aria-label', opts.texts.language.replace('%s', () => name));
      const icon = document.createElement('span');
      icon.className = 'agent-code-lang-icon';
      icon.setAttribute('data-file', picked?.file ?? '');
      icon.innerHTML = picked && answer ? iconHTML(answer, picked.file) : '';
      lang.append(icon, name); // its ▾ is CSS
      lang.addEventListener('mousedown', (e) => e.preventDefault()); // the caret stays where it is
      lang.addEventListener('click', () => openMenu(v, this.at, lang, picked));
      head.append(lang);
      if (this.inBox && !opts.touch) {
        const hint = document.createElement('span');
        hint.className = 'agent-code-hint';
        hint.setAttribute('aria-hidden', 'true'); // the editor's description says it
        const enter = document.createElement('kbd');
        enter.textContent = 'Enter';
        const down = document.createElement('kbd');
        down.textContent = '↓';
        hint.append(enter, ` ${opts.texts.hint_new_line} · `, down, ` ${opts.texts.hint_leaves}`);
        head.append(hint);
      }
      const x = document.createElement('button');
      x.type = 'button';
      x.className = 'agent-code-x';
      x.setAttribute('aria-label', opts.texts.remove);
      x.setAttribute('data-tooltip-content', opts.texts.remove);
      x.innerHTML = svg('octicon-x', 13);
      x.addEventListener('mousedown', (e) => e.preventDefault()); // the caret stays where it is
      x.addEventListener('click', () => {
        const doc = docOf(v.state.doc);
        const box = boxAround(doc, lineOf(doc, this.at));
        if (!box || v.state.readOnly) return;
        run(v, unbox(doc, box, v.state.selection.main.head), 'delete');
        v.focus();
      });
      head.append(x);
      return wrap;
    }
    override ignoreEvent() {
      return true;
    }
  }
  class FootWidget extends WidgetType {
    readonly at: number;
    readonly inBox: boolean;
    constructor(at: number, inBox: boolean) {
      super();
      this.at = at;
      this.inBox = inBox;
    }
    override eq(other: FootWidget) {
      return other.at === this.at && other.inBox === this.inBox;
    }
    toDOM(v: EditorView) {
      const foot = document.createElement('div');
      foot.className = this.inBox ? 'agent-code-foot agent-code-in' : 'agent-code-foot';
      foot.setAttribute('data-at', String(this.at));
      const end = document.createElement('div');
      end.className = 'agent-code-end';
      foot.append(end);
      const scroll = document.createElement('div');
      scroll.className = 'agent-code-scroll';
      scroll.setAttribute('aria-hidden', 'true'); // the caret and the keys scroll it too
      scroll.append(document.createElement('div'));
      scroll.addEventListener('scroll', () => {
        const at = Number(foot.getAttribute('data-at'));
        const left = Math.round(scroll.scrollLeft);
        if (String(left) === scroll.getAttribute('data-set')) return; // our own scrollLeft, which can arrive after the caret moved on
        scroll.removeAttribute('data-set');
        if (left !== Math.round(v.state.field(offsets).by.get(at) ?? 0)) v.dispatch({effects: setOffset.of({at, px: scroll.scrollLeft})});
      });
      end.append(scroll);
      return foot;
    }
    override ignoreEvent() {
      return true;
    }
  }

  const draw = (st: EditorState): DecorationSet => {
    const doc = docOf(st.doc);
    const o = st.field(offsets);
    const {head, from, to} = st.selection.main;
    const caretLine = lineOf(doc, head);
    const ranges = [];
    for (const box of doc.boxes) {
      const openLine = st.doc.line(box.open + 1);
      const at = openLine.from;
      const touching = from <= openLine.to && to >= openLine.from;
      const caretIn = caretLine > box.open && caretLine <= lastCodeLine(doc, box);
      if (touching) ranges.push(Decoration.line({class: 'agent-code-open agent-code-in'}).range(at));
      else ranges.push(Decoration.replace({widget: new HeadWidget(at, box.info, caretIn), block: true}).range(openLine.from, openLine.to));
      const last = lastCodeLine(doc, box);
      const px = o.by.get(at) ?? 0;
      const more = o.charWidth > 0 && px < maxOffset(o, doc, box);
      for (let n = box.open + 1; n <= last; n++) {
        const classes = ['agent-code-line', n === box.open + 1 ? 'agent-code-first' : '', n === last ? 'agent-code-last' : '', caretIn ? 'agent-code-in' : '',
          more ? 'agent-code-more' : ''].filter(Boolean).join(' ');
        ranges.push(Decoration.line({class: classes, attributes: {spellcheck: 'false', ...(px > 0 && {style: `text-indent: ${-px}px`})}}).range(st.doc.line(n + 1).from));
      }
      if (box.close !== null) {
        const close = st.doc.line(box.close + 1);
        ranges.push(Decoration.replace({widget: new FootWidget(at, caretIn), block: true}).range(close.from, close.to));
      } else {
        ranges.push(Decoration.widget({widget: new FootWidget(at, caretIn), block: true, side: 1}).range(st.doc.line(last + 1).to));
      }
    }
    const liveRange = st.field(live);
    if (liveRange && liveRange.to > liveRange.from) ranges.push(Decoration.mark({class: 'agent-voice-live'}).range(liveRange.from, liveRange.to));
    return Decoration.set(ranges, true);
  };
  const decorations = state.StateField.define<DecorationSet>({
    create: draw,
    update: (value, tr) => (tr.docChanged || tr.selection || tr.effects.length || tr.startState.field(offsets) !== tr.state.field(offsets) ? draw(tr.state) : value),
    provide: (f) => [View.decorations.from(f), View.atomicRanges.of((v) => {
      const doc = docOf(v.state.doc);
      const closes = doc.boxes.filter((b) => b.close !== null).map((b) => {
        const line = v.state.doc.line(b.close! + 1);
        return Decoration.mark({}).range(line.from, line.to);
      });
      return Decoration.set(closes.filter((r) => r.from < r.to));
    })],
  });

  // Edits the editor adds to one: a line break after an opening fence with no end opens the box (rule 5, from any input
  // path, a phone's keyboard too), a line inside a box that would end it lengthens its fences (rule 2), and a box at the
  // end gets a line under it (rule 8).
  const followUps = state.EditorState.transactionFilter.of((tr: Transaction) => {
    if (!tr.docChanged || tr.isUserEvent('undo') || tr.isUserEvent('redo') || tr.annotation(state.Transaction.remote)) return tr;
    const composed = tr.isUserEvent('input.type.compose'); // IME text: its line breaks open no box, a fence it writes still lengthens the box's
    const before = docOf(tr.startState.doc);
    const specs: TransactionSpec[] = [];
    let openedBox = false;
    if (tr.isUserEvent('input') && !composed) {
      tr.changes.iterChanges((fromA, toA, _fromB, toB, inserted) => {
        if (openedBox || fromA !== toA || !/^\n[ \t]*$/.test(inserted.toString())) return;
        const n = lineOf(before, fromA);
        const box = before.boxes.find((b) => b.open === n && b.close === null);
        if (!box || fromA !== before.starts[n] + before.lines[n].length) return;
        openedBox = true;
        const fence = box.fence.char.repeat(box.fence.len);
        specs.push({changes: {from: toB, insert: `\n${fence}`}, selection: {anchor: toB}, sequential: true});
      });
    }
    if (!openedBox) {
      const after = docOf(tr.newDoc);
      const changes = [];
      for (const box of before.boxes) { // where the box's fences are now, before the change could end it early
        if (box.close === null) continue; // a fence typed or pasted into a box without its end is its end
        const openFrom = tr.changes.mapPos(before.starts[box.open], 1);
        const open = lineOf(after, openFrom);
        if (!after.lines[open] || !after.lines[open].trimStart().startsWith(box.fence.char.repeat(box.fence.len))) continue;
        const close = lineOf(after, tr.changes.mapPos(before.starts[box.close], 1));
        if (!closesFence(after.lines[close], box.fence)) continue;
        changes.push(...lengthenFences(after, {...box, open, close}));
      }
      if (changes.length) specs.push({changes, sequential: true});
    }
    let text = tr.newDoc; // not startState.update(), which would run this filter again
    for (const spec of specs) text = state.ChangeSet.of(spec.changes!, text.length).apply(text);
    const ended = docOf(text);
    const under = composed ? null : lineUnderLastBox(ended);
    if (under) specs.push({changes: under, sequential: true});
    return specs.length ? [tr, ...specs] : tr;
  });

  // the caret to the start or end of a line; a box's opening line opens for typing
  const moveTo = (v: Sink, n: number, side: 'start' | 'end') => {
    const line = v.state.doc.line(n + 1);
    const at = side === 'start' ? line.from : line.to;
    const doc = docOf(v.state.doc);
    const effects = doc.boxes.some((b) => b.open === n) ? [setOpened.of(line.from)] : [];
    v.dispatch({selection: {anchor: at}, effects, scrollIntoView: true, userEvent: 'select'});
    return true;
  };
  // the caret just above or below line n, past a box's fence lines into its code
  const upFrom = (v: Sink, doc: Doc, n: number) => {
    const b = doc.boxes.find((x) => x.close === n - 1);
    return b && lastCodeLine(doc, b) > b.open ? moveTo(v, lastCodeLine(doc, b), 'end') : moveTo(v, n - 1, 'end');
  };
  const downFrom = (v: Sink, doc: Doc, n: number) => {
    const b = doc.boxes.find((x) => x.open === n + 1);
    return b && lastCodeLine(doc, b) > b.open ? moveTo(v, b.open + 1, 'start') : moveTo(v, n + 1, 'start');
  };

  // Backspace and Delete at a box's edge move across its hidden fence lines instead of joining them
  const edgeDelete = (v: Sink, backward: boolean): boolean => {
    const st = v.state;
    const sel = st.selection.main;
    if (!sel.empty || st.readOnly) return false;
    const doc = docOf(st.doc);
    const n = lineOf(doc, sel.head);
    const box = boxOfLine(doc, n);
    const onOpen = doc.boxes.some((b) => b.open === n);
    if (backward) {
      if (box && isEmptyBox(doc, box)) return run(v, removeBox(doc, box), 'delete');
      if (sel.head !== doc.starts[n]) return false;
      if (box && n === box.open + 1) return moveTo(v, box.open, 'end'); // the fence line opens for typing
      if (onOpen && n > 0) return upFrom(v, doc, n);
      return doc.boxes.some((b) => b.close !== null && b.close === n - 1) ? upFrom(v, doc, n) : false;
    }
    if (sel.head !== doc.starts[n] + doc.lines[n].length) return false;
    if (onOpen && n + 1 < doc.lines.length) return moveTo(v, n + 1, 'start');
    if (box && n === lastCodeLine(doc, box)) return box.close !== null && box.close + 1 < doc.lines.length ? downFrom(v, doc, box.close) : true;
    const below = doc.boxes.find((b) => b.open === n + 1);
    if (below) return moveTo(v, Math.min(n + 2, lastCodeLine(doc, below)), 'start');
    return false;
  };
  // a deletion the browser made in the page, as Android's Backspace past a box's hidden fence is, keeps the edges too;
  // keyboard commands (delete.*) went through the keymap already
  const edgeDeletes = state.EditorState.transactionFilter.of((tr: Transaction) => {
    const was = tr.startState.selection.main;
    if (!tr.docChanged && tr.selection && was.empty && tr.selection.main.empty) { // Chrome on Android moves the caret into the top row on Backspace
      const doc = docOf(tr.startState.doc);
      const at = tr.selection.main.head;
      const box = doc.boxes.find((b) => doc.starts[b.open] === at && doc.starts[b.open + 1] === was.head);
      if (box) return {selection: {anchor: at + doc.lines[box.open].length}, effects: [...tr.effects, setOpened.of(at)], scrollIntoView: true};
    }
    if (!tr.isUserEvent('input.type') || tr.isUserEvent('input.type.compose') || !tr.startState.selection.main.empty) return tr;
    const gone: Array<{from: number, inserted: number}> = [];
    tr.changes.iterChanges((fromA, toA, _fromB, _toB, inserted) => {
      gone.push({from: toA > fromA ? fromA : -1, inserted: inserted.length});
    });
    if (gone.length !== 1 || gone[0].from < 0 || gone[0].inserted) return tr;
    const got: {spec?: TransactionSpec} = {};
    const handled = edgeDelete({state: tr.startState, dispatch: (spec) => { got.spec = spec }}, gone[0].from < tr.startState.selection.main.head);
    return handled ? got.spec ?? {} : tr;
  });

  const keys = (v: EditorView, e: KeyboardEvent): boolean => {
    if (e.isComposing || v.composing || imeKey(e)) return false; // the keyboard's own (rule 7)
    const st = v.state;
    const sel = st.selection.main;
    const doc = docOf(st.doc);
    const n = lineOf(doc, sel.head);
    const box = boxOfLine(doc, n);
    const around = boxAround(doc, n);
    const onOpen = around !== null && around.open === n;
    const mods = e.ctrlKey || e.metaKey || e.altKey;
    switch (e.key) {
      case 'Enter': {
        if ((e.ctrlKey || e.metaKey) && !e.shiftKey) { // as the plain box: Shift with it is a new line
          if (!e.repeat) opts.onSend(e);
          return true;
        }
        if (e.altKey || st.readOnly) return false;
        if (onOpen && !sel.empty) return commands.insertNewline(v); // replaces the selection, as anywhere
        if (onOpen) {
          if (st.field(opened) === doc.starts[n] && lastCodeLine(doc, around) > n) return moveTo(v, n + 1, 'start'); // back into the box
          const end = doc.starts[n] + doc.lines[n].length; // a fence typed here opens its box, the text below stays below
          const fence = around.fence.char.repeat(around.fence.len);
          v.dispatch({changes: {from: end, insert: `\n\n${fence}`}, selection: {anchor: end + 1}, scrollIntoView: true, userEvent: 'input', annotations: commands.isolateHistory.of('full')});
          return true;
        }
        if (box) return commands.insertNewlineKeepIndent(v);
        if (!e.shiftKey && !opts.touch) {
          if (!e.repeat) opts.onSend(e);
          return true;
        }
        return commands.insertNewline(v);
      }
      case 'Tab':
        if (!box || mods || st.readOnly) return false;
        return e.shiftKey ? commands.indentLess(v) : commands.indentMore(v);
      case 'ArrowDown': {
        if (!sel.empty || e.shiftKey || mods) return false;
        if (box && n === lastCodeLine(doc, box)) return box.close !== null && box.close + 1 < doc.lines.length ? downFrom(v, doc, box.close) : false;
        const to = lineOf(doc, v.moveVertically(sel, true).head); // a wrapped line's own lower rows first
        const below = doc.boxes.find((b) => b.open === to);
        if (to !== n && below && !onOpen && lastCodeLine(doc, below) > below.open) return moveTo(v, below.open + 1, 'start');
        return false;
      }
      case 'ArrowUp': {
        if (!sel.empty || e.shiftKey || mods) return false;
        if (box && n === box.open + 1) return box.open > 0 ? upFrom(v, doc, box.open) : moveTo(v, n, 'start');
        const to = lineOf(doc, v.moveVertically(sel, false).head);
        const above = doc.boxes.find((b) => b.close === to);
        if (to !== n && above && lastCodeLine(doc, above) > above.open) return moveTo(v, lastCodeLine(doc, above), 'end');
        return false;
      }
      case 'Backspace':
      case 'Delete':
        return !mods && edgeDelete(v, e.key === 'Backspace');
      default:
        return false;
    }
  };

  // the box's own fence typed on its empty last line closes it and moves below (rule 6); in a box with no end the
  // fence typed ends it, and the caret goes below
  const typedFence = View.inputHandler.of((v, from, to, text) => {
    if (v.composing || (text !== '`' && text !== '~') || from !== to || v.state.readOnly) return false;
    const doc = docOf(v.state.doc);
    const n = lineOf(doc, from);
    const box = boxOfLine(doc, n);
    if (!box) return false;
    const at = from - doc.starts[n];
    const line = doc.lines[n].slice(0, at) + text + doc.lines[n].slice(at);
    if (!closesFence(line, box.fence) || line.trim().length !== box.fence.len) return false;
    const end = doc.starts[n] + doc.lines[n].length;
    const last = n + 1 === doc.lines.length;
    if (box.close === null) {
      v.dispatch({changes: [{from, insert: text}, ...(last ? [{from: end, insert: '\n'}] : [])], selection: {anchor: end + 2}, userEvent: 'input.type'});
      return true;
    }
    if (n !== lastCodeLine(doc, box)) return false; // inside, it lengthens the fences instead
    const closeEnd = doc.starts[box.close] + doc.lines[box.close].length;
    const tail = box.close + 1 === doc.lines.length ? [{from: closeEnd, insert: '\n'}] : [];
    if (n === box.open + 1) { // the box's only line stays, empty
      const typed = doc.lines[n].length;
      v.dispatch({changes: [{from: doc.starts[n], to: end}, ...tail], selection: {anchor: closeEnd + 1 - typed}, userEvent: 'input.type'});
      return true;
    }
    const gone = doc.lines[n].length + 1; // the line and the break before it
    v.dispatch({changes: [{from: doc.starts[n] - 1, to: end}, ...tail], selection: {anchor: closeEnd + 1 - gone}, userEvent: 'input.type'});
    return true;
  });

  // rule 10: the box's widths, measured once and again when the editor's width changes
  const metrics = view.ViewPlugin.fromClass(class {
    probe: HTMLElement;
    sizes: ResizeObserver;
    readonly v: EditorView;
    constructor(v: EditorView) {
      this.v = v;
      this.probe = document.createElement('div');
      this.probe.className = 'agent-code-line agent-code-probe';
      this.probe.setAttribute('aria-hidden', 'true');
      this.probe.textContent = 'x'.repeat(100);
      v.dom.append(this.probe);
      this.sizes = new ResizeObserver(() => this.measure());
      this.sizes.observe(v.contentDOM);
      this.measure();
    }
    measure() {
      this.v.requestMeasure({
        key: this.probe,
        read: (v) => {
          const inner = (el: HTMLElement) => {
            const style = getComputedStyle(el);
            return el.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight);
          };
          const range = document.createRange();
          range.selectNodeContents(this.probe);
          const charWidth = range.getBoundingClientRect().width / 100;
          const line = v.contentDOM.querySelector<HTMLElement>('.agent-code-line');
          return {charWidth, visible: inner(line ?? this.probe), was: v.state.field(offsets)};
        },
        write: (m, v) => {
          if (m.charWidth > 0 && (m.charWidth !== m.was.charWidth || m.visible !== m.was.visible)) {
            queueMicrotask(() => v.dispatch({effects: setMetrics.of({charWidth: m.charWidth, visible: Math.max(m.visible, 0)})}));
          }
        },
      });
    }
    update(u: ViewUpdate) {
      if (u.geometryChanged && u.state.field(offsets).charWidth) this.measure();
      const o = u.state.field(offsets);
      if (!u.docChanged && !u.geometryChanged && !u.viewportChanged && o === u.startState.field(offsets) && u.state.field(decorations) === u.startState.field(decorations)) return; // new feet, or new widths
      const doc = docOf(u.state.doc);
      this.v.requestMeasure({
        key: this,
        read: (v) => Array.from(v.contentDOM.querySelectorAll<HTMLElement>('.agent-code-foot'), (foot) => {
          const at = Number(foot.getAttribute('data-at'));
          const box = doc.boxes.find((b) => doc.starts[b.open] === at);
          const scroll = foot.querySelector<HTMLElement>('.agent-code-scroll')!;
          return {foot, scroll, at, room: box ? maxOffset(o, doc, box) : 0, width: scroll.clientWidth};
        }),
        write: (feet) => {
          for (const {foot, scroll, at, room, width} of feet) {
            foot.classList.toggle('agent-code-scrolls', room > 0);
            (scroll.firstElementChild as HTMLElement).style.width = `${room + width}px`;
            const px = o.by.get(at) ?? 0;
            if (Math.round(scroll.scrollLeft) !== Math.round(px)) {
              scroll.scrollLeft = px;
              scroll.setAttribute('data-set', String(Math.round(scroll.scrollLeft)));
            }
          }
        },
      });
    }
    destroy() {
      this.sizes.disconnect();
      this.probe.remove();
    }
  });

  // sideways wheel or swipe over a box scrolls it
  let touchX: number | null = null;
  const sideways = (v: EditorView, target: EventTarget | null, dx: number) => {
    const line = (target as Element | null)?.closest?.('.agent-code-line');
    if (!line || !dx) return false;
    const pos = v.posAtDOM(line);
    const doc = docOf(v.state.doc);
    const box = boxOfLine(doc, lineOf(doc, pos));
    if (!box) return false;
    const o = v.state.field(offsets);
    const at = doc.starts[box.open];
    const px = Math.max(0, Math.min(maxOffset(o, doc, box), (o.by.get(at) ?? 0) + dx));
    if (px === (o.by.get(at) ?? 0)) return false;
    v.dispatch({effects: setOffset.of({at, px})});
    return true;
  };
  const scrollEvents = View.domEventHandlers({
    wheel(e, v) {
      const dx = e.deltaX || (e.shiftKey ? e.deltaY : 0);
      if (sideways(v, e.target, dx)) e.preventDefault();
    },
    touchstart(e) {
      touchX = e.touches.length === 1 ? e.touches[0].clientX : null;
    },
    touchmove(e, v) {
      if (touchX === null || e.touches.length !== 1) return;
      const x = e.touches[0].clientX;
      if (sideways(v, e.target, touchX - x)) touchX = x;
    },
  });

  // Esc, then Tab, in a box goes to its language button first (rule 18; Firefox wouldn't stop there). Caught on the
  // way down, as CodeMirror lets Tab after Esc go before any handler of ours runs.
  const escTab = view.ViewPlugin.fromClass(class {
    readonly v: EditorView;
    escapedAt = 0;
    constructor(v: EditorView) {
      this.v = v;
      v.dom.addEventListener('keydown', this.onKey, {capture: true});
    }
    onKey = (e: KeyboardEvent) => {
      if (e.target !== this.v.contentDOM) return;
      if (e.key === 'Escape') this.escapedAt = Date.now();
      if (e.key !== 'Tab' || e.shiftKey || e.ctrlKey || e.metaKey || e.altKey || Date.now() - this.escapedAt > 2000) {
        if (!['Escape', 'Shift', 'Control', 'Alt', 'Meta'].includes(e.key)) this.escapedAt = 0;
        return;
      }
      this.escapedAt = 0;
      const {box} = boxState(this.v.state);
      const at = box && docOf(this.v.state.doc).starts[box.open];
      const button = box && this.v.contentDOM.querySelector<HTMLElement>(`.agent-code-head[data-at="${CSS.escape(String(at))}"] .agent-code-lang`);
      if (!button) return;
      e.preventDefault();
      e.stopPropagation();
      button.focus();
    };
    destroy() {
      this.v.dom.removeEventListener('keydown', this.onKey, {capture: true});
    }
  });

  // the next key press takes the offer away; Tab goes on to it, as it comes right after the editor
  const offerKeys = view.ViewPlugin.fromClass(class {
    readonly v: EditorView;
    constructor(v: EditorView) {
      this.v = v;
      v.dom.addEventListener('keydown', this.onKey, {capture: true});
    }
    onKey = (e: KeyboardEvent) => {
      if (!this.v.state.field(pasted) || ['Shift', 'Control', 'Alt', 'Meta'].includes(e.key)) return;
      if (e.key === 'Tab' && !e.shiftKey && !e.ctrlKey && !e.metaKey && !e.altKey) return;
      this.v.dispatch({effects: dismissOffer.of(null)});
    };
    destroy() {
      this.v.dom.removeEventListener('keydown', this.onKey, {capture: true});
    }
  });

  const hintId = `${opts.field.id}-code-hint`;
  const hint = document.createElement('span');
  hint.id = hintId;
  hint.className = 'tw-sr-only';
  hint.textContent = `Enter ${opts.texts.hint_new_line}, ↓ ${opts.texts.hint_leaves}`;

  // the offer itself, between the text and the buttons row: "Pasted N lines · Make it a code box · ×"
  const offer = document.createElement('div');
  offer.className = 'agent-code-offer';
  offer.hidden = true;
  offer.setAttribute('role', 'group');
  const offerCount = document.createElement('span');
  const offerBox = document.createElement('button');
  offerBox.type = 'button';
  offerBox.className = 'agent-code-offer-box';
  offerBox.innerHTML = svg('octicon-code', 13);
  offerBox.append(opts.texts.offer_box);
  const offerX = document.createElement('button');
  offerX.type = 'button';
  offerX.className = 'agent-code-offer-x';
  offerX.setAttribute('aria-label', opts.texts.offer_dismiss);
  offerX.setAttribute('data-tooltip-content', opts.texts.offer_dismiss);
  offerX.innerHTML = svg('octicon-x', 12);
  offer.append(offerCount, offerBox, offerX);
  const offerSaid = document.createElement('span'); // there before its words, so they are read out
  offerSaid.className = 'tw-sr-only';
  offerSaid.setAttribute('role', 'status');
  const showOffer = (v: EditorView, p: Pasted | null) => {
    if (!p && offer.contains(document.activeElement)) v.focus();
    const words = p ? opts.texts.pasted.replace('%d', () => String(p.count)) : '';
    offerCount.textContent = words;
    offer.setAttribute('aria-label', words);
    offerSaid.textContent = p ? `${words}: ${opts.texts.offer_box}` : '';
    offer.hidden = !p;
    if (p) v.requestMeasure({read: () => null, write: () => offer.scrollIntoView({block: 'nearest'})}); // a phone's keyboard may cover it
  };

  const field = opts.field;
  const looks = () => [view.placeholder(field.placeholder), View.editable.of(!field.disabled)];
  const readOnlyNow = () => state.EditorState.readOnly.of(readOnlyAsked || field.disabled);
  let lastBoxState = '';
  const ed = new View({
    state: state.EditorState.create({
      doc: field.value,
      selection: selectionOf(field),
      extensions: [
        commands.history(),
        state.Prec.highest(view.keymap.of([{any: keys}])),
        view.keymap.of([...commands.historyKeymap, ...commands.defaultKeymap.filter((b) => b.key !== 'Enter' && b.key !== 'Mod-Enter')]),
        lang.markdown({
          base: lang.commonmarkLanguage, codeLanguages: languages, addKeymap: false,
          // read as the chat reads a person's message: fences only (step 1), so the colours follow the same boxes
          extensions: [{remove: ['Blockquote', 'BulletList', 'OrderedList', 'IndentedCode', 'ATXHeading', 'SetextHeading', 'HTMLBlock', 'LinkReference', 'HorizontalRule']}],
        }),
        language.syntaxHighlighting(highlight.classHighlighter),
        language.syntaxHighlighting(highlight.tagHighlighter([ // as the chat colours code: calls by name, nil as true and false
          {tag: [highlight.tags.function(highlight.tags.variableName), highlight.tags.function(highlight.tags.propertyName)], class: 'tok-function'},
          {tag: highlight.tags.null, class: 'tok-bool'},
        ])),
        View.lineWrapping,
        look.of(looks()),
        state.EditorState.tabSize.of(4),
        language.indentUnit.of(' '.repeat(4)),
        readOnly.of(readOnlyNow()),
        offsets, live, invalid, opened, pasted, decorations, followUps, edgeDeletes, typedFence, metrics, scrollEvents, escTab, offerKeys,
        View.editorAttributes.of(() => ({class: field.disabled ? 'agent-prompt-editor agent-prompt-editor-off' : 'agent-prompt-editor'})),
        View.contentAttributes.of((v) => ({
          'aria-labelledby': opts.labelId, 'aria-required': String(opts.required), 'aria-multiline': 'true', spellcheck: 'true', autocorrect: 'on',
          autocapitalize: 'sentences', ...(boxState(v.state).box && {'aria-describedby': hintId}),
          ...(v.state.field(invalid) && {'aria-invalid': 'true'}), ...(field.disabled && {'aria-disabled': 'true'}),
        })),
        View.updateListener.of((u) => {
          if (u.docChanged) menu?.close(); // its box may be gone; a pick closes it before its own edit
          if (u.docChanged) {
            field.value = u.state.doc.toString();
            field.dispatchEvent(new Event('input', {bubbles: true}));
          }
          if (u.state.field(pasted) !== u.startState.field(pasted)) showOffer(u.view, u.state.field(pasted));
          if (u.docChanged || u.selectionSet || u.focusChanged) {
            const {box, canBox} = boxState(u.state);
            const now = `${Boolean(box)} ${canBox}`;
            if (now !== lastBoxState) {
              lastBoxState = now;
              opts.onBoxState({inBox: Boolean(box), canBox});
            }
          }
        }),
      ],
    }),
  });
  field.after(ed.dom);
  ed.dom.after(offer);
  ed.dom.append(hint, offerSaid);
  const leaveOffer = () => {
    ed.dispatch({effects: dismissOffer.of(null)});
    ed.focus();
  };
  for (const button of [offerBox, offerX]) button.addEventListener('mousedown', (e) => e.preventDefault()); // the caret and a phone's keyboard stay
  offerBox.addEventListener('click', () => {
    const p = ed.state.field(pasted);
    if (!p || ed.state.readOnly) return;
    run(ed, boxPasted(docOf(ed.state.doc), p.from, p.to), 'input');
    ed.focus();
  });
  offerX.addEventListener('click', leaveOffer);
  offer.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') leaveOffer();
  });
  const follow = new MutationObserver(() => { // the page sets them on its field, as before the swap
    if (field.disabled) {
      menu?.close();
      if (ed.hasFocus) ed.contentDOM.blur();
    }
    ed.dispatch({effects: [look.reconfigure(looks()), readOnly.reconfigure(readOnlyNow()), ...(field.disabled ? [dismissOffer.of(null)] : [])]});
  });
  follow.observe(field, {attributes: true, attributeFilter: ['placeholder', 'disabled']});
  const first = boxState(ed.state);
  opts.onBoxState({inBox: Boolean(first.box), canBox: first.canBox});

  return {
    view: ed,
    dom: ed.dom,
    setValue(text, caret) {
      const now = ed.state.doc.toString();
      if (now === text) return;
      let start = 0;
      while (start < now.length && start < text.length && now[start] === text[start]) start++;
      let end = 0;
      while (end < now.length - start && end < text.length - start && now[now.length - 1 - end] === text[text.length - 1 - end]) end++;
      ed.dispatch({
        changes: {from: start, to: now.length - end, insert: text.slice(start, text.length - end)},
        ...(caret === 'end' && {selection: {anchor: text.length}}),
        annotations: state.Transaction.remote.of(true), // written as asked, with nothing added
      });
    },
    select(from, to) {
      const len = ed.state.doc.length;
      ed.dispatch({selection: {anchor: Math.min(from, len), head: Math.min(to, len)}, scrollIntoView: true});
    },
    insert(text) {
      ed.dispatch(ed.state.replaceSelection(text), {userEvent: 'input', scrollIntoView: true});
    },
    readOnly(on) {
      readOnlyAsked = on;
      ed.dispatch({effects: [readOnly.reconfigure(readOnlyNow()), ...(on ? [dismissOffer.of(null)] : [])]});
    },
    live(range) {
      ed.dispatch({effects: setLive.of(range)});
    },
    invalid(on) {
      if (ed.state.field(invalid) !== on) ed.dispatch({effects: setInvalid.of(on)}); // an edit already cleared it, and input listeners run inside the edit's update
    },
    toggleBox() {
      const st = ed.state;
      if (st.readOnly) return;
      const doc = docOf(st.doc);
      const {from, to, head} = st.selection.main;
      const {box, canBox: boxable} = boxState(st);
      if (box) run(ed, unbox(doc, box, head), 'delete');
      else if (boxable && from === to) run(ed, openBox(doc, head), 'input');
      else if (boxable) run(ed, boxLines(doc, ...selectedLines(doc, from, to)), 'input');
      ed.focus();
    },
    closeMenu() {
      menu?.close();
    },
    destroy() {
      follow.disconnect();
      menu?.close();
      ed.destroy();
      hint.remove();
      offer.remove();
    },
  };
}
