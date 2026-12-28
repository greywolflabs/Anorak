import {isMac} from '../../utils.ts';
import {toggleElem} from '../../utils/dom.ts';
import {svg} from '../../svg.ts';
import {startVoiceTyping, voiceTypingPossible, type VoiceFinished, type VoiceRecorder, type VoiceUse} from '../../modules/voice-typing.ts';
import {promptSurface, type PromptSurface} from './prompt-surface.ts';

type Texts = VoiceBoxTexts & {mic: string, stop: string, check: string, admins_only: string};

export const voiceBars = 7;

// voiceBarScale is how tall bar i of the level meter is, the newest level on the right
export function voiceBarScale(levels: number[], i: number): number {
  return Math.max(0.2, Math.min(1, (levels[levels.length - voiceBars + i] ?? 0) * 4));
}

// voiceInsert puts words between the text before and after the cursor, a space on each side only where there is none
// yet; caret is where the words end.
export function voiceInsert(before: string, words: string, after: string): {text: string, caret: number} {
  if (!words) return {text: before + after, caret: before.length};
  const lead = before && !/\s$/.test(before) ? ' ' : '';
  const trail = after && !/^[\s.,!?;:)\]}]/.test(after) ? ' ' : '';
  const head = before + lead + words;
  return {text: head + trail + after, caret: head.length};
}

export function isVoiceKey(e: KeyboardEvent): boolean {
  return e.code === 'Space' && e.shiftKey && !e.altKey && (isMac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey);
}

// voiceRebase follows a change someone else made in the box since the words were last written there (a line note, a
// draft from another tab): a change only before the words, or only after them, becomes that part as it is now; null when
// it touches the words.
export function voiceRebase(last: string, now: string, before: string, after: string): {before: string, after: string} | null {
  const most = Math.min(last.length, now.length);
  let same = 0;
  while (same < most && last[same] === now[same]) same++;
  let tail = 0;
  while (tail < most - same && last[last.length - 1 - tail] === now[now.length - 1 - tail]) tail++;
  const grew = now.length - last.length;
  if (last.length - tail <= before.length) return {before: now.slice(0, before.length + grew), after};
  if (same >= last.length - after.length) return {before, after: now.slice(now.length - after.length - grew)};
  return null;
}

const mirrored = ['fontFamily', 'fontSize', 'fontWeight', 'fontStyle', 'lineHeight', 'letterSpacing', 'wordSpacing', 'textIndent',
  'textTransform', 'tabSize', 'paddingTop', 'paddingLeft', 'paddingBottom', 'borderTopWidth', 'borderRightWidth',
  'borderBottomWidth', 'borderLeftWidth'] as const;

export type VoiceState = 'listening' | 'finishing' | null;

// how a box shows voice typing: Home's prompt box draws it in its own elements, a task's reply box in Vue state
export type VoiceView = {
  look: (state: VoiceState) => void,
  line: (message: string, trouble: boolean, adminLink: boolean) => void, // '' hides it
  said: (text: string) => void, // for a screen reader
  levels: (levels: number[]) => void, // the last ones, oldest first
  time: (text: string) => void,
};

export type VoiceBoxTexts = {listening: string, listening_short: string, stopped: string, blocked: string, no_mic: string, lost: string};

export type VoiceBox = {
  toggle: () => void,
  stop: () => void,
  active: () => boolean,
  key: (e: KeyboardEvent) => boolean, // true when it took the key, which the box's own keys then leave alone
  typed: () => void, // the box changed by a typed key
  leave: () => void, // the page goes away: the words stay, the mic light goes off
  close: () => void, // the box goes away: leave, and let go of it
};

// voiceTyping is the mic of a prompt box: click or Ctrl+Shift+Space starts and stops it, Esc and Enter stop it, and the
// words go where the cursor was, the live ones grey: marked in the code-box editor, or in a mirror over the textarea
// inside box. Nothing is ever sent from here.
export function voiceTyping({text, surface = promptSurface(text), box, use, texts, view, canStart, current = () => surface.value()}: {text: HTMLTextAreaElement,
  surface?: PromptSurface, box: HTMLElement, use: VoiceUse, texts: VoiceBoxTexts, view: VoiceView, canStart: () => boolean, current?: () => string}): VoiceBox {
  let recorder: VoiceRecorder | null = null;
  let state: VoiceState = null;
  let original = ''; // the box as it was, until a word is heard
  let before = '';
  let after = '';
  let shown = ''; // the words in the box now, settled and live
  let wrote = ''; // the box as this last left it
  let wroteIt = false; // the input event is ours, not a typed change
  let mirror: HTMLElement | null = null;
  let marked = false; // the editor greys the live words itself
  let clock: ReturnType<typeof setInterval> | null = null;
  let levels: number[] = [];

  const picked = (): [number, number] => [before.length, original.length - after.length];

  const drawMirror = (settled: string, live: string) => {
    const words = [settled, live].filter(Boolean).join(' ');
    const put = words ? voiceInsert(before, words, after) : {text: original, caret: original.length};
    const liveFrom = live ? put.caret - live.length : put.caret;
    if (marked) surface.live(live ? {from: liveFrom, to: put.caret} : null);
    if (!mirror) return;
    const plain = document.createElement('span');
    plain.textContent = put.text.slice(0, liveFrom);
    const grey = document.createElement('span');
    grey.className = 'agent-voice-live';
    grey.textContent = put.text.slice(liveFrom, put.caret);
    const rest = document.createElement('span');
    rest.textContent = `${put.text.slice(put.caret)}\u200b`; // a last empty line keeps its height, as in the textarea
    mirror.replaceChildren(plain, grey, rest);
  };
  const placeMirror = () => {
    if (!mirror) return;
    const scrollbar = text.offsetWidth - text.clientWidth - text.clientLeft * 2;
    mirror.style.top = `${text.offsetTop}px`;
    mirror.style.left = `${text.offsetLeft}px`;
    mirror.style.width = `${text.offsetWidth}px`;
    mirror.style.height = `${text.offsetHeight}px`;
    mirror.style.paddingRight = `${parseFloat(getComputedStyle(text).paddingRight) + Math.max(0, scrollbar)}px`;
    mirror.scrollTop = text.scrollTop;
  };
  const makeMirror = () => {
    marked = surface.live(null);
    if (marked) return;
    mirror = document.createElement('div');
    mirror.className = 'agent-voice-mirror';
    mirror.setAttribute('aria-hidden', 'true');
    const style = getComputedStyle(text);
    for (const name of mirrored) mirror.style[name] = style[name];
    box.append(mirror);
    text.classList.add('agent-voice-hidden-text');
  };
  const dropMirror = () => {
    if (marked) surface.live(null);
    marked = false;
    mirror?.remove();
    mirror = null;
    text.classList.remove('agent-voice-hidden-text');
  };

  const look = (next: VoiceState) => {
    state = next;
    surface.readOnly(next !== null); // a typed key can't move where the words go; stop, fix, talk again
    view.look(next);
  };
  const end = () => {
    if (clock) clearInterval(clock);
    clock = null;
    recorder = null;
    dropMirror();
    look(null);
  };

  // follows what someone else wrote in the box meanwhile; false when it wrote over the words, which ends the recording
  const follow = (): boolean => {
    const now = current(); // a Vue box's draft, which may be ahead of its textarea
    if (now === wrote) return true;
    const moved = voiceRebase(wrote, now, before, after);
    if (!moved) {
      const leaving = recorder;
      end();
      view.line('', false, false);
      view.said(texts.stopped);
      leaving?.cancel();
      return false;
    }
    const middle = original.slice(before.length, original.length - after.length);
    ({before, after} = moved);
    original = before + middle + after;
    wrote = now;
    return true;
  };

  const write = (words: string) => { // as if typed: the box grows, the draft keeps it, the next send is a new one
    const put = words ? voiceInsert(before, words, after) : {text: original, caret: -1};
    shown = words;
    if (surface.value() !== put.text) {
      wroteIt = true;
      surface.setValue(put.text, 'keep');
      wroteIt = false;
    }
    wrote = surface.value();
    if (words) surface.select(put.caret);
    else surface.select(...picked());
  };

  const finish = (words: string) => {
    if (!follow()) return;
    end();
    write(words);
    view.said(texts.stopped);
  };

  const start = () => {
    if (recorder || !canStart()) return;
    original = surface.value();
    wrote = original;
    const {from, to} = surface.selection();
    before = original.slice(0, from);
    after = original.slice(to);
    shown = '';
    levels = [];
    view.levels([]);
    view.time('0:00');
    recorder = startVoiceTyping({ // first, inside the click or key press: Safari starts audio only from one
      use,
      texts: {blocked: texts.blocked, noMic: texts.no_mic, lost: texts.lost},
      onUpdate: (settled, live, problem) => {
        if (!follow()) return;
        if (settled || live || !shown) { // an empty update never takes back words shown
          write([settled, live].filter(Boolean).join(' '));
          drawMirror(settled, live);
          placeMirror();
        }
        if (problem) view.line(problem, true, true);
        else view.line(texts.listening, false, false);
        view.said(problem || texts.listening_short);
      },
      onListening: () => {
        const began = Date.now();
        clock = setInterval(() => {
          const s = Math.floor((Date.now() - began) / 1000);
          view.time(`${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`);
        }, 1000);
      },
      onLevel: (level) => {
        levels = [...levels.slice(1 - voiceBars), level];
        view.levels(levels);
      },
      onFinished: (r: VoiceFinished) => {
        finish(r.text || shown);
        if (r.message) {
          view.line(r.message, true, true);
          view.said(r.message);
        } else {
          view.line('', false, false);
        }
      },
      onError: (message, kept) => {
        finish(kept?.text || shown);
        view.line(message, true, false);
        view.said(message); // what stopped it, and what to do, for a screen reader too
      },
    });
    look('listening');
    makeMirror();
    drawMirror('', '');
    placeMirror();
    view.line(texts.listening, false, false);
    view.said(texts.listening_short);
    surface.focus();
  };
  const stop = () => {
    if (!recorder || state !== 'listening') return;
    look('finishing');
    recorder.stop();
  };
  const toggle = () => (recorder ? stop() : start());

  const leave = () => {
    const leaving = recorder;
    if (!leaving) return;
    finish(shown);
    view.line('', false, false);
    leaving.cancel();
  };

  const onScroll = () => mirror && (mirror.scrollTop = text.scrollTop);
  text.addEventListener('scroll', onScroll);
  const sizes = new ResizeObserver(placeMirror); // the window, or the box growing with the words
  sizes.observe(text);

  return {
    toggle,
    stop,
    active: () => state !== null,
    key(e) {
      if (e.isComposing) return false;
      if (isVoiceKey(e)) {
        e.preventDefault();
        e.stopPropagation();
        if (!e.repeat) toggle();
        return true;
      }
      if (state && (e.key === 'Enter' || e.key === 'Escape')) {
        e.preventDefault();
        e.stopPropagation();
        stop();
        return true;
      }
      return false;
    },
    typed() {
      if (!wroteIt && !state) view.line('', false, false); // a typed change: the last line was about the recording before
    },
    leave,
    close() {
      leave();
      sizes.disconnect();
      text.removeEventListener('scroll', onScroll);
    },
  };
}

// The mic of Home's prompt box (templates/shared/anorak/task_prompt.tmpl), drawn in the form's own elements.
export function initVoicePrompt(form: HTMLFormElement) {
  const mic = form.querySelector<HTMLButtonElement>('.agent-voice');
  if (!mic || !voiceTypingPossible()) return;
  const text = form.querySelector<HTMLTextAreaElement>('textarea[name=text]')!;
  const meter = form.querySelector<HTMLElement>('.agent-voice-meter')!;
  const time = meter.querySelector<HTMLElement>('.agent-voice-time')!;
  const barEls = Array.from(meter.querySelectorAll<HTMLElement>('.agent-voice-bars > i'));
  const line = form.querySelector<HTMLElement>('.agent-voice-line')!;
  const said = form.querySelector<HTMLElement>('.agent-voice-said')!;
  const texts: Texts = JSON.parse(mic.getAttribute('data-texts')!);
  const adminUrl = mic.getAttribute('data-admin-url');
  const idleTip = isMac ? mic.getAttribute('data-tooltip-content')!.replace('(Ctrl+Shift+Space)', '(⌘⇧Space)') : mic.getAttribute('data-tooltip-content')!;
  mic.setAttribute('data-tooltip-content', idleTip);
  mic.setAttribute('aria-keyshortcuts', isMac ? 'Meta+Shift+Space' : 'Control+Shift+Space');
  toggleElem(mic, true);

  const view: VoiceView = {
    look(state) {
      if (state) form.setAttribute('data-voice', state);
      else form.removeAttribute('data-voice');
      const on = state !== null;
      mic.setAttribute('aria-pressed', String(on));
      mic.setAttribute('aria-label', on ? texts.stop : texts.mic);
      mic.setAttribute('data-tooltip-content', on ? texts.stop : idleTip);
      toggleElem(meter, state === 'listening');
    },
    line(message, trouble, adminLink) {
      line.replaceChildren();
      if (!message) {
        toggleElem(line, false);
        return;
      }
      line.classList.toggle('agent-voice-trouble', trouble);
      if (trouble) line.insertAdjacentHTML('afterbegin', svg('octicon-alert', 14, 'agent-voice-alert'));
      const words = document.createElement('span');
      words.textContent = message;
      line.append(words);
      if (adminLink && adminUrl) {
        const link = document.createElement('a');
        link.href = adminUrl;
        link.textContent = texts.check;
        words.append(' ', link, ` ${texts.admins_only}`);
      }
      toggleElem(line, true);
    },
    said(words) {
      if (said.textContent !== words) said.textContent = words; // said once, when it changes
    },
    levels(levels) {
      for (const [i, bar] of barEls.entries()) bar.style.transform = `scaleY(${voiceBarScale(levels, i)})`;
    },
    time(words) {
      time.textContent = words;
    },
  };
  const surface = promptSurface(text);
  const voice = voiceTyping({text, surface, box: text.closest<HTMLElement>('.agent-prompt')!, use: 'prompt', texts, view,
    canStart: () => !form.hasAttribute('aria-busy')});

  mic.addEventListener('click', voice.toggle);
  form.addEventListener('keydown', (e) => { // before the box's own Enter, which sends
    if (e.target === mic || surface.element().contains(e.target as Node)) voice.key(e);
  }, {capture: true});
  form.parentElement!.addEventListener('submit', (e) => { // Start task while listening stops it, as Enter does
    if (e.target !== form || !voice.active()) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    voice.stop();
  }, {capture: true});
  text.addEventListener('input', voice.typed);
  window.addEventListener('pagehide', voice.leave); // the mic light goes off with the page, which comes back from the cache as a plain box
}
