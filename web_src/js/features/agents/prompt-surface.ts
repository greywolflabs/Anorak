import {toggleElem} from '../../utils/dom.ts';
import {touchScreen} from './enter-sends.ts';
import type {PromptEditor, PromptEditorOptions, PromptEditorTexts} from '../../modules/prompt-editor/prompt-editor.ts';
import type {LanguageSource} from '../../modules/prompt-editor/language-menu.ts';

// PromptSurface is everything that reads or fills a prompt box, in either of its forms: the plain textarea, or the
// code-box editor that takes its place once loaded. The textarea stays the form's field in both: the editor writes its
// text there with an input event per edit, which is the box's "the text changed" signal.
export type PromptSurface = {
  readonly field: HTMLTextAreaElement,
  element: () => HTMLElement, // where the focus and the keys are
  value: () => string,
  setValue: (text: string, caret?: 'end' | 'keep') => void, // as typed: an input event follows
  selection: () => {from: number, to: number},
  select: (from: number, to?: number) => void,
  insert: (text: string) => void,
  focus: () => void,
  hasFocus: () => boolean,
  visible: () => boolean,
  readOnly: (on: boolean) => void,
  live: (range: {from: number, to: number} | null) => boolean, // false: this form can't grey words, a mirror must
  invalid: (on: boolean) => void,
  composing: () => boolean,
  editor: () => PromptEditor | null,
};

const surfaces = new WeakMap<HTMLTextAreaElement, PromptSurface>();
const editors = new WeakMap<HTMLTextAreaElement, PromptEditor>();
const composingFields = new WeakSet<HTMLTextAreaElement>();

// promptSurface is the one surface of a prompt box's textarea, the same object before and after the swap
export function promptSurface(field: HTMLTextAreaElement): PromptSurface {
  let surface = surfaces.get(field);
  if (!surface) surfaces.set(field, surface = makeSurface(field));
  return surface;
}

function makeSurface(field: HTMLTextAreaElement): PromptSurface {
  const ed = () => editors.get(field) ?? null;
  field.addEventListener('compositionstart', () => composingFields.add(field));
  field.addEventListener('compositionend', () => composingFields.delete(field));
  const typed = () => field.dispatchEvent(new Event('input', {bubbles: true}));
  return {
    field,
    element: () => ed()?.view.contentDOM ?? field,
    value: () => field.value, // the editor keeps it up to date
    setValue(text, caret = 'end') {
      const editor = ed();
      if (editor) {
        editor.setValue(text, caret);
        return;
      }
      if (field.value === text) return;
      const [from, to] = [field.selectionStart, field.selectionEnd];
      field.value = text;
      if (caret === 'end') field.setSelectionRange(text.length, text.length);
      else field.setSelectionRange(Math.min(from, text.length), Math.min(to, text.length));
      typed();
    },
    selection() {
      const editor = ed();
      if (!editor) return {from: field.selectionStart, to: field.selectionEnd};
      const {from, to} = editor.view.state.selection.main;
      return {from, to};
    },
    select(from, to = from) {
      const editor = ed();
      if (editor) editor.select(from, to);
      else field.setSelectionRange(from, to);
    },
    insert(text) {
      const editor = ed();
      if (editor) {
        editor.insert(text);
        return;
      }
      field.setRangeText(text, field.selectionStart, field.selectionEnd, 'end');
      typed();
    },
    focus() {
      const editor = ed();
      if (editor) editor.view.focus();
      else field.focus();
    },
    hasFocus: () => document.activeElement === (ed()?.view.contentDOM ?? field), // view.hasFocus also asks for the window's focus
    visible: () => (ed()?.dom ?? field).offsetParent !== null,
    readOnly(on) {
      field.readOnly = on;
      ed()?.readOnly(on);
    },
    live(range) {
      const editor = ed();
      if (!editor) return false;
      editor.live(range);
      return true;
    },
    invalid(on) {
      const editor = ed();
      if (editor) editor.invalid(on);
      else field.setAttribute('aria-invalid', String(on));
    },
    composing: () => ed()?.view.composing ?? composingFields.has(field),
    editor: ed,
  };
}

type Loader = () => Promise<(opts: PromptEditorOptions) => PromptEditor>;
const loadEditor: Loader = async () => (await import('../../modules/prompt-editor/prompt-editor.ts')).loadPromptEditor();

// upgradePrompt swaps a prompt box's textarea for the code-box editor (rule 3): its parts are asked for only after the
// page finished loading, or at the box's first focus, whichever comes first; the swap waits while text is being
// composed, a send is on its way (host's aria-busy) or voice typing listens (host's data-voice), keeps the text,
// selection, scroll and focus, and leaves the plain box as it was when anything fails. host defaults to the field's
// form; an aborted signal stops the swap, or takes the editor back out.
export function upgradePrompt(surface: PromptSurface, {button, onSend, languages, host, signal, load = loadEditor}: {button: HTMLButtonElement,
  onSend: (e: KeyboardEvent) => void, languages?: LanguageSource, host?: HTMLElement, signal?: AbortSignal, load?: Loader}): Promise<boolean> {
  const field = surface.field;
  const form = host ?? field.form!;
  const texts: PromptEditorTexts = JSON.parse(button.getAttribute('data-texts')!);
  return new Promise((done) => {
    const go = async () => {
      try {
        const create = await load();
        await free();
        done(!signal?.aborted && swap(create));
      } catch (err) {
        console.error('the code-box editor did not load; the plain box stays', err);
        done(false);
      }
    };
    let asked = false;
    const ask = () => {
      if (!asked) go();
      asked = true;
    };
    if (signal?.aborted) return done(false);
    signal?.addEventListener('abort', () => done(false), {once: true});
    if (document.readyState === 'complete') setTimeout(ask, 0); // after the load event's own work
    else window.addEventListener('load', () => setTimeout(ask, 0), {once: true, signal});
    field.addEventListener('focus', ask, {once: true, signal});
  });

  function free(): Promise<void> {
    const busy = () => composingFields.has(field) || form.hasAttribute('aria-busy') || form.hasAttribute('data-voice');
    return new Promise((resolve) => {
      const stop = new AbortController();
      signal?.addEventListener('abort', () => {
        stop.abort();
        resolve();
      }, {once: true, signal: stop.signal});
      const check = () => {
        if (busy() || stop.signal.aborted) return;
        stop.abort();
        resolve();
      };
      const watch = new MutationObserver(check);
      stop.signal.addEventListener('abort', () => watch.disconnect());
      watch.observe(form, {attributes: true, attributeFilter: ['aria-busy', 'data-voice']});
      field.addEventListener('compositionend', () => setTimeout(check, 0), {signal: stop.signal}); // before the composed text's input
      check();
    });
  }

  function swap(create: (opts: PromptEditorOptions) => PromptEditor): boolean {
    const label = form.querySelector<HTMLLabelElement>(`label[for="${CSS.escape(field.id)}"]`);
    const labelHadId = Boolean(label?.id);
    const hadFocus = document.activeElement === field;
    const scrollTop = field.scrollTop;
    const required = field.required;
    let editor: PromptEditor | null = null;
    try {
      if (label && !label.id) label.id = `${field.id}-label`;
      editor = create({
        field, texts, labelId: label?.id ?? '', required, touch: touchScreen, onSend, languageSource: languages,
        onBoxState({inBox, canBox}) {
          button.setAttribute('aria-pressed', String(inBox));
          button.setAttribute('aria-disabled', String(!inBox && !canBox));
        },
      });
      const view = editor.view;
      view.requestMeasure({read: () => null, write: () => { view.scrollDOM.scrollTop = scrollTop }});
      editors.set(field, editor);
      const repoPicked = new MutationObserver(() => editors.get(field)?.closeMenu()); // its repository section was another's
      repoPicked.observe(form, {attributes: true, attributeFilter: ['data-action']});
      const codeClick = () => {
        if (button.getAttribute('aria-disabled') !== 'true') editors.get(field)?.toggleBox();
      };
      const keepCaret = (e: MouseEvent) => e.preventDefault(); // the editor keeps the caret
      field.classList.add('tw-hidden');
      field.required = false; // a hidden required field would stop every send; the form checks it instead
      label?.removeAttribute('for');
      button.addEventListener('mousedown', keepCaret);
      button.addEventListener('click', codeClick);
      toggleElem(button, true);
      signal?.addEventListener('abort', () => { // the plain box again, as it was before the swap
        repoPicked.disconnect();
        button.removeEventListener('mousedown', keepCaret);
        button.removeEventListener('click', codeClick);
        toggleElem(button, false);
        editors.delete(field);
        editor!.destroy();
        field.classList.remove('tw-hidden');
        field.required = required;
        if (label) label.setAttribute('for', field.id);
      }, {once: true});
      if (hadFocus) view.focus();
      return true;
    } catch (err) {
      editors.delete(field);
      editor?.destroy();
      field.classList.remove('tw-hidden');
      field.required = required;
      if (label) {
        label.setAttribute('for', field.id);
        if (!labelHadId) label.removeAttribute('id');
      }
      if (hadFocus) field.focus();
      console.error('the code-box editor failed; the plain box stays', err);
      return false;
    }
  }
}
