import {registerGlobalInitFunc} from '../modules/observer.ts';
import {newInplacePluginPdfViewer} from '../render/plugins/inplace-pdf-viewer.ts';
import {getComboMarkdownEditor} from './comp/ComboMarkdownEditor.ts';
import {GET} from '../modules/fetch.ts';
import {formatBytes} from '../utils.ts';
import {html, htmlRaw} from '../utils/html.ts';
import {createElementFromHTML} from '../utils/dom.ts';
import {svg} from '../svg.ts';
import {checkUpload} from './repo-docs-check.ts';
import {initDocsCopyBanner, initDocsStorage, refreshDocsStorage} from './repo-docs-storage.ts';
import {initDocsDeleteFolder} from './repo-docs-folder.ts';

function fmt(s: string, ...args: Array<string | number>): string {
  let i = 0;
  return s.replace(/%[sd]/g, () => String(args[i++] ?? ''));
}

type UploadAnswer = {status: number, json: Record<string, any> | null};

function sendFile(url: string, file: File, folder: string, base: number, onProgress: (loaded: number) => void): Promise<UploadAnswer> {
  return new Promise((resolve) => {
    const form = new FormData();
    form.append('folder', folder);
    form.append('file', file);
    if (base) form.append('replace_base', String(base));
    const xhr = new XMLHttpRequest(); // fetch can't report upload progress
    xhr.open('POST', url);
    xhr.upload.addEventListener('progress', (e) => onProgress(e.loaded));
    xhr.addEventListener('load', () => {
      try {
        resolve({status: xhr.status, json: JSON.parse(xhr.responseText)});
      } catch {
        resolve({status: xhr.status, json: null});
      }
    });
    xhr.addEventListener('error', () => resolve({status: 0, json: null}));
    xhr.send(form);
  });
}

class DocsUploader {
  el: HTMLElement;
  panel: HTMLElement | null = null;
  pending = 0;
  added = 0;
  refreshes = 0;

  constructor(el: HTMLElement) {
    this.el = el;
  }

  text(name: string): string {
    return this.el.getAttribute(`data-text-${name}`) ?? '';
  }

  openPanel(count: number): HTMLElement {
    if (!this.panel) {
      this.panel = createElementFromHTML(html`
        <div class="docs-upload-panel" role="status">
          <div class="docs-upload-head"><span class="docs-upload-title"></span><small class="docs-upload-to"></small>
            <button type="button" class="docs-upload-close" aria-label="${this.text('close')}">${htmlRaw(svg('octicon-x', 14))}</button></div>
          <div class="docs-upload-dest"><label for="docs-upload-folder">${this.text('folder')}</label><input id="docs-upload-folder" class="docs-upload-folder" value="${this.folderValue()}">
            <button type="button" class="ui mini button docs-upload-more">${this.text('more')}</button></div>
          <div class="docs-upload-items"></div>
        </div>
      `);
      this.panel.querySelector('.docs-upload-more')!.addEventListener('click', () => {
        this.el.querySelector<HTMLInputElement>('.docs-upload-input')?.click();
      });
      this.panel.querySelector('.docs-upload-close')!.addEventListener('click', () => {
        this.panel!.remove();
        this.panel = null;
      });
      document.body.append(this.panel);
    }
    const items = this.panel.querySelectorAll('.docs-upload-item').length + count;
    this.panel.querySelector('.docs-upload-title')!.textContent = fmt(this.text('uploading'), items);
    this.panel.querySelector('.docs-upload-to')!.textContent = fmt(this.text('upload-to'), this.folderValue());
    return this.panel;
  }

  folderValue(): string {
    const folder = this.panel?.querySelector<HTMLInputElement>('.docs-upload-folder')?.value ?? this.el.getAttribute('data-folder') ?? '';
    const trimmed = folder.replace(/^\/+|\/+$/g, '');
    return trimmed ? `${trimmed}/` : '';
  }

  async upload(files: File[]) {
    if (!files.length) return;
    const panel = this.openPanel(files.length);
    const opts = {
      maxFileSize: Number(this.el.getAttribute('data-max-file-size')),
      maxSize: Number(this.el.getAttribute('data-max-size')),
      used: Number(this.el.getAttribute('data-used')),
    };
    const rows = files.map((file) => {
      const row = createElementFromHTML<HTMLElement>(html`
        <div class="docs-upload-item"><span class="docs-upload-state"><span class="docs-spin"></span></span>
          <div class="docs-upload-body"><div class="docs-upload-name"></div><div class="docs-upload-msg"></div></div>
          <span class="docs-upload-acts"></span></div>
      `);
      row.querySelector('.docs-upload-name')!.textContent = file.name;
      panel.querySelector('.docs-upload-items')!.append(row);
      return row;
    });
    this.pending += files.length;
    const folder = this.folderValue(); // where this batch goes, whatever the panel shows later
    for (const [i, file] of files.entries()) {
      const check = checkUpload(file.size, opts);
      if (check.refused) {
        this.finish(rows[i], 'bad', this.text('too-large'));
        continue;
      }
      if (check.quotaWarning) this.message(rows[i], 'warn', fmt(this.text('quota'), formatBytes(opts.used), formatBytes(opts.maxSize)));
      await this.send(rows[i], file, folder, 0); // one at a time, so each shows its own progress
      opts.used += file.size;
    }
  }

  message(row: HTMLElement, kind: string, text: string, asHTML = false) {
    const msg = row.querySelector<HTMLElement>('.docs-upload-msg')!;
    msg.className = `docs-upload-msg ${kind}`;
    if (asHTML) msg.innerHTML = text;
    else msg.textContent = text;
  }

  async send(row: HTMLElement, file: File, folder: string, base: number) {
    const body = row.querySelector('.docs-upload-body')!;
    body.querySelector('.docs-upload-bar')?.remove();
    const bar = createElementFromHTML<HTMLElement>('<div class="docs-upload-bar"><i></i></div>');
    body.append(bar);
    const answer = await sendFile(this.el.getAttribute('data-upload-url')!, file, folder, base, (loaded) => {
      bar.querySelector<HTMLElement>('i')!.style.width = `${Math.round(loaded * 100 / file.size)}%`;
      this.message(row, '', `${formatBytes(loaded)} / ${formatBytes(file.size)}`);
    });
    bar.remove();
    if (answer.status === 200 && answer.json?.link) {
      this.added++;
      const open = createElementFromHTML<HTMLAnchorElement>('<a class="docs-upload-open"></a>');
      open.href = answer.json.link;
      open.textContent = this.text('open');
      row.querySelector('.docs-upload-acts')!.replaceChildren(open);
      this.finish(row, 'ok', this.text(base ? 'replaced' : 'added'));
    } else if (answer.status === 409 && answer.json?.exists) {
      row.querySelector('.docs-upload-state')!.innerHTML = svg('octicon-alert', 16);
      row.querySelector('.docs-upload-state')!.className = 'docs-upload-state wrn';
      this.message(row, 'warn', answer.json.exists.html, true);
      const replace = createElementFromHTML<HTMLButtonElement>(html`<button type="button" class="ui mini button">${this.text('replace')}</button>`);
      const skip = createElementFromHTML<HTMLButtonElement>(html`<button type="button" class="docs-upload-skip">${this.text('skip')}</button>`);
      replace.addEventListener('click', () => {
        row.querySelector('.docs-upload-acts')!.replaceChildren();
        row.querySelector('.docs-upload-state')!.innerHTML = '<span class="docs-spin"></span>';
        this.pending++;
        this.send(row, file, folder, answer.json!.exists.base);
      });
      skip.addEventListener('click', () => {
        row.querySelector('.docs-upload-acts')!.replaceChildren();
        this.pending++;
        this.finish(row, 'bad', this.text('skipped'));
      });
      row.querySelector('.docs-upload-acts')!.replaceChildren(replace, skip);
      this.settle();
    } else {
      this.finish(row, 'bad', fmt(this.text('failed'), answer.json?.errorMessage ?? String(answer.status || '')));
    }
  }

  finish(row: HTMLElement, kind: 'ok' | 'bad', text: string) {
    const state = row.querySelector<HTMLElement>('.docs-upload-state')!;
    state.className = `docs-upload-state ${kind}`;
    state.innerHTML = svg(kind === 'ok' ? 'octicon-check' : 'octicon-x', 16);
    this.message(row, kind === 'ok' ? '' : 'err', text);
    this.settle();
  }

  // settle shows what the uploads added once none is left running, without a reload
  async settle() {
    this.pending--;
    if (this.pending > 0 || !this.added) return;
    this.added = 0;
    const refresh = ++this.refreshes;
    const resp = await GET(window.location.href);
    if (!resp.ok) return;
    const text = await resp.text();
    if (refresh !== this.refreshes) return; // a later upload's refresh has newer counts
    const doc = new DOMParser().parseFromString(text, 'text/html');
    const fresh = doc.querySelector('#repo-docs');
    if (!fresh) return;
    for (const message of fresh.querySelectorAll('.flash-message')) message.remove(); // the next page load shows it
    for (const attr of ['data-used', 'data-folder']) this.el.setAttribute(attr, fresh.getAttribute(attr) ?? '');
    this.el.innerHTML = fresh.innerHTML;
    initDocsContent(this.el, this);
    refreshDocsStorage(doc); // the modal sits outside #repo-docs
  }
}

function initDocsContent(el: HTMLElement, uploader: DocsUploader | null) {
  const input = el.querySelector<HTMLInputElement>('.docs-upload-input');
  if (uploader && input) {
    for (const button of el.querySelectorAll('.docs-upload-button')) {
      button.addEventListener('click', () => input.click());
    }
    input.addEventListener('change', () => {
      uploader.upload(Array.from(input.files ?? []));
      input.value = '';
    });
  }
  const pdf = el.querySelector<HTMLElement>('.docs-pdf');
  if (pdf) {
    const page = /^#page=\d+$/.test(window.location.hash) ? window.location.hash : ''; // a search result's page link
    newInplacePluginPdfViewer().render(pdf, pdf.getAttribute('data-pdf-url')! + page);
  }
  const player = el.querySelector<HTMLMediaElement>('.docs-player');
  if (player) { // a codec the browser can't play only shows as a dead player, so say so
    const showError = () => player.nextElementSibling!.classList.remove('tw-hidden');
    if (player.error) showError();
    player.addEventListener('error', showError);
  }
  const pathInput = el.querySelector<HTMLInputElement>('#docs-edit-path');
  if (pathInput) {
    pathInput.addEventListener('input', () => {
      const editor = getComboMarkdownEditor(el.querySelector('.combo-markdown-editor'));
      if (editor) editor.previewContext = pathInput.value;
    });
  }
}

function initDocsDrop(el: HTMLElement, uploader: DocsUploader) {
  let depth = 0;
  const overlay = createElementFromHTML<HTMLElement>(html`<div class="docs-drop-overlay tw-hidden"><span>${el.getAttribute('data-text-drop')}</span></div>`);
  document.body.append(overlay);
  const hasFiles = (e: DragEvent) => e.dataTransfer?.types.includes('Files');
  document.addEventListener('dragenter', (e) => {
    if (!hasFiles(e)) return;
    depth++;
    overlay.classList.remove('tw-hidden');
  });
  document.addEventListener('dragleave', (e) => {
    if (!hasFiles(e)) return;
    depth = Math.max(0, depth - 1);
    if (!depth) overlay.classList.add('tw-hidden');
  });
  document.addEventListener('dragover', (e) => {
    if (hasFiles(e)) e.preventDefault();
  });
  document.addEventListener('drop', (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    depth = 0;
    overlay.classList.add('tw-hidden');
    uploader.upload(Array.from(e.dataTransfer!.files));
  });
}

// initDocsMenus closes an open menu on a click outside it, on choosing an item, and on Escape
function initDocsMenus() {
  const closeAll = (except?: Element | null) => {
    for (const menu of document.querySelectorAll<HTMLDetailsElement>('details.docs-kebab[open]')) {
      if (menu !== except) menu.open = false;
    }
  };
  document.addEventListener('click', (e) => {
    const target = e.target as Element;
    const toggle = target.closest('details.docs-kebab > summary');
    const inMenu = target.closest('.docs-menu') && !target.closest('.docs-menu .item');
    if (!inMenu) closeAll(toggle?.parentElement); // the phone sheet's shade is the details element itself
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    const open = document.querySelector<HTMLDetailsElement>('details.docs-kebab[open]');
    if (!open) return;
    closeAll();
    open.querySelector<HTMLElement>('summary')!.focus();
  });
}

export function initRepoDocs(): void {
  registerGlobalInitFunc('initRepoDocs', (el: HTMLElement) => {
    const uploader = el.hasAttribute('data-upload-url') ? new DocsUploader(el) : null;
    initDocsContent(el, uploader);
    if (uploader) initDocsDrop(el, uploader);
    initDocsMenus();
  });
  registerGlobalInitFunc('initDocsStorage', initDocsStorage);
  registerGlobalInitFunc('initDocsCopyBanner', initDocsCopyBanner);
  registerGlobalInitFunc('initDocsDeleteFolder', initDocsDeleteFolder);
}
