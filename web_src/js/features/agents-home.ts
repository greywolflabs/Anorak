import {runCommand} from './agents/task-commands.ts';
import {liveFragment} from './agents/live-fragment.ts';
import {initHomeComposer} from './agents-home-composer.ts';
import {repoMarkEvent} from './agents/repo-setup.ts';
import {initTaskActions, renameTexts} from './agents/task-rename.ts';
import {confirmModal} from './comp/ConfirmModal.ts';
import {showErrorToast} from '../modules/toast.ts';
import {POST} from '../modules/fetch.ts';

export type InboxKey = 'next' | 'prev' | 'open' | 'done' | 'compose' | null;

// inboxKey is what a key press does on the inbox, outside text fields and the workspace sidebar and without modifiers
export function inboxKey(e: Pick<KeyboardEvent, 'key' | 'target' | 'ctrlKey' | 'altKey' | 'metaKey' | 'isComposing' | 'defaultPrevented'>): InboxKey {
  if (e.ctrlKey || e.altKey || e.metaKey || e.isComposing || e.defaultPrevented) return null;
  const el = e.target as Element | null;
  if (el?.closest?.('input, textarea, select, [contenteditable=""], [contenteditable="true"], #agents-home-composer, #agent-sidebar')) return null;
  return ({j: 'next', k: 'prev', Enter: 'open', e: 'done', '/': 'compose'} as Record<string, InboxKey>)[e.key] ?? null;
}

// The agents home (templates/user/agents_home.tmpl) asks for its content again when one of its tasks changes or its
// agent hosts' sign-ins change or a running task's latest tool does, keeping the selected row and Quiet's fold across the refresh.
export function initAgentsHome() {
  const el = document.querySelector<HTMLElement>('#agents-home-content');
  if (!el) return;
  let selected = '';
  let quietOpen = false;
  let titleFocused = false; // whether the selected title holds focus, so a refresh gives it back and never takes it
  const rows = () => Array.from(el.querySelectorAll<HTMLElement>('.agents-inbox-row')).filter((r) => r.offsetParent !== null);
  const select = (row: HTMLElement | undefined) => {
    for (const r of el.querySelectorAll('.agents-inbox-row.selected')) r.classList.remove('selected');
    selected = row?.id ?? '';
    row?.classList.add('selected');
    row?.scrollIntoView({block: 'nearest'});
    row?.querySelector<HTMLElement>('.agents-inbox-title')?.focus({preventScroll: true}); // so F2 renames it
    titleFocused = Boolean(row);
  };
  document.addEventListener('focusin', (e) => {
    titleFocused = Boolean((e.target as Element).closest?.(`#${CSS.escape(selected || '-')} .agents-inbox-title`));
  });
  document.addEventListener('pointerdown', (e) => {
    if (!(e.target as Element).closest?.('.agents-inbox-title')) titleFocused = false;
  });
  const composer = initHomeComposer(el.querySelector<HTMLElement>('#agents-home-composer')!);
  const restore = () => {
    composer?.reconcile();
    const quiet = el.querySelector<HTMLDetailsElement>('#agents-inbox-quiet');
    if (quiet) quiet.open = quietOpen;
    const row = selected ? document.querySelector<HTMLElement>(`#${CSS.escape(selected)}`) : null;
    row?.classList.add('selected');
    if (row && titleFocused && document.activeElement === document.body) row.querySelector<HTMLElement>('.agents-inbox-title')?.focus({preventScroll: true}); // a morph that replaced the focused title drops focus
  };
  const refresh = liveFragment(el, el.getAttribute('data-url')!, ['agent-tasks', 'agent-connections', 'agent-activity'], restore);
  window.addEventListener(repoMarkEvent, () => refresh(true)); // a colour or icon picked in the sidebar's popup, live updates or not
  initTaskActions(el, '.agents-inbox-title', (title) => title, renameTexts(el), {
    deleted: (title) => {
      title.closest('.agents-inbox-row')?.remove();
      refresh(true);
    },
    pinned: () => refresh(true),
  });
  el.addEventListener('toggle', (e) => {
    if ((e.target as Element).id === 'agents-inbox-quiet') quietOpen = (e.target as HTMLDetailsElement).open;
  }, {capture: true}); // toggle doesn't bubble

  const busy = new Set<string>(); // a morph resets a button, so the action on its way is kept here
  const act = async (row: HTMLElement, action: string, path: string, body: Record<string, any>) => {
    const key = `${row.id}:${action}`;
    if (busy.has(key)) return;
    busy.add(key);
    try {
      const result = await runCommand(`${row.getAttribute('data-url')}/${path}`, body);
      if (!result.ok) showErrorToast(el.getAttribute(result.error === 'stale' ? 'data-reply-failed' : 'data-command-failed')!);
    } finally {
      busy.delete(key);
      refresh();
    }
  };
  // "not now" on a shared pipeline update: it goes until a newer version is offered
  const dismiss = async (row: HTMLElement) => {
    const resp = await POST(row.getAttribute('data-dismiss-url')!);
    if (!resp.ok) showErrorToast(el.getAttribute('data-command-failed')!);
    else row.remove();
    refresh();
  };
  const complete = async (row: HTMLElement, button: HTMLElement) => {
    if (!await confirmModal({header: el.getAttribute('data-complete-header')!, content: el.getAttribute('data-complete-body')!})) return;
    await act(row, 'close', button.getAttribute('data-url')!.split('/').pop()!, {});
  };

  el.addEventListener('click', async (e) => {
    const target = e.target as Element;
    const row = target.closest<HTMLElement>('.agents-inbox-row');
    if (!row) return;
    const button = target.closest<HTMLButtonElement>('button');
    if (button?.classList.contains('agents-inbox-fix')) await act(row, 'message', 'messages', {text: button.getAttribute('data-text'), mode: 'build', after_seq: Number(row.getAttribute('data-head'))});
    else if (button?.classList.contains('agents-inbox-stop')) await act(row, 'stop', 'stop', {});
    else if (button?.classList.contains('agent-task-complete')) await complete(row, button);
    else if (button?.classList.contains('agent-task-archive')) await act(row, 'archive', 'archive', {});
    else if (button?.classList.contains('agent-update-dismiss')) await dismiss(row);
    else if (!button && !target.closest('a') && !window.getSelection()?.toString()) window.location.assign(row.getAttribute('data-url')!); // the whole row opens the chat
  });

  document.addEventListener('keydown', async (e) => {
    if ((e.target as Element | null)?.closest?.('#agents-home-composer')) return; // its chips take keys of their own
    const list = rows();
    const at = list.findIndex((r) => r.id === selected);
    const row = list[at];
    const key = inboxKey(e);
    const textarea = el.querySelector<HTMLTextAreaElement>('#agents-home-text');
    if (key === 'compose' && textarea?.offsetParent && !document.querySelector('.ui.modal.visible')) {
      e.preventDefault();
      textarea.focus();
      return;
    }
    if (list.length && (key === 'next' || key === 'prev')) {
      e.preventDefault();
      select(list[Math.min(list.length - 1, Math.max(0, at + (key === 'next' ? 1 : -1)))]);
      return;
    }
    if (!row) return;
    if (key === 'open' && !(e.target as Element).closest('a, button')) {
      e.preventDefault();
      window.location.assign(row.getAttribute('data-url')!);
      return;
    }
    if (key === 'done' && row.hasAttribute('data-dismiss-url')) {
      await dismiss(row);
    } else if (key === 'done') {
      const button = row.querySelector<HTMLButtonElement>('.agent-task-complete');
      if (button) await complete(row, button);
    }
  });
}
