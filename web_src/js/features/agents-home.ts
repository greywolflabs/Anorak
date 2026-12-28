import {liveFragment} from './agents/live-fragment.ts';
import {initHomeComposer, type StartRepo} from './agents-home-composer.ts';
import {repoMarkEvent} from './agents/repo-setup.ts';
import {projectMadeEvent} from './agents/new-project.ts';
import {localUserSettings} from '../modules/user-settings.ts';
import {focusEvent, setFocus} from './agents/focus.ts';
import {promptSurface} from './agents/prompt-surface.ts';

export const overviewKey = 'agents-home-overview'; // also read before the first paint in agents_home.tmpl
const wideScreen = window.matchMedia('(min-width: 768px)'); // narrower, Overview is a full screen nobody wants on arrival

const focusPrompt = () => {
  const field = document.querySelector<HTMLTextAreaElement>('#agents-home-text');
  if (field) promptSurface(field).focus();
};

// composeKey is whether a key press asks for the prompt box: / outside text fields and the workspace sidebar
export function composeKey(e: Pick<KeyboardEvent, 'key' | 'target' | 'ctrlKey' | 'altKey' | 'metaKey' | 'isComposing' | 'defaultPrevented'>): boolean {
  if (e.key !== '/' || e.ctrlKey || e.altKey || e.metaKey || e.isComposing || e.defaultPrevented) return false;
  const el = e.target as Element | null;
  return !el?.closest?.('input, textarea, select, [contenteditable=""], [contenteditable="true"], #agents-home-composer, #agent-sidebar');
}

// askText is the question above the prompt box, naming the picked repo or project
export function askText(ask: HTMLElement, repo: StartRepo | undefined): string {
  return repo ? ask.getAttribute('data-ask')!.replace('%s', () => repo.short) : ask.getAttribute('data-ask-any')!;
}

// The agents home (templates/user/agents_home.tmpl) asks for its content again when a task changes, its agent hosts'
// sign-ins change or a running task's latest tool does, keeping Overview open or closed across the refresh.
export function initAgentsHome() {
  const el = document.querySelector<HTMLElement>('#agents-home-content');
  if (!el) return;
  const ask = el.querySelector<HTMLElement>('#agents-home-ask')!;
  const composer = initHomeComposer(el.querySelector<HTMLElement>('#agents-home-composer')!, (repo) => {
    ask.textContent = askText(ask, repo);
  });

  const isOpen = () => el.classList.contains('overview-open');
  const showOpen = () => {
    for (const button of el.querySelectorAll('[data-overview-toggle][aria-expanded]')) button.setAttribute('aria-expanded', String(isOpen()));
  };
  const setOpen = (open: boolean, byKey: boolean) => {
    const focus = byKey || (!open && el.querySelector('#agents-home-overview')!.contains(document.activeElement)); // its hidden close button would drop the focus
    el.classList.toggle('overview-open', open);
    showOpen();
    if (wideScreen.matches) localUserSettings.setBoolean(overviewKey, open);
    if (!focus) return;
    const to = open ? Array.from(el.querySelectorAll<HTMLElement>('.agents-home-side-head button')).find((b) => b.offsetParent !== null) : el.querySelector<HTMLElement>('.agents-home-tab')!;
    to?.focus({preventScroll: true}); // the panel's own close button: "‹ Home" on a phone
  };
  const remembered = () => { // a phone's full screen doesn't follow onto a wide one, nor the other way
    el.classList.toggle('overview-open', wideScreen.matches && localUserSettings.getBoolean(overviewKey));
    showOpen();
  };
  remembered();
  wideScreen.addEventListener('change', remembered);
  el.addEventListener('click', async (e) => {
    const end = (e.target as Element).closest<HTMLElement>('[data-focus-remove]'); // a focus chip's ×: that one out
    if (end) {
      const chip = end.closest('.agents-home-focus-chip')!;
      const next = (chip.nextElementSibling ?? chip.previousElementSibling)?.querySelector('[data-focus-remove]')?.id;
      const done = await setFocus({remove: end.getAttribute('data-focus-remove')!}, end.closest('.agents-home-focus')!.getAttribute('data-failed')!);
      if (done && (document.activeElement === end || document.activeElement === document.body)) { // unless moved meanwhile
        const chipLeft = next ? document.querySelector<HTMLElement>(`#${CSS.escape(next)}`) : null; // by id: a refresh may have redrawn the chips
        if (chipLeft) chipLeft.focus();
        else focusPrompt();
      }
      return;
    }
    const toggle = (e.target as Element).closest('[data-overview-toggle]');
    if (toggle) setOpen(!isOpen(), e.detail === 0); // a key press moves the focus along, a click leaves it
  });
  el.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && isOpen() && (e.target as Element).closest('#agents-home-overview')) {
      e.preventDefault();
      setOpen(false, true);
    }
  });

  const focusStart = () => el.querySelector('.agents-home-grid')?.getAttribute('data-focus-start') ?? '';
  let started = focusStart();
  const refresh = liveFragment(el, el.getAttribute('data-url')!, ['agent-tasks', 'agent-connections', 'agent-activity'], () => {
    composer?.reconcile();
    showOpen();
    const start = focusStart();
    if (start !== started && start) composer?.follow(Number(start)); // a new focus: the box moves to it unless already used
    started = start;
  });
  window.addEventListener(focusEvent, () => refresh(true));
  window.addEventListener(repoMarkEvent, () => refresh(true)); // a colour or icon picked in the sidebar's popup, live updates or not
  window.addEventListener(projectMadeEvent, (e) => {
    if (!composer) return;
    e.preventDefault();
    composer.add((e as CustomEvent<StartRepo>).detail);
    refresh(true); // an answer on its way was read before the project was there
  });

  document.addEventListener('keydown', (e) => {
    const field = el.querySelector<HTMLTextAreaElement>('#agents-home-text');
    if (composeKey(e) && field && promptSurface(field).visible() && !document.querySelector('.ui.modal.visible')) {
      e.preventDefault();
      promptSurface(field).focus();
    }
  });
}
