import {createApp} from 'vue';
import {registerGlobalInitFunc} from '../modules/observer.ts';
import {initStoreClone} from './repo-pipelines-builder.ts';
import {GET, POST} from '../modules/fetch.ts';
import {svg} from '../svg.ts';
import {activePageTimerRefresh, createElementFromHTML, morphElementWithProtection} from '../utils/dom.ts';

// fleetState is what the admin did on the status part: the ticked confirmations of the Apply form for one commit, the
// template rows and logs left open, and by trial a failed Stop's message with the trial's state it failed in
type FleetState = {commit: string; ticked: string[]; open: string[]; stopErrors: Record<string, {state: string; message: string}>};

export function readFleetState(el: Element): FleetState {
  const form = el.querySelector<HTMLFormElement>('form.fl-apply');
  const stopErrors: FleetState['stopErrors'] = {};
  for (const row of el.querySelectorAll('[data-trial]')) {
    const message = row.querySelector('[data-fleet-stop-error]')?.textContent;
    if (message) stopErrors[row.getAttribute('data-trial')!] = {state: row.getAttribute('data-trial-state')!, message};
  }
  return {
    commit: form?.getAttribute('data-commit') ?? '',
    ticked: form ? Array.from(form.querySelectorAll<HTMLInputElement>('input[type=checkbox]:checked'), (i) => i.name) : [],
    open: Array.from(el.querySelectorAll<HTMLDetailsElement>('details[data-fleet-key][open]'), (d) => d.getAttribute('data-fleet-key')!),
    stopErrors,
  };
}

// errorOf is a failed answer's errorMessage, '' when its body isn't JSON
async function errorOf(resp: Response): Promise<string> {
  try {
    return (await resp.json()).errorMessage ?? '';
  } catch {
    return '';
  }
}

// showStopError puts a failed Stop's message on its trial's row, in the box's red warning line
export function showStopError(row: Element, message: string) {
  let line = row.querySelector('[data-fleet-stop-error]');
  if (!line) {
    line = document.createElement('div');
    line.className = 'fl-tw fl-red';
    line.setAttribute('data-fleet-stop-error', '');
    line.setAttribute('role', 'alert');
    row.append(line);
  }
  line.innerHTML = svg('octicon-alert', 12);
  line.append(Object.assign(document.createElement('span'), {textContent: message}));
}

// restoreFleetState sets the state back after a morph: the ticks only while the form is for the same commit, a Stop's
// error only while its trial is in the state it failed in
export function restoreFleetState(el: Element, state: FleetState) {
  for (const d of el.querySelectorAll<HTMLDetailsElement>('details[data-fleet-key]')) {
    d.open = state.open.includes(d.getAttribute('data-fleet-key')!);
  }
  for (const [id, e] of Object.entries(state.stopErrors)) {
    const row = el.querySelector(`[data-trial="${CSS.escape(id)}"]`);
    if (row?.getAttribute('data-trial-state') === e.state) showStopError(row, e.message);
  }
  const form = el.querySelector<HTMLFormElement>('form.fl-apply');
  if (form?.getAttribute('data-commit') === state.commit) {
    for (const box of form.querySelectorAll<HTMLInputElement>('input[type=checkbox]')) box.checked = state.ticked.includes(box.name);
  }
  syncApply(el);
}

// syncApply allows Apply once every confirmation it needs is ticked
function syncApply(el: Element) {
  const form = el.querySelector<HTMLFormElement>('form.fl-apply');
  if (!form) return;
  const boxes = Array.from(form.querySelectorAll<HTMLInputElement>('input[type=checkbox]'));
  form.querySelector<HTMLButtonElement>('button[type=submit]')!.disabled = boxes.some((b) => !b.checked);
}

function tickChecked(el: Element) {
  const hint = el.querySelector<HTMLElement>('[data-fleet-checked]');
  if (!hint) return;
  const s = Math.round((Date.now() - Number(el.getAttribute('data-fleet-at'))) / 1000);
  hint.textContent = s < 60 ? hint.getAttribute('data-text-s')!.replace('%s', () => String(s)) : hint.getAttribute('data-text-min')!.replace('%s', () => String(Math.floor(s / 60)));
}

// fleetRefreshEvent asks the Status tab to poll now: a trial started or stopped
const fleetRefreshEvent = 'fleet-refresh';

function initAdminFleet(el: HTMLElement) {
  let current: Element = el;
  current.setAttribute('data-fleet-at', String(Date.now()));
  document.addEventListener('change', (e) => {
    if ((e.target as Element).closest('form.fl-apply')) syncApply(current);
  });
  syncApply(current);
  setInterval(() => tickChecked(current), 1000);
  async function refresh() {
    try {
      const resp = await GET(current.getAttribute('data-refresh-link')!);
      if (!resp.ok) return;
      const html = await resp.text();
      const state = readFleetState(current);
      current = morphElementWithProtection(current, createElementFromHTML(html), {morphStyle: 'outerHTML'});
      current.setAttribute('data-fleet-at', String(Date.now()));
      restoreFleetState(current, state);
    } catch (err) { // the timer schedules the next poll only once this returns, so a failed one must not throw
      console.error('Fleet status refresh:', err);
    }
  }
  let polls = Promise.resolve();
  const poll = () => { // one at a time: a later one morphs over an earlier one's answer
    polls = (async (prev: Promise<void>) => {
      await prev;
      await refresh();
    })(polls);
    return polls;
  };
  document.addEventListener(fleetRefreshEvent, poll);
  document.addEventListener('click', async (e) => {
    const stop = (e.target as Element).closest<HTMLButtonElement>('button[data-fleet-stop]');
    if (!stop) return;
    const row = stop.closest('[data-trial]')!;
    stop.disabled = true;
    let failed = '';
    try {
      const resp = await POST(stop.getAttribute('data-fleet-stop')!);
      if (!resp.ok) failed = (await errorOf(resp)) || `${resp.status} ${resp.statusText}`;
    } catch (err) {
      failed = err instanceof Error ? err.message : String(err);
    }
    if (failed) {
      showStopError(row, failed);
      stop.disabled = false; // to try again
    }
    await poll(); // its row shows the trial stopped, or how it ended meanwhile; an error stays while its state does
  });
  activePageTimerRefresh({interval: () => Number(current.getAttribute('data-refresh-interval')), callback: poll});
}

async function initAdminFleetTry(el: HTMLElement) {
  const {default: FleetTrialDialog} = await import('../components/FleetTrialDialog.vue');
  const data = JSON.parse(el.getAttribute('data-try')!);
  const dialog = createApp(FleetTrialDialog, {
    data, onStarted: () => document.dispatchEvent(new CustomEvent(fleetRefreshEvent)),
  }).mount(el) as unknown as {open: (want?: {branch?: string; template?: string}) => Promise<void>};
  document.addEventListener('click', (e) => {
    if ((e.target as Element).closest('button[data-fleet-try]')) dialog.open();
  });
  if (data.open) { // the editor's Try it link: once, so a reload doesn't open it again
    const url = new URL(window.location.href);
    url.searchParams.delete('try');
    url.searchParams.delete('template');
    window.history.replaceState(window.history.state, '', url);
    dialog.open(data.open);
  }
}

async function initAdminFleetEditor(el: HTMLElement) {
  const {default: FleetEditor} = await import('../components/FleetEditor.vue');
  createApp(FleetEditor, {data: JSON.parse(el.getAttribute('data-editor')!)}).mount(el);
}

async function initAdminFleetHistory(el: HTMLElement) {
  const {default: FleetRestore} = await import('../components/FleetRestore.vue');
  createApp(FleetRestore, {data: JSON.parse(el.getAttribute('data-restore')!)}).mount(el);
}

// initAddRunners mounts the Add runners form, which a button with data-add-runners opens, and ?add=1 once
async function initAddRunners(el: HTMLElement) {
  const {default: AddRunnersDialog} = await import('../components/AddRunnersDialog.vue');
  const dialog = createApp(AddRunnersDialog, {data: JSON.parse(el.getAttribute('data-add')!)}).mount(el) as unknown as {open: () => Promise<void>};
  document.addEventListener('click', (e) => {
    if ((e.target as Element).closest('[data-add-runners]')) dialog.open();
  });
  const url = new URL(window.location.href);
  if (url.searchParams.get('add') === '1') {
    url.searchParams.delete('add');
    window.history.replaceState(window.history.state, '', url);
    dialog.open();
  }
}

export function initAdminFleetPage() {
  registerGlobalInitFunc('initAddRunners', initAddRunners);
  registerGlobalInitFunc('initAdminFleet', initAdminFleet);
  registerGlobalInitFunc('initFleetClone', initStoreClone);
  registerGlobalInitFunc('initAdminFleetEditor', initAdminFleetEditor);
  registerGlobalInitFunc('initAdminFleetHistory', initAdminFleetHistory);
  registerGlobalInitFunc('initAdminFleetTry', initAdminFleetTry);
}
