import {POST} from '../modules/fetch.ts';
import {startVoiceTyping, voiceTypingPossible, type VoiceRecorder} from '../modules/voice-typing.ts';

type Answer = {ok: boolean, warning?: boolean, message: string, key_set?: boolean, key_placeholder?: string};

const testSeconds = 5;

// Site Administration › Agents › Voice typing: Save and both tests answer under the buttons, without a reload.
// The tests try the form as typed, saved or not.
export function initAdminVoiceTyping() {
  const form = document.querySelector<HTMLFormElement>('#voice-typing-form');
  if (!form) return;
  const result = form.querySelector<HTMLElement>('.voice-typing-result')!;
  const key = form.querySelector<HTMLInputElement>('#voice-typing-key')!;
  const removeKey = form.querySelector<HTMLInputElement>('#voice-typing-remove-key'); // not drawn while app.ini sets the key
  let recorder: VoiceRecorder | null = null; // Test with my voice, while it records

  const show = (state: 'positive' | 'negative' | 'warning' | 'info', message: string) => {
    result.className = `voice-typing-result ui message tw-mt-4 ${state}`;
    result.textContent = message;
  };

  const send = async (button: HTMLButtonElement, url: string) => {
    if (form.querySelector('.ui.button.loading') || recorder) return;
    button.classList.add('loading');
    let answer: Answer = {ok: false, message: form.getAttribute('data-failed')!};
    try {
      const resp = await POST(url, {data: new FormData(form)});
      if (resp.ok) answer = await resp.json();
    } catch {
      // the failed message stays
    } finally {
      button.classList.remove('loading');
    }
    let state: 'positive' | 'negative' | 'warning' = answer.ok ? 'positive' : 'negative';
    if (answer.warning) state = 'warning';
    show(state, answer.message);
    if (answer.key_placeholder) { // saved: the typed key is now the saved one
      key.value = '';
      key.placeholder = answer.key_placeholder;
      if (removeKey) {
        removeKey.checked = false;
        removeKey.closest('.voice-typing-remove-key')!.classList.toggle('tw-hidden', !answer.key_set);
      }
    }
  };

  form.addEventListener('submit', (e) => {
    e.preventDefault();
    send(form.querySelector<HTMLButtonElement>('button[type=submit]')!, form.action);
  });
  const test = form.querySelector<HTMLButtonElement>('#voice-typing-test')!;
  test.addEventListener('click', () => send(test, form.getAttribute('data-test-url')!));

  // Test with my voice: five seconds through the recorder, the words shown as they come.
  const voice = form.querySelector<HTMLButtonElement>('#voice-typing-test-voice')!;
  const label = voice.querySelector<HTMLElement>('.voice-typing-test-voice-label')!;
  const level = voice.querySelector<HTMLElement>('.voice-typing-level')!;
  const idleLabel = label.textContent;
  let timer: ReturnType<typeof setInterval> | null = null;

  if (!voiceTypingPossible()) {
    voice.disabled = true;
    voice.title = form.getAttribute('data-voice-https')!;
  }

  const done = () => {
    recorder = null;
    if (timer) clearInterval(timer);
    timer = null;
    voice.setAttribute('aria-pressed', 'false');
    label.textContent = idleLabel;
    level.classList.add('tw-hidden');
  };

  voice.addEventListener('click', () => {
    if (recorder) {
      recorder.stop();
      return;
    }
    if (form.querySelector('.ui.button.loading')) return;
    const typed: Record<string, string | boolean> = {};
    const data = new FormData(form); // disabled fields, which app.ini sets, aren't in it
    for (const name of ['address', 'key', 'language', 'words', 'model']) {
      const value = data.get(name);
      if (typeof value === 'string') typed[name] = value;
    }
    typed.remove_key = data.has('remove_key');

    let left = testSeconds;
    const listening = form.getAttribute('data-voice-listening')!;
    let heard = '';
    const showListening = () => show('info', heard || listening.replace('%s', () => String(left)));
    recorder = startVoiceTyping({
      use: 'test',
      form: typed,
      texts: {
        blocked: form.getAttribute('data-voice-blocked')!,
        noMic: form.getAttribute('data-voice-no-mic')!,
        lost: form.getAttribute('data-voice-lost')!,
      },
      onUpdate: (settled, live, problem) => {
        heard = [settled, live].filter(Boolean).join(' ');
        if (problem) heard = problem;
        showListening();
      },
      onListening: () => {
        timer = setInterval(() => {
          left--;
          if (left <= 0) {
            recorder?.stop();
            if (timer) clearInterval(timer);
            timer = null;
            return;
          }
          showListening();
        }, 1000);
      },
      onLevel: (value) => {
        level.querySelector<HTMLElement>('span')!.style.transform = `scaleX(${Math.min(1, value * 4)})`;
      },
      onFinished: (r) => {
        done();
        if (!r.message && !r.text) { // stopped before the microphone answered
          result.className = 'voice-typing-result tw-hidden tw-mt-4';
          return;
        }
        show(r.works ? 'positive' : 'negative', r.message || r.text);
      },
      onError: (message, kept) => {
        done();
        show('negative', kept?.text ? `${message} ${kept.text}` : message);
      },
    });
    voice.setAttribute('aria-pressed', 'true');
    label.textContent = form.getAttribute('data-voice-stop')!;
    level.classList.remove('tw-hidden');
    showListening();
  });
}
