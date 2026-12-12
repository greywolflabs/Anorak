import {createApp, h, nextTick, ref} from 'vue';
import FleetDraftBar from './FleetDraftBar.vue';
import FleetPromoteDialog from './FleetPromoteDialog.vue';
import type {FleetBar, FleetCheck} from './FleetEditor.utils.ts';

const texts = new Proxy<Record<string, string>>({}, {get: (_, k: string) => k});

function mountBar(bar: Partial<FleetBar>, unsaved: string[] = []) {
  const root = document.createElement('div');
  document.body.append(root);
  const full: FleetBar = {on: 'draft', branch: 'drafts/1', head: 'h', changes: ['runners/fleet.yaml'], can_save: true, draft_link: '/e', production_link: '/e?on=production', page_link: '/e', ...bar};
  const app = createApp(FleetDraftBar, {
    bar: full, texts, unsaved, saveBlocked: '', saveOff: false, frozen: false, saving: false, canTry: true, error: '',
    discardDraft: () => Promise.resolve(true), update: () => Promise.resolve([]),
  });
  app.mount(root);
  const buttons = () => [...root.querySelectorAll<HTMLButtonElement>('.fl-save button')].map((b) => b.textContent.trim());
  return {root, buttons, done: () => { app.unmount(); root.remove() }};
}

test('the draft bar shows what the draft can do', () => {
  let b = mountBar({});
  expect(b.root.querySelector('[data-testid="fleet-bar-saved"]')).not.toBeNull();
  expect(b.buttons()).toEqual(['▶ try_draft', 'discard_draft', 'promote']);
  b.done();

  b = mountBar({on: 'task', branch: 'anorak/x', can_save: false, read_only: 'task', task: {agent: 'Claude', title: 'x', link: ''}});
  expect(b.buttons()).toEqual(['▶ try_draft', 'promote']); // a reader can't discard someone else's draft
  b.done();

  b = mountBar({production_moved: true});
  expect(b.root.querySelector('[data-testid="fleet-production-moved"] button')!.textContent.trim()).toBe('update_draft');
  expect(b.root.querySelector<HTMLButtonElement>('[data-testid="fleet-promote-open"]')!.disabled).toBe(true);
  b.done();

  b = mountBar({on: 'production', version: 3, promoted_unix: 1, promoted_by_you: true, history_link: '/h'});
  expect(b.root.querySelector('[data-testid="fleet-bar-production"]')!.textContent).toContain('in_production');
  expect(b.buttons()).toEqual([]);
  expect(b.root.querySelector('[data-testid="fleet-bar-history"]')!.getAttribute('href')).toBe('/h');
  b.done();

  b = mountBar({}, ['runners/fleet.yaml']);
  expect(b.buttons()).toEqual(['discard', 'save_draft']);
  b.done();
});

test('Promote waits for every confirmation and says when nothing starts here', async () => {
  const root = document.createElement('div');
  document.body.append(root);
  const check = ref<FleetCheck | null>(null);
  const sent: any[] = [];
  const app = createApp({render: () => h(FleetPromoteDialog, {check: check.value, texts, sending: false, error: '', onSend: (p: any) => { sent.push(p) }})});
  app.mount(root);
  const go = () => root.querySelector<HTMLButtonElement>('[data-testid="fleet-promote-go"]')!;

  check.value = {
    head: 'h', base: 'b', note: 'ci(runners): change go', version: 4, runs_here: true, notes: null,
    files: [{path: 'runners/templates/go.yaml', op: 'create', old: '', new: 'labels: [go]\n'}],
    confirms: [{need: 'capacity', text: 'at its peak this fleet uses 10 CPUs'}],
  };
  await nextTick();
  await nextTick();
  expect(root.querySelector('dialog[open]')).not.toBeNull();
  expect(root.querySelector('.fl-tag-new')).not.toBeNull();
  expect(go().textContent.trim()).toBe('promote_go');
  expect(go().disabled).toBe(true);
  root.querySelector<HTMLInputElement>('.fl-cb input')!.click();
  await nextTick();
  go().click();
  expect(sent).toEqual([{note: '', confirm: ['capacity'], reviewers: [], teams: []}]);

  const asked = check.value;
  check.value = null; // closed and opened again: the confirmation is asked again
  await nextTick();
  check.value = {...asked};
  await nextTick();
  await nextTick();
  expect(go().disabled).toBe(true);

  check.value = {...check.value, runs_here: false, not_here: 'no runner containers on this machine', confirms: []};
  await nextTick();
  expect(root.querySelector('[data-testid="fleet-not-here"]')!.textContent).toBe('No runner containers on this machine');
  expect(go().textContent.trim()).toBe('promote_here');
  app.unmount();
  root.remove();
});
