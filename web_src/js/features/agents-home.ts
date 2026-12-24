import {liveFragment} from './agents/live-fragment.ts';
import {initHomeComposer, type StartRepo} from './agents-home-composer.ts';
import {repoMarkEvent} from './agents/repo-setup.ts';
import {projectMadeEvent} from './agents/new-project.ts';
import {localUserSettings} from '../modules/user-settings.ts';

export const overviewKey = 'agents-home-overview'; // also read before the first paint in agents_home.tmpl
const wideScreen = window.matchMedia('(min-width: 768px)'); // narrower, Overview is a full screen nobody wants on arrival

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
  el.addEventListener('click', (e) => {
    const toggle = (e.target as Element).closest('[data-overview-toggle]');
    if (toggle) setOpen(!isOpen(), e.detail === 0); // a key press moves the focus along, a click leaves it
  });
  el.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && isOpen() && (e.target as Element).closest('#agents-home-overview')) {
      e.preventDefault();
      setOpen(false, true);
    }
  });

  const refresh = liveFragment(el, el.getAttribute('data-url')!, ['agent-tasks', 'agent-connections', 'agent-activity'], () => {
    composer?.reconcile();
    showOpen();
  });
  window.addEventListener(repoMarkEvent, () => refresh(true)); // a colour or icon picked in the sidebar's popup, live updates or not
  window.addEventListener(projectMadeEvent, (e) => {
    if (!composer) return;
    e.preventDefault();
    composer.add((e as CustomEvent<StartRepo>).detail);
    refresh(true); // an answer on its way was read before the project was there
  });

  document.addEventListener('keydown', (e) => {
    const textarea = el.querySelector<HTMLTextAreaElement>('#agents-home-text');
    if (composeKey(e) && textarea?.offsetParent && !document.querySelector('.ui.modal.visible')) {
      e.preventDefault();
      textarea.focus();
    }
  });
}
