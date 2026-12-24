import {GET, POST} from '../modules/fetch.ts';
import {html, htmlRaw} from '../utils/html.ts';

// The Drive's Storage form: picking where the files live,
// testing the settings as they are typed, and connecting only what a test just passed. The server checks the pass again.

const testDelay = 800;
export const passLife = 10 * 60 * 1000 - 5 * 1000; // the server keeps a pass 10 minutes; give up a little earlier

type Answer = {ok: boolean, json: Record<string, any> | null};

async function send(url: string, data: FormData): Promise<Answer> {
  try {
    const resp = await POST(url, {data});
    return {ok: resp.ok, json: await resp.json()};
  } catch {
    return {ok: false, json: null};
  }
}

// settingsKey names a kind's values exactly, so a pass matches only what was tested.
export function settingsKey(kind: string, values: Record<string, string>): string {
  return JSON.stringify([kind, ...Object.keys(values).sort().map((k) => [k, values[k]])]);
}

export class DocsStorageForm {
  el: HTMLElement;
  seq = 0;
  timer = 0;
  passed = '';
  passedAt = 0;
  testing = 0; // tests under way
  now = () => Date.now();

  constructor(el: HTMLElement) {
    this.el = el;
  }

  kind(): string {
    return this.el.querySelector<HTMLInputElement>('input[name="docs-storage-kind"]:checked')?.value ?? 'server';
  }

  fields(kind = this.kind()): HTMLElement | null {
    return this.el.querySelector<HTMLElement>(`.docs-storage-fields[data-kind="${CSS.escape(kind)}"]`);
  }

  values(kind = this.kind()): Record<string, string> {
    const values: Record<string, string> = {};
    for (const input of this.fields(kind)?.querySelectorAll<HTMLInputElement>('input[name]') ?? []) {
      values[input.name] = input.value;
    }
    return values;
  }

  ready(kind = this.kind()): boolean {
    const required = this.fields(kind)?.querySelectorAll<HTMLInputElement>('input[data-required]') ?? [];
    return required.length > 0 && Array.from(required).every((input) => input.value.trim() !== '');
  }

  connectButton(): HTMLButtonElement | null {
    return this.el.querySelector<HTMLButtonElement>('.docs-storage-connect');
  }

  // canConnect: a test of exactly these values passed, and its pass hasn't run out.
  canConnect(): boolean {
    const kind = this.kind();
    return kind !== 'server' && this.passed !== '' && this.passed === settingsKey(kind, this.values()) &&
      this.now() - this.passedAt < passLife;
  }

  refreshButtons() {
    const kind = this.kind();
    const connected = this.el.getAttribute('data-kind') !== 'server';
    const connect = this.connectButton();
    const hasFiles = this.el.querySelector<HTMLElement>('.docs-storage-has-files');
    if (hasFiles) hasFiles.hidden = kind === 'server' || !hasFiles.childElementCount;
    if (connect) {
      connect.hidden = kind === 'server' || (connected && kind !== this.el.getAttribute('data-kind'));
      connect.disabled = !this.canConnect();
    }
    const retest = this.el.querySelector<HTMLElement>('.docs-storage-retest');
    if (retest) retest.hidden = kind === 'server' || !this.fields(kind)?.querySelector('input[name="password"], input[name="address"]:not([readonly])');
    const disconnect = this.el.querySelector<HTMLElement>('.docs-storage-disconnect');
    if (disconnect) disconnect.hidden = kind !== 'server';
  }

  // changed voids any test under way or passed, then tests the new values once typing stops.
  changed() {
    this.seq++;
    this.passed = '';
    window.clearTimeout(this.timer);
    for (const line of this.el.querySelectorAll<HTMLElement>('.docs-storage-tested, .docs-storage-clashes')) line.hidden = true; // about old values
    this.refreshButtons();
    if (this.ready()) this.timer = window.setTimeout(() => this.test(), testDelay);
  }

  showLine(kind: string, ok: boolean, text: string, detail = '') {
    const line = this.fields(kind)?.querySelector<HTMLElement>('.docs-storage-tested');
    if (!line) return;
    line.hidden = false;
    line.classList.toggle('docs-storage-failed', !ok);
    line.innerHTML = html`<span class="${ok ? 'docs-share-ok' : 'docs-share-bad'}">${ok ? '✓' : '✗'}</span> ${htmlRaw(text)}${detail ? htmlRaw`<small>${detail}</small>` : ''}`;
  }

  form(kind: string): FormData {
    const data = new FormData();
    data.append('kind', kind);
    for (const [k, v] of Object.entries(this.values(kind))) data.append(k, v);
    return data;
  }

  async test() {
    window.clearTimeout(this.timer);
    const kind = this.kind();
    if (kind === 'server' || !this.ready(kind)) return;
    const seq = ++this.seq;
    const key = settingsKey(kind, this.values(kind));
    this.passed = '';
    this.refreshButtons();
    this.testing++;
    const answer = await send(this.el.getAttribute('data-test-url')!, this.form(kind));
    this.testing--;
    if (seq !== this.seq) return; // the values changed meanwhile: this answer is about old ones
    const json = answer.json ?? {};
    const clashes = this.el.querySelector<HTMLElement>('.docs-storage-clashes');
    if (clashes) clashes.hidden = true;
    if (!answer.ok) {
      this.showLine(kind, false, html`${json.errorMessage ?? ''}`);
    } else {
      this.showLine(kind, Boolean(json.ok), String(json.text ?? ''), String(json.detail ?? ''));
      if (clashes && json.ok && json.clashes) {
        clashes.innerHTML = String(json.clashes); // the server's own HTML, names escaped there
        clashes.hidden = false;
      }
      if (json.ok) {
        this.passed = key;
        this.passedAt = this.now();
        window.setTimeout(() => this.refreshButtons(), passLife + 1000);
      }
    }
    this.refreshButtons();
  }

  async post(url: string, data: FormData, kind = this.kind()) {
    const answer = await send(url, data);
    if (answer.json?.redirect) {
      window.location.assign(answer.json.redirect);
      return;
    }
    this.passed = '';
    this.showLine(kind, false, html`${answer.json?.errorMessage ?? ''}`);
    this.refreshButtons();
  }

  // refreshFrom takes the words that count the Drive's files from a fresh render of its page, as after an upload
  refreshFrom(fresh: ParentNode) {
    const after = this.el.querySelector<HTMLInputElement>('input[name="after_copy"]:checked')?.value;
    for (const part of this.el.querySelectorAll<HTMLElement>('[data-storage-fresh]')) {
      const name = part.getAttribute('data-storage-fresh')!;
      const from = fresh.querySelector(`#docs-storage-modal [data-storage-fresh="${CSS.escape(name)}"]`);
      if (from) part.innerHTML = from.innerHTML;
    }
    const chosen = after && this.el.querySelector<HTMLInputElement>(`input[name="after_copy"][value="${CSS.escape(after)}"]`);
    if (chosen) chosen.checked = true;
    this.bindAfterCopy();
    if (this.testing > 0 || this.passed !== '' || this.el.querySelector('.docs-storage-tested:not([hidden])')) {
      this.changed(); // a test's clash line is about the files before
    } else {
      this.refreshButtons();
    }
  }

  bindAfterCopy() {
    const radios = this.el.querySelectorAll<HTMLInputElement>('input[name="after_copy"]');
    for (const radio of radios) {
      radio.closest('.docs-storage-choice')!.classList.toggle('on', radio.checked);
      radio.addEventListener('change', () => {
        for (const other of radios) other.closest('.docs-storage-choice')!.classList.toggle('on', other.checked);
      });
    }
  }

  init() {
    for (const radio of this.el.querySelectorAll<HTMLInputElement>('input[name="docs-storage-kind"]')) {
      radio.addEventListener('change', () => {
        for (const choice of this.el.querySelectorAll('.docs-storage-choice')) {
          choice.classList.toggle('on', choice.querySelector<HTMLInputElement>('input')!.checked);
        }
        for (const fields of this.el.querySelectorAll<HTMLElement>('.docs-storage-fields')) {
          fields.hidden = fields.getAttribute('data-kind') !== radio.value;
        }
        this.changed();
      });
    }
    for (const input of this.el.querySelectorAll<HTMLInputElement>('.docs-storage-fields input')) {
      input.addEventListener('input', () => this.changed());
    }
    this.el.querySelector('.docs-storage-retest')?.addEventListener('click', () => this.test());
    this.bindAfterCopy();
    this.connectButton()?.addEventListener('click', () => {
      if (!this.canConnect()) return;
      const data = this.form(this.kind());
      const after = this.el.querySelector<HTMLInputElement>('input[name="after_copy"]:checked');
      if (after) data.append('after_copy', after.value);
      this.post(this.el.getAttribute('data-connect-url')!, data);
    });
    this.el.querySelector('.docs-storage-disconnect')?.addEventListener('click', () => {
      this.post(this.el.getAttribute('data-disconnect-url')!, new FormData(), 'server');
    });
    this.el.querySelector('.docs-storage-check')?.addEventListener('click', () => {
      const data = new FormData();
      data.append('folder', this.el.getAttribute('data-folder') ?? '');
      this.post(this.el.getAttribute('data-check-url')!, data, this.el.getAttribute('data-kind')!);
    });
    for (const opener of document.querySelectorAll<HTMLElement>('[data-storage-focus="login"]')) {
      opener.addEventListener('click', () => {
        window.setTimeout(() => this.el.querySelector<HTMLInputElement>('input[name="user_name"]')?.focus(), 300);
      });
    }
    this.refreshButtons();
  }
}

const forms = new WeakMap<HTMLElement, DocsStorageForm>();

export function initDocsStorage(el: HTMLElement) {
  const form = new DocsStorageForm(el);
  forms.set(el, form);
  form.init();
}

// refreshDocsStorage brings the Storage form's file counts in line with a fresh render of the Drive page
export function refreshDocsStorage(fresh: ParentNode) {
  const el = document.querySelector<HTMLElement>('#docs-storage-modal');
  if (el) forms.get(el)?.refreshFrom(fresh);
}

const progressEvery = 5000;

// initDocsCopyBanner keeps the Drive tab's copy banner (mockup screen 3) up to date, and reloads the page once the
// copy is done or stopped.
export function initDocsCopyBanner(el: HTMLElement) {
  const url = el.getAttribute('data-progress-url')!;
  const tick = async () => {
    if (!el.isConnected) return;
    if (!document.hidden) {
      try {
        const resp = await GET(url);
        const json = resp.ok ? await resp.json() : null;
        if (json && !json.copying) {
          window.location.reload();
          return;
        }
        if (json) {
          el.querySelector('.docs-copy-count')!.textContent = String(json.text);
          el.querySelector<HTMLElement>('.docs-copy-prog > i')!.style.width = `${Number(json.percent)}%`;
        }
      } catch {
        // the next tick asks again
      }
    }
    window.setTimeout(tick, progressEvery);
  };
  window.setTimeout(tick, progressEvery);
}
