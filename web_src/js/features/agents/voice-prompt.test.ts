import {initVoicePrompt, voiceInsert, voiceRebase} from './voice-prompt.ts';
import {startVoiceTyping, type VoiceOptions} from '../../modules/voice-typing.ts';

vi.mock('../../modules/voice-typing.ts', () => ({voiceTypingPossible: () => true, startVoiceTyping: vi.fn()}));

test('voiceInsert puts the words at the cursor with one space on each side, only where none is', () => {
  expect(voiceInsert('', 'fix the flicker', '')).toEqual({text: 'fix the flicker', caret: 15});
  expect(voiceInsert('Then', 'fix it', '')).toEqual({text: 'Then fix it', caret: 11});
  expect(voiceInsert('Then ', 'fix it', 'now')).toEqual({text: 'Then fix it now', caret: 11});
  expect(voiceInsert('Then ', 'fix it', '. Done')).toEqual({text: 'Then fix it. Done', caret: 11});
});

test('voiceRebase keeps a change made before or after the words, and gives up on one in them', () => {
  const last = 'Fix the sidebar bug';
  expect(voiceRebase(last, 'Now fix the sidebar bug', 'Fix the ', ' bug')).toEqual({before: 'Now fix the ', after: ' bug'});
  expect(voiceRebase(last, 'Please Fix the sidebar bug', 'Fix the ', ' bug')).toEqual({before: 'Please Fix the ', after: ' bug'});
  expect(voiceRebase(last, 'Fix the sidebar bug\nsrc/a.ts:3', 'Fix the ', ' bug')).toEqual({before: 'Fix the ', after: ' bug\nsrc/a.ts:3'});
  expect(voiceRebase(last, 'Fix the side bug', 'Fix the ', ' bug')).toBeNull();
  expect(voiceRebase('ab', 'aXb', 'a', 'b')).toEqual({before: 'aX', after: 'b'}); // nothing heard yet: a change between goes before the cursor
});

const texts = {mic: 'Talk', stop: 'Stop listening', listening: 'Listening.', listening_short: 'Listening', stopped: 'Stopped',
  blocked: 'blocked', no_mic: 'no mic', lost: 'lost', check: 'Check Voice typing', admins_only: '(admins only)'};

// the box as task_prompt.tmpl draws it with the mic, and a send that counts, as repo-agents-new.ts's
function setUp(value: string, from: number, to: number) {
  document.body.innerHTML = `<div id="wrap"><form class="agent-task-form">
    <div class="agent-prompt"><textarea name="text"></textarea>
      <div class="agent-prompt-go"><span class="agent-voice-meter tw-hidden"><span class="agent-voice-bars"><i></i></span><span class="agent-voice-time"></span></span>
        <button type="button" class="agent-voice tw-hidden" data-tooltip-content="Talk (Ctrl+Shift+Space)" data-admin-url="/-/admin/agents#voice-typing"></button>
        <button type="submit">Start task</button></div></div>
    <div class="agent-voice-line tw-hidden"></div><span class="agent-voice-said"></span></form></div>`;
  const form = document.querySelector('form')!;
  form.querySelector('.agent-voice')!.setAttribute('data-texts', JSON.stringify(texts));
  const text = form.querySelector('textarea')!;
  text.value = value;
  text.setSelectionRange(from, to);
  const sent = {count: 0};
  form.addEventListener('submit', (e) => {
    e.preventDefault();
    sent.count++;
  });
  text.addEventListener('keydown', (e) => e.key === 'Enter' && form.requestSubmit());
  const recorder = {stop: vi.fn(), cancel: vi.fn()};
  let opts: VoiceOptions | undefined;
  vi.mocked(startVoiceTyping).mockImplementation((o) => {
    opts = o;
    return recorder;
  });
  initVoicePrompt(form);
  return {form, text, mic: form.querySelector<HTMLButtonElement>('.agent-voice')!, line: form.querySelector<HTMLElement>('.agent-voice-line')!,
    sent, recorder, opts: () => opts!};
}
const key = (el: Element, k: string, more: KeyboardEventInit = {}) => el.dispatchEvent(new KeyboardEvent('keydown', {key: k, bubbles: true, cancelable: true, ...more}));

test('the words replace the picked text as they come; Enter only stops, and the final text stays', () => {
  const {form, text, mic, sent, recorder, opts} = setUp('Fix the bug now', 4, 7);
  mic.click();
  expect(form.getAttribute('data-voice')).toBe('listening'); // at once, before the microphone answers
  opts().onUpdate('the', 'sidebar', '');
  expect(text.value).toBe('Fix the sidebar bug now');
  expect(text.readOnly).toBe(true);
  expect(form.querySelector('.agent-voice-live')!.textContent).toBe('sidebar');
  key(text, 'Enter');
  expect(sent.count).toBe(0);
  expect(recorder.stop).toHaveBeenCalledTimes(1);
  expect(form.getAttribute('data-voice')).toBe('finishing');
  form.requestSubmit(); // Start task while the last words come back
  expect(sent.count).toBe(0);
  opts().onFinished({text: 'the sidebar flicker', whole: true});
  expect(text.value).toBe('Fix the sidebar flicker bug now');
  expect(form.hasAttribute('data-voice')).toBe(false);
  expect(text.readOnly).toBe(false);
  expect(form.querySelector('.agent-voice-mirror')).toBeNull();
});

test('nothing heard gives the box and its selection back', () => {
  const {form, text, mic, sent, opts} = setUp('Fix the bug', 4, 7);
  mic.click();
  form.requestSubmit(); // Start task stops it, while the browser still asks for the microphone
  expect(sent.count).toBe(0);
  expect(form.getAttribute('data-voice')).toBe('finishing');
  mic.click(); // a second click does nothing until it has finished
  opts().onFinished({text: '', whole: false});
  expect(text.value).toBe('Fix the bug');
  expect([text.selectionStart, text.selectionEnd]).toEqual([4, 7]);
  expect(form.hasAttribute('data-voice')).toBe(false);
});

test('an error keeps the words shown; the shortcut starts and stops, a held key once', () => {
  const {text, line, recorder, opts} = setUp('', 0, 0);
  key(text, ' ', {code: 'Space', ctrlKey: true, shiftKey: true});
  key(text, ' ', {code: 'Space', ctrlKey: true, shiftKey: true, repeat: true});
  opts().onUpdate('testing one', 'two', 'The speech server isn\'t answering');
  expect(line.textContent).toContain('Check Voice typing (admins only)');
  expect(document.querySelector('.agent-voice-said')!.textContent).toBe('The speech server isn\'t answering');
  key(text, ' ', {code: 'Space', ctrlKey: true, shiftKey: true});
  expect(recorder.stop).toHaveBeenCalledTimes(1);
  opts().onError('Stopped, as you started voice typing somewhere else.', {text: '', whole: false});
  expect(text.value).toBe('testing one two');
  expect(line.textContent).toContain('somewhere else');
  expect(line.textContent).not.toContain('Check Voice typing');
  expect(document.querySelector('.agent-voice-said')!.textContent).toContain('somewhere else'); // said to a screen reader too
});

test('an empty update or final text keeps the words already shown', () => {
  const {text, mic, opts} = setUp('', 0, 0);
  mic.click();
  opts().onUpdate('', 'hello there', '');
  opts().onUpdate('', '', 'The speech server isn\'t answering');
  expect(text.value).toBe('hello there');
  opts().onFinished({text: '', whole: false});
  expect(text.value).toBe('hello there');
});

test('words keep coming after a note was added at the end of the box meanwhile', () => {
  const {text, mic, opts} = setUp('Check this', 10, 10);
  mic.click();
  opts().onUpdate('please', '', '');
  expect(text.value).toBe('Check this please');
  text.value += '\n\nsrc/a.ts:3'; // a line note, as the reply box gets one
  opts().onUpdate('please', 'now', '');
  expect(text.value).toBe('Check this please now\n\nsrc/a.ts:3');
  text.value = 'Something else';
  opts().onUpdate('please now', 'too', ''); // written over the words: it stops, the box as it is
  expect(text.value).toBe('Something else');
  expect(text.readOnly).toBe(false);
});

test('leaving the page ends it with the words kept and the box usable', () => {
  const {form, text, mic, recorder, opts} = setUp('', 0, 0);
  mic.click();
  opts().onUpdate('hello', 'there', '');
  window.dispatchEvent(new PageTransitionEvent('pagehide', {persisted: true}));
  expect(recorder.cancel).toHaveBeenCalledTimes(1);
  expect(text.value).toBe('hello there');
  expect(form.hasAttribute('data-voice')).toBe(false);
  expect(text.readOnly).toBe(false);
});
