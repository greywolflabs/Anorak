import {confirmModal, createConfirmModal} from '../comp/ConfirmModal.ts';
import {leaveBody} from './project-leave.ts';
import {deleteTask} from './task-commands.ts';
import {showErrorToast} from '../../modules/toast.ts';
import {createElementFromHTML} from '../../utils/dom.ts';
import {html} from '../../utils/html.ts';

// the refusals of a delete that have a sentence of their own
export const deleteRefusals = new Set(['active', 'held', 'pull_open', 'branch_kept']);

// confirmDelete asks before a task is deleted, offering its branch too when it has one, unticked; null when cancelled
export async function confirmDelete({header, body, branch, branchLabel}: {header: string, body: string, branch?: string, branchLabel: string}): Promise<{branch: boolean} | null> {
  const modal = createConfirmModal({header, content: body, confirmButtonColor: 'red'});
  let box: HTMLInputElement | null = null;
  if (branch) {
    const field = createElementFromHTML(html`<div class="ui checkbox tw-mt-4"><input type="checkbox" id="agent-delete-branch"><label for="agent-delete-branch">${branchLabel.replace('%[1]s', () => branch)}</label></div>`);
    modal.querySelector('.content')!.append(field);
    box = field.querySelector('input');
  }
  if (!await confirmModal(modal)) return null;
  return {branch: Boolean(box?.checked)};
}

// deleteTaskAt asks, then deletes the task at url, its branch from el's data-branch, with the texts of the closest
// element carrying data-delete-header; a refusal shows as a toast. Whether the task is gone.
export async function deleteTaskAt(el: HTMLElement, url: string, busy?: (on: boolean) => void): Promise<boolean> {
  const texts = el.closest<HTMLElement>('[data-delete-header]')!;
  busy?.(true);
  const body = await leaveBody(el, texts, 'delete');
  busy?.(false);
  const confirmed = await confirmDelete({
    header: texts.getAttribute('data-delete-header')!, body,
    branch: el.getAttribute('data-branch') || undefined, branchLabel: texts.getAttribute('data-delete-branch')!,
  });
  if (!confirmed) return false;
  busy?.(true);
  const result = await deleteTask(url, {branch: confirmed.branch});
  busy?.(false);
  if (!result.ok && result.error !== 'not_found') { // one already gone is as good as deleted
    showErrorToast(texts.getAttribute(deleteRefusals.has(result.error!) ? `data-delete-${result.error!.replaceAll('_', '-')}` : 'data-delete-failed')!);
    return false;
  }
  return true;
}
