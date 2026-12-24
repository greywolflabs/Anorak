import {runCommand} from './agents/task-commands.ts';
import {leaveBody} from './agents/project-leave.ts';
import {deleteTaskAt} from './agents/task-delete.ts';
import {liveFragment} from './agents/live-fragment.ts';
import {initTaskActions, renameTexts} from './agents/task-rename.ts';
import {confirmModal} from './comp/ConfirmModal.ts';
import {showErrorToast} from '../modules/toast.ts';

// focusIn keeps keyboard focus near a row that left: el's first button, else its first link, else el itself
function focusIn(el: HTMLElement | null) {
  const target = el?.querySelector<HTMLElement>('button') ?? el?.querySelector<HTMLElement>('a') ?? el;
  if (target === el) el?.setAttribute('tabindex', '-1');
  target?.focus();
}

// The All tasks list (templates/repo/agents/list_tasks.tmpl) follows the tasks live; its rows rename in place, and
// complete, archive, reopen and delete without a reload, all but Reopen also from a row's menu.
export function initRepoAgentTasks() {
  const wrap = document.querySelector<HTMLElement>('#repo-agent-tasks-wrap');
  if (!wrap) return;
  const url = new URL(window.location.href);
  url.searchParams.set('fragment', '1');
  const refresh = liveFragment(wrap, url.href, ['agent-tasks']); // also brings older tasks up as rows leave

  const removeRow = async (el: HTMLElement) => {
    if (!el.isConnected) { // a second action on a row a refresh already replaced, which may show it still
      await refresh(true);
      return;
    }
    const list = el.closest<HTMLElement>('#repo-agent-tasks')!;
    const item = el.closest('.item')!;
    const focused = item.contains(document.activeElement);
    const neighbour = (item.nextElementSibling ?? item.previousElementSibling) as HTMLElement | null;
    item.remove();
    if (list.querySelector('.item')) {
      if (focused) focusIn(neighbour);
      refresh(true); // an answer already on its way, read before this, is dropped for a newer one
      return;
    }
    const empty = wrap.querySelector<HTMLElement>('#repo-agent-tasks-empty');
    if (empty) {
      list.remove();
      empty.classList.remove('tw-hidden');
    } else {
      await refresh(true);
    }
    if (focused) focusIn(wrap);
  };
  initTaskActions(wrap, '#repo-agent-tasks .item-title a', (row) => row, renameTexts(wrap), {deleted: removeRow, pinned: () => refresh(true)});

  const move = async (list: HTMLElement, button: HTMLButtonElement) => {
    button.classList.add('is-loading');
    if (button.classList.contains('agent-task-complete') && !await confirmModal({
      header: list.getAttribute('data-complete-header')!, content: await leaveBody(button, list, 'complete'),
    })) {
      button.classList.remove('is-loading');
      return;
    }
    const result = await runCommand(button.getAttribute('data-url')!, {});
    button.classList.remove('is-loading');
    if (!result.ok) {
      showErrorToast(list.getAttribute('data-command-failed')!);
      return;
    }
    await removeRow(button);
  };

  wrap.addEventListener('click', async (e) => {
    const target = e.target as Element;
    const list = target.closest<HTMLElement>('#repo-agent-tasks');
    if (!list) return;
    const moving = target.closest<HTMLButtonElement>('.agent-task-complete, .agent-task-archive, .agent-task-reopen');
    if (moving) {
      if (!moving.classList.contains('is-loading')) await move(list, moving);
      return;
    }
    const button = target.closest<HTMLButtonElement>('.agent-task-delete');
    if (!button || button.classList.contains('is-loading')) return;
    if (!await deleteTaskAt(button, button.getAttribute('data-url')!, (on) => button.classList.toggle('is-loading', on))) return;
    await removeRow(button);
  });
}
