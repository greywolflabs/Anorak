import PipelineSharedUse from './PipelineSharedUse.vue';
import {createApp, h, nextTick} from 'vue';
import type {OnEvent} from './PipelineOnEvents.vue';

const post = vi.hoisted(() => vi.fn());
vi.mock('../modules/fetch.ts', () => ({POST: post, GET: vi.fn()}));
beforeEach(() => post.mockReset().mockImplementation(() => Promise.resolve(Response.json({errorMessage: 'refused'}, {status: 400}))));

const args = 'github.event.command.args';
function mount(events: OnEvent[], editable: boolean) {
  const data = {
    version: 1, on_link: '/on', save_link: '/save', can_edit: true, events_editable: editable, view: {events, text: ''}, name: 'deploy', cancel_older: false,
    events: [{name: 'issue_comment', label: 'Comment', fields: null, cond: [{key: 'on_pull', label: 'On a pull request', kind: 'yesno' as const}], from: [{expr: args, label: 'Words after the command'}]}],
    ref_type: 'branch', ref: '', ask_updates: false, ci_name: 'o/ci', update_link: '/update', params: [{name: 'env', type: 'string', value: 'staging'}],
    params_known: true, params_hidden: false, on: true, switch_link: '/switch/', change_link: '/edit', activity_link: '/history', stop_link: '/delete',
    texts: new Proxy<Record<string, string>>({cond_n: 'only if %d', tag: 'Tag: %s'}, {get: (o, k) => o[k as string] ?? String(k)}),
  };
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp({render: () => h(PipelineSharedUse, {data})});
  app.mount(root);
  const chips = () => [...root.querySelectorAll<HTMLElement>('.pb-chip-open')];
  return {root, chips, unmount: () => { app.unmount(); root.remove() }};
}

test('a refused edit shows what is saved again', async () => {
  const {root, chips, unmount} = mount([{name: 'issue_comment', settings: [{name: 'env', value: 'prod'}]}], true);
  chips()[0].click();
  await nextTick();
  const pick = root.querySelector<HTMLSelectElement>('#pb-ev-issue_comment-env')!;
  expect(pick.value).toBe('fixed');
  pick.value = args;
  pick.dispatchEvent(new Event('change'));
  await vi.waitFor(() => expect(root.querySelector('[role=alert]')!.textContent).toBe('refused'));
  expect(pick.value).toBe('fixed');
  unmount();
});

test('an event stored twice shows twice, each with its own condition', async () => {
  const {root, chips, unmount} = mount([
    {name: 'issue_comment', if: 'github.event.is_pull', if_rows: [{field: 'on_pull', op: 'is', value: 'true'}]},
    {name: 'issue_comment', settings: [{name: 'env', value: 'prod'}]},
  ], false);
  expect(chips().map((c) => c.textContent)).toEqual(['Comment · only if 1', 'Comment']);
  chips()[0].click();
  await nextTick();
  expect(root.querySelectorAll('.pb-cond')).toHaveLength(1);
  chips()[1].click();
  await nextTick();
  expect(root.querySelectorAll('.pb-cond')).toHaveLength(0);
  expect(root.querySelector<HTMLSelectElement>('#pb-ev-issue_comment-env')!.value).toBe('fixed');
  unmount();
});

test('what starts it reads as the head says it, and a lone event can go', async () => {
  const manual = mount([], true);
  expect(manual.root.querySelector('.pb-use-manual')!.textContent).toBe('manual_only');
  expect(manual.root.querySelector('[data-mode=stay]')!.textContent.trim()).toBe('updates_stay_unknown'); // no version number to name
  manual.unmount();
  const {root, chips, unmount} = mount([{name: 'push', fields: {tags: ['v*']}}], true);
  expect(chips().map((c) => c.textContent)).toEqual(['Tag: v*']);
  post.mockImplementationOnce(() => Promise.resolve(Response.json({version: 2, on: {events: [], text: ''}})));
  root.querySelector<HTMLButtonElement>('.pb-x')!.click();
  await vi.waitFor(() => expect(root.querySelector('.pb-use-manual')).not.toBeNull());
  expect(post).toHaveBeenCalledWith('/on', {data: {version: 1, on_ops: [{op: 'remove_event', event: 'push'}]}});
  unmount();
});

test('Save shows once a name is typed, and a choice saves at once without it', async () => {
  const {root, unmount} = mount([{name: 'issue_comment'}], true);
  expect(root.querySelector('[data-testid=shared-save]')).toBeNull();
  const name = root.querySelector<HTMLInputElement>('#pb-shared-status')!;
  name.value = 'typed';
  name.dispatchEvent(new Event('input'));
  await nextTick();
  expect(root.querySelector('[data-testid=shared-save]')).not.toBeNull();
  post.mockImplementationOnce(() => Promise.resolve(Response.json({version: 2})));
  const newer = root.querySelector<HTMLSelectElement>('#pb-shared-newer')!;
  newer.value = 'cancel';
  newer.dispatchEvent(new Event('change'));
  await vi.waitFor(() => expect(post).toHaveBeenCalledWith('/save', {data: expect.objectContaining({name: 'deploy', cancel_older: true})}));
  await vi.waitFor(() => expect(newer.disabled).toBe(false));
  expect(newer.value).toBe('cancel');
  post.mockImplementation(() => Promise.resolve(Response.json({version: 3, name: 'deploy', ref: 'abc', params_known: true, params: [{name: 'env', type: 'string', value: 'staging'}]})));
  root.querySelector<HTMLButtonElement>('[data-mode=ask]')!.click();
  await vi.waitFor(() => expect(post).toHaveBeenLastCalledWith('/save', {data: expect.objectContaining({name: 'deploy', ref_type: 'version', ask_updates: true})}));
  await vi.waitFor(() => expect(root.querySelector('.pb-use-foot [role=status]')).not.toBeNull());
  expect(root.querySelector('[data-mode=ask]')!.getAttribute('aria-pressed')).toBe('true');
  expect(name.value).toBe('typed');
  expect(root.querySelector('[data-testid=shared-save]')).not.toBeNull();
  unmount();
});
