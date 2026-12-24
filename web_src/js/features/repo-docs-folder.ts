import {GET} from '../modules/fetch.ts';
import {addDelegatedEventListener} from '../utils/dom.ts';

// The Delete dialog of a folder reads it before it says how many files go, as on a share Anorak may not have read them
// all yet. The delete sends back what was read, so it takes no
// file or folder the dialog didn't count.
export function initDocsDeleteFolder(modal: HTMLElement) {
  const submit = modal.querySelector<HTMLButtonElement>('button[type="submit"]')!;
  const print = modal.querySelector<HTMLInputElement>('input[name="print"]')!;
  const folders = modal.querySelector<HTMLInputElement>('input[name="folders"]')!;
  const error = modal.querySelector<HTMLElement>('.docs-delete-folder-error')!;
  const more = modal.querySelector<HTMLElement>('.docs-delete-folder-more')!;
  let seq = 0;
  addDelegatedEventListener(document, 'click', '.show-modal[data-modal="#docs-delete-folder-modal"]', async (opener: HTMLElement) => {
    const n = ++seq;
    print.value = '';
    folders.value = '';
    submit.disabled = true;
    error.classList.add('tw-hidden');
    more.classList.add('tw-hidden');
    let json: Record<string, any> | null = null;
    let text: string;
    try {
      const resp = await GET(`${modal.getAttribute('data-read-url')}?folder=${encodeURIComponent(opener.getAttribute('data-modal-folder')!)}`);
      try {
        json = await resp.json();
      } catch {
        // not JSON: the status says why
      }
      text = resp.ok && json ? '' : json?.errorMessage ?? `${resp.status} ${resp.statusText}`;
    } catch (err) {
      text = String(err);
    }
    if (n !== seq) return; // opened again for another folder meanwhile
    if (!text) {
      modal.querySelector('.docs-delete-folder-count')!.textContent = String(json!.files);
      modal.querySelector('.docs-delete-folder-button')!.textContent = String(json!.button);
      print.value = String(json!.print);
      folders.value = JSON.stringify(json!.folders);
      if (json!.more) {
        more.textContent = String(json!.more);
        more.classList.remove('tw-hidden');
      }
      submit.disabled = false;
      return;
    }
    error.textContent = text;
    error.classList.remove('tw-hidden');
  });
}
