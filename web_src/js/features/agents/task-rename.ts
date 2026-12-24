import {leaveBody} from './project-leave.ts';
import {runCommand} from './task-commands.ts';
import {deleteTaskAt} from './task-delete.ts';
import {initTaskMenu, type TaskMenuItem} from './task-menu.ts';
import type {TaskPinned} from './task-actions.ts';
import {confirmModal} from '../comp/ConfirmModal.ts';
import {showErrorToast} from '../../modules/toast.ts';

export type RenameTexts = {rename: string, label: string, failed: string};

// renameTexts reads the texts from el's data-rename, data-rename-label and data-rename-failed
export function renameTexts(el: HTMLElement): RenameTexts {
  return {rename: el.getAttribute('data-rename')!, label: el.getAttribute('data-rename-label')!, failed: el.getAttribute('data-rename-failed')!};
}

type RenameOpts = {titleEl: HTMLElement, url: string, current: string, texts: RenameTexts, onSaved?: (title: string) => void};

// startRename edits a task row's title in place. The row is a link, so an input beside it stands in for it meanwhile,
// holding back live refreshes. Enter saves, leaving the input saves a changed title, Esc cancels.
export function startRename(row: HTMLElement, {titleEl, url, current, texts, onSaved}: RenameOpts) {
  const editor = document.createElement('div');
  editor.className = 'agent-rename tw-flex-1';
  editor.setAttribute('data-live-hold', '');
  const input = document.createElement('input');
  input.type = 'text';
  input.className = 'tw-w-full';
  input.maxLength = 80;
  input.value = current;
  input.setAttribute('aria-label', texts.label);
  editor.append(input);
  row.classList.add('tw-hidden');
  row.after(editor);
  input.focus({preventScroll: true});
  input.select();

  let done = false; // the blur that follows Enter or Esc
  const release = () => row.dispatchEvent(new CustomEvent('live-release', {bubbles: true}));
  const show = (title: string) => {
    titleEl.textContent = title;
    if (row.hasAttribute('data-title')) row.setAttribute('data-title', title);
  };
  const finish = async (save: boolean, byKey: boolean) => {
    if (done) return;
    done = true;
    const title = input.value.trim();
    editor.remove();
    row.classList.remove('tw-hidden');
    if (byKey) row.focus({preventScroll: true});
    if (!save || !title || (title === current && !byKey)) { // Enter on the same text keeps an automatic title for good
      release();
      return;
    }
    show(title);
    row.setAttribute('data-live-hold', ''); // a refresh before the answer would bring the old title back
    const result = await runCommand(url, {title});
    row.removeAttribute('data-live-hold');
    if (result.ok) {
      show(result.title || title); // as stored, a secret redacted
      onSaved?.(result.title || title);
    } else {
      showErrorToast(texts.failed); // the refresh below brings the title the task has
    }
    release();
  };
  input.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.isComposing) {
      finish(true, true);
    } else if (e.key === 'Escape') {
      finish(false, true);
    } else {
      return;
    }
    e.preventDefault();
    e.stopPropagation(); // the sidebar drawer closes on Esc
  });
  input.addEventListener('blur', () => finish(true, false));
}

type TaskActionHandlers = {deleted: (row: HTMLElement) => unknown, closed?: (row: HTMLElement) => unknown, pinned: (task: TaskPinned) => unknown}; // callers may hand async ones, nothing awaits them

// initTaskActions gives the rows of container a menu: Pin or Unpin for those that carry data-pin-url or data-unpin-url,
// calling pinned with the task's page and its pin once it's saved, Rename for those that carry data-rename-url, also with F2,
// Stop for those that carry data-stop-url, Ask agent to fix for those that carry data-fix-url, Complete and Archive for
// those that carry data-close-url and data-archive-url, calling closed (else deleted) once the task has left the open
// list, and Delete for those that carry data-delete-url, calling deleted once the task is gone.
export function initTaskActions(container: HTMLElement, rowSelector: string, titleOf: (row: HTMLElement) => HTMLElement, texts: RenameTexts, {deleted: onDeleted, closed: onClosed = onDeleted, pinned: onPinned}: TaskActionHandlers) {
  const rename = (row: HTMLElement) => {
    const titleEl = titleOf(row);
    startRename(row, {titleEl, url: row.getAttribute('data-rename-url')!, current: titleEl.textContent.trim(), texts});
  };
  const asking = new WeakSet<HTMLElement>(); // rows whose question is up or on its way, so a second pick asks nothing
  const once = async (row: HTMLElement, run: () => Promise<void>) => {
    if (asking.has(row)) return;
    asking.add(row);
    try {
      await run();
    } finally {
      asking.delete(row);
    }
  };
  const remove = async (row: HTMLElement) => {
    if (await deleteTaskAt(row, row.getAttribute('data-delete-url')!)) onDeleted(row);
  };
  const close = async (row: HTMLElement, attr: 'data-close-url' | 'data-archive-url') => {
    const holder = row.closest<HTMLElement>('[data-complete-header]')!;
    if (attr === 'data-close-url' && !await confirmModal({header: holder.getAttribute('data-complete-header')!, content: await leaveBody(row, holder, 'complete')})) return;
    const result = await runCommand(row.getAttribute(attr)!, {});
    if (!result.ok) {
      showErrorToast(holder.getAttribute('data-command-failed')!);
      return;
    }
    onClosed(row);
  };
  const pin = async (row: HTMLElement, attr: 'data-pin-url' | 'data-unpin-url') => {
    const url = row.getAttribute(attr)!; // the row may be another task's by the answer
    const result = await runCommand(url, {});
    if (!result.ok) {
      showErrorToast(row.closest('[data-command-failed]')!.getAttribute('data-command-failed')!);
      return;
    }
    onPinned({url: url.slice(0, url.lastIndexOf('/')), pinned: attr === 'data-pin-url'}); // the row moves to or from Pinned, or shows its pin, with the list's refresh
  };
  const command = async (row: HTMLElement, url: string, body: Record<string, any>) => { // its refresh comes with the task's event
    const result = await runCommand(url, body);
    if (!result.ok) showErrorToast(row.closest('[data-command-failed]')!.getAttribute(result.error === 'stale' ? 'data-reply-failed' : 'data-command-failed')!);
  };
  initTaskMenu(container, rowSelector, (row) => {
    const items: TaskMenuItem[] = [];
    const label = (attr: string) => row.closest(`[${CSS.escape(attr)}]`)!.getAttribute(attr)!;
    if (row.hasAttribute('data-pin-url')) items.push({label: label('data-pin'), icon: 'octicon-pin', run: () => { pin(row, 'data-pin-url') }});
    if (row.hasAttribute('data-unpin-url')) items.push({label: label('data-unpin'), icon: 'octicon-pin-slash', run: () => { pin(row, 'data-unpin-url') }});
    if (row.hasAttribute('data-rename-url')) items.push({label: texts.rename, icon: 'octicon-pencil', run: () => rename(row)});
    if (row.hasAttribute('data-stop-url')) items.push({label: label('data-stop'), icon: 'octicon-square-fill', run: () => { once(row, () => command(row, row.getAttribute('data-stop-url')!, {})) }});
    if (row.hasAttribute('data-fix-url')) {
      items.push({label: label('data-fix'), icon: 'octicon-tools', run: () => {
        once(row, () => command(row, row.getAttribute('data-fix-url')!, {text: row.getAttribute('data-fix-text'), mode: 'build', when: 'queue', after_seq: Number(row.getAttribute('data-head'))}));
      }});
    }
    if (row.hasAttribute('data-close-url')) items.push({label: label('data-complete'), icon: 'octicon-check', run: () => { once(row, () => close(row, 'data-close-url')) }});
    if (row.hasAttribute('data-archive-url')) items.push({label: label('data-archive'), icon: 'octicon-archive', run: () => { close(row, 'data-archive-url') }});
    if (row.hasAttribute('data-delete-url')) items.push({label: label('data-delete'), icon: 'octicon-trash', run: () => { once(row, () => remove(row)) }});
    return items;
  });
  container.addEventListener('keydown', (e) => {
    if (e.key !== 'F2' || e.isComposing || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
    const row = e.target as HTMLElement;
    if (!row.matches(`${rowSelector}[data-rename-url]`)) return;
    e.preventDefault();
    rename(row);
  });
}
