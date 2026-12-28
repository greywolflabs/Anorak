import {userEvent} from 'vitest/browser';
import '../../fomantic/build/fomantic.js';
import {initGiteaFomantic} from '../modules/fomantic.ts';
import {GET, POST} from '../modules/fetch.ts';
import {applyAreYouSure, shouldTriggerAreYouSure} from '../modules/are-you-sure.ts';
import {initRepoAgentTaskNew} from './repo-agents-new.ts';
import {initAgentChip, type ChipEngine} from './agents/agent-chip.ts';
import type {ModelGroup} from './agents/model-choices.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn(), POST: vi.fn()}));

initGiteaFomantic();

beforeEach(() => {
  vi.mocked(POST).mockReset();
  vi.mocked(GET).mockReset();
});
afterEach(() => {
  document.body.replaceChildren();
  window.history.replaceState(null, '', window.location.pathname + window.location.search);
});

// Home's composer, its task page a hash so that opening it keeps the test's page
function composer(attach = false) {
  document.body.innerHTML = `<form class="agent-task-form" data-action="/o/r/agents" data-task-url="#task-" data-texts='{"failed":"Failed","invalid":"Invalid","attach_failed":"%[1]s failed","attach_remove":"Remove %[1]s"}'
    ${attach ? 'data-attach-url="/o/r/agents/attachments" data-max-files="5"' : ''}>
    <div class="agent-composer">
      <div class="agent-uploads"></div>
      <textarea name="text" data-enter-sends></textarea>
      <button class="agent-attach" type="button"></button>
      <input class="agent-attach-input" type="file" multiple hidden>
      <input type="hidden" name="attachments" value="" autocomplete="off">
    </div>
    <input type="hidden" name="mode" value="plan">
    <div class="agent-task-new-error tw-hidden"></div>
    <button type="submit"><span></span></button>
  </form>`;
  const form = document.querySelector('form')!;
  applyAreYouSure(form); // as every page's forms get
  initRepoAgentTaskNew();
  const text = form.querySelector('textarea')!;
  text.value = 'Add dark mode';
  text.dispatchEvent(new Event('input', {bubbles: true}));
  return {form, text};
}

function addFile(form: HTMLFormElement, name: string) {
  const input = form.querySelector<HTMLInputElement>('.agent-attach-input')!;
  const files = new DataTransfer();
  files.items.add(new File(['x'], name));
  input.files = files.files;
  input.dispatchEvent(new Event('change'));
}

test('Enter held down since the jump box sends nothing, pressed again it does', () => {
  const {form, text} = composer();
  const submitted = vi.fn((e: Event) => {
    e.preventDefault();
    e.stopImmediatePropagation();
  });
  form.addEventListener('submit', submitted, {capture: true});
  text.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', repeat: true, bubbles: true, cancelable: true}));
  expect(submitted).not.toHaveBeenCalled();
  text.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true, cancelable: true}));
  expect(submitted).toHaveBeenCalledTimes(1);
});

test('the agent the chip picks, the mode and the branch never ask before leaving, only an instruction does', () => {
  const start = {agents: [{id: 7, name: 'Go backend', engine: 'claude', model: '', effort: '', model_server: '', model_server_source: ''}], engines: [{name: 'claude', connected: true, signed_in: true, models: [], efforts: []}], repo: 'o/r', default_agent: 0};
  document.body.innerHTML = `<form class="agent-task-form" data-action="/o/r/agents" data-task-url="#task-" data-texts='{"signed_in":"signed in","default_model":"default model","default_for":"Default for %[1]s"}'>
    <textarea name="text" data-enter-sends autofocus></textarea>
    <div class="ui dropdown agent-pick"><input type="hidden" name="agent" value=""><div class="text">Agent</div>
      <div class="menu agent-menu"><div class="divider agent-menu-end"></div><div class="item agent-menu-default tw-hidden" data-value="default"><span class="agent-menu-cb"></span><span class="agent-menu-default-text"></span></div><a class="item agent-menu-foot" data-value="manage" href="/user/settings/agents">Manage agents…</a></div></div>
    <div class="agent-task-new-mode"><button type="button" data-mode="build">Work</button><button type="button" data-mode="plan">Plan</button></div>
    <input class="ays-ignore" type="hidden" name="mode" value="build">
    <div class="ui dropdown ays-ignore"><input type="hidden" name="base_branch" value="main"><input name="branch_filter"></div>
    <div class="agent-task-new-error tw-hidden"></div>
    <button type="submit"><span></span></button>
  </form>`;
  const form = document.querySelector('form')!;
  applyAreYouSure(form); // the page's guard takes the form before the chip picks
  initRepoAgentTaskNew();
  initAgentChip(form.querySelector('.agent-pick')!, JSON.parse(form.getAttribute('data-texts')!)).apply(start.agents, start.engines, false, {repo: start.repo, default_agent: start.default_agent, url: '/o/r/agents/default'}); // as Home's script picks per repo
  expect(form.querySelector<HTMLInputElement>('input[name=agent]')!.value).toBe('7');
  const text = form.querySelector('textarea')!;
  text.dispatchEvent(new KeyboardEvent('keyup', {key: 'Shift', bubbles: true})); // a key in the focused, empty box
  form.querySelector<HTMLButtonElement>('[data-mode=plan]')!.click();
  const filter = form.querySelector<HTMLInputElement>('input[name=branch_filter]')!;
  filter.value = 'dev';
  filter.dispatchEvent(new Event('input', {bubbles: true}));
  expect(shouldTriggerAreYouSure()).toBe(false);
  text.value = 'Add dark mode';
  text.dispatchEvent(new Event('input', {bubbles: true}));
  expect(shouldTriggerAreYouSure()).toBe(true);
});

test('the chip names the engines on a sign-in, and picks one as a click in its menu does', () => {
  const agent = (id: number, engine: string, server = '') => ({id, name: `A${id}`, engine, model: '', effort: '', model_server: server, model_server_source: server && 'user'});
  const engine = (name: string, groups: ModelGroup[] = []): ChipEngine => ({name, connected: true, signed_in: name !== 'opencode', models: [], efforts: [], groups});
  document.body.innerHTML = `<form><div class="ui dropdown agent-pick"><input type="hidden" name="agent" value=""><div class="text">Agent</div>
    <div class="menu agent-menu"><div class="divider agent-menu-end"></div><div class="item agent-menu-default tw-hidden" data-value="default"><span class="agent-menu-cb"></span><span class="agent-menu-default-text"></span></div><a class="item agent-menu-foot" data-value="manage" href="/user/settings/agents">Manage agents…</a></div></div></form>`;
  const picks = vi.fn();
  const input = document.querySelector<HTMLInputElement>('input[name=agent]')!;
  const changed = vi.fn();
  input.addEventListener('change', changed);
  const chip = initAgentChip(document.querySelector('.agent-pick')!, {signed_in: 'signed in', not_signed_in: 'not signed in', default_model: 'default model', sign_in_to: 'Sign in to %[1]s', server_down: '%[1]s is down'}, () => false, picks);
  chip.apply([agent(1, 'claude'), agent(2, 'opencode', 'lab'), agent(3, 'codex'), agent(4, 'codex')],
    [engine('claude'), engine('opencode', [{answers: true, source: 'user', server: 'lab', checked: 0, models: []}]), engine('codex')], false);
  expect([chip.picked()!.id, picks.mock.calls.length]).toEqual([1, 1]);
  expect(chip.planEngines()).toEqual(['claude', 'codex']); // OpenCode runs only on its model server here, on no plan
  changed.mockClear();
  chip.pickEngine('codex');
  expect([chip.picked()!.id, picks.mock.calls.length]).toEqual([3, 2]); // its first
  expect(changed).toHaveBeenCalled(); // and the form hears of it, as of a click
  chip.pickEngine('opencode');
  expect(chip.picked()!.id).toBe(3);
  chip.apply([agent(1, 'claude'), agent(3, 'codex', 'lab')], [engine('claude'), engine('codex', [{answers: true, source: 'user', server: 'lab', checked: 0, models: []}])], true);
  expect([chip.picked()!.id, chip.planEngines(), picks.mock.calls.length]).toEqual([3, ['claude'], 3]); // kept by its ID, now on a model server: told
});

test('a sent task opens with no leave prompt, though Enter came up after the submit', async () => {
  const {form, text} = composer();
  vi.mocked(POST).mockResolvedValue(Response.json({index: 1}, {status: 201}));
  form.requestSubmit();
  text.dispatchEvent(new KeyboardEvent('keyup', {key: 'Enter', bubbles: true}));
  await vi.waitFor(() => expect(window.location.hash).toBe('#task-1'));
  expect(shouldTriggerAreYouSure()).toBe(false);
  text.value = 'Add a light mode too';
  text.dispatchEvent(new Event('input', {bubbles: true}));
  expect(shouldTriggerAreYouSure()).toBe(true); // back on the page, a new instruction is guarded again
});

test('an edit made while the send is on its way stays guarded', async () => {
  const {form, text} = composer();
  const created = Promise.withResolvers<Response>();
  vi.mocked(POST).mockReturnValue(created.promise);
  form.requestSubmit();
  await vi.waitFor(() => expect(POST).toHaveBeenCalled());
  text.value = 'Add dark mode, and a light one';
  text.dispatchEvent(new Event('input', {bubbles: true}));
  created.resolve(Response.json({index: 2}, {status: 201}));
  await vi.waitFor(() => expect(window.location.hash).toBe('#task-2'));
  expect(shouldTriggerAreYouSure()).toBe(true);
  expect(form.querySelector('button[type=submit]')!.classList.contains('loading')).toBe(false); // who stays can send them
});

test('a blocked form sends nothing, and a send keeps where it started while the target changes', async () => {
  const {form} = composer();
  form.setAttribute('data-blocked', '');
  form.requestSubmit();
  expect(POST).not.toHaveBeenCalled();
  form.removeAttribute('data-blocked');
  const created = Promise.withResolvers<Response>();
  vi.mocked(POST).mockReturnValue(created.promise);
  form.requestSubmit();
  expect(form.getAttribute('aria-busy')).toBe('true');
  form.setAttribute('data-action', '/o/other/agents'); // as Home's repo picker would
  form.setAttribute('data-task-url', '#other-');
  created.resolve(Response.json({index: 3}, {status: 201}));
  await vi.waitFor(() => expect(window.location.hash).toBe('#task-3'));
  expect(vi.mocked(POST).mock.calls[0][0]).toBe('/o/r/agents');
});

test('typing in a picker\'s filter keeps a lost send\'s key for its retry', async () => {
  const {form} = composer();
  const filter = document.createElement('input');
  filter.name = 'repo_filter';
  form.append(filter);
  vi.mocked(POST).mockResolvedValueOnce(new Response(null, {status: 502})).mockResolvedValue(Response.json({index: 5}, {status: 201}));
  form.requestSubmit();
  await vi.waitFor(() => expect(form.hasAttribute('aria-busy')).toBe(false));
  filter.value = 'u/';
  filter.dispatchEvent(new Event('input', {bubbles: true}));
  form.requestSubmit();
  await vi.waitFor(() => expect(window.location.hash).toBe('#task-5'));
  const keys = vi.mocked(POST).mock.calls.map((c) => (c[1]!.headers as Record<string, string>)['Idempotency-Key']);
  expect(keys[1]).toBe(keys[0]);
});

test('a refused send keeps the text guarded', async () => {
  const {form} = composer();
  vi.mocked(POST).mockResolvedValue(Response.json({error: 'invalid'}, {status: 422}));
  form.requestSubmit(); // the send button, so no keyup follows
  await vi.waitFor(() => expect(form.querySelector('.agent-task-new-error')!.classList.contains('tw-hidden')).toBe(false));
  expect(shouldTriggerAreYouSure()).toBe(true);
});

test('files go with the instruction once uploaded, and leave the page with it', async () => {
  const {form} = composer(true);
  const uploaded = Promise.withResolvers<Response>();
  vi.mocked(POST).mockImplementation((url) => (url.endsWith('/attachments') ? uploaded.promise : Promise.resolve(Response.json({index: 4}, {status: 201}))));
  addFile(form, 'mockup.png');
  form.requestSubmit();
  await Promise.resolve();
  expect(POST).toHaveBeenCalledTimes(1); // the send waits for its file
  uploaded.resolve(Response.json({uuid: 'u1'}));
  await vi.waitFor(() => expect(window.location.hash).toBe('#task-4'));
  expect(vi.mocked(POST).mock.calls[1][1]!.data).toMatchObject({text: 'Add dark mode', attachments: ['u1']});
  expect(form.querySelector('.agent-upload'), 'a Back to the page has none to send again').toBeNull();
  expect(shouldTriggerAreYouSure()).toBe(false);
});

test('a failed upload stops the send, keeping the text and the file', async () => {
  const {form} = composer(true);
  vi.mocked(POST).mockResolvedValue(new Response(null, {status: 413}));
  addFile(form, 'huge.bin');
  form.requestSubmit();
  await vi.waitFor(() => expect(form.querySelector('.agent-task-new-error')!.textContent).toBe('huge.bin failed'));
  expect(POST).toHaveBeenCalledTimes(1);
  expect(form.querySelector('.agent-upload-failed')).not.toBeNull();
  expect(form.querySelector('button[type=submit]')!.classList.contains('loading')).toBe(false);
  expect(shouldTriggerAreYouSure()).toBe(true);
});

test('an upload removed before the send leaves the send its key', async () => {
  const {form} = composer(true);
  const uploaded = Promise.withResolvers<Response>();
  const created = Promise.withResolvers<Response>();
  vi.mocked(POST).mockImplementation((url) => {
    if (url.endsWith('/attachments')) return uploaded.promise;
    return url.endsWith('/remove') ? Promise.resolve(new Response(null, {status: 204})) : created.promise;
  });
  addFile(form, 'old.png');
  form.querySelector<HTMLButtonElement>('.agent-upload-remove')!.click();
  form.requestSubmit();
  await vi.waitFor(() => expect(POST).toHaveBeenCalledWith('/o/r/agents', expect.anything()));
  uploaded.resolve(Response.json({uuid: 'u0'}));
  await vi.waitFor(() => expect(POST).toHaveBeenCalledWith('/o/r/agents/attachments/u0/remove'));
  created.reject(new Error('offline')); // it may have started the task: the retry must say it's the same send
  await vi.waitFor(() => expect(form.querySelector('.agent-task-new-error')!.classList.contains('tw-hidden')).toBe(false));
  vi.mocked(POST).mockResolvedValue(Response.json({index: 5}, {status: 201}));
  form.requestSubmit();
  await vi.waitFor(() => expect(window.location.hash).toBe('#task-5'));
  const keys = vi.mocked(POST).mock.calls.filter(([url]) => url === '/o/r/agents').map(([, opts]) => opts!.headers);
  expect(keys).toHaveLength(2);
  expect(keys[1]).toEqual(keys[0]);
});

test('a file on its way asks before leaving, though nothing is typed', () => {
  const {form, text} = composer(true);
  text.value = '';
  text.dispatchEvent(new Event('input', {bubbles: true}));
  expect(shouldTriggerAreYouSure()).toBe(false);
  vi.mocked(POST).mockReturnValue(Promise.withResolvers<Response>().promise);
  addFile(form, 'mockup.png');
  expect(shouldTriggerAreYouSure()).toBe(true);
  form.querySelector<HTMLButtonElement>('.agent-upload-remove')!.click();
  expect(shouldTriggerAreYouSure()).toBe(false);
});

function shown(form: HTMLFormElement, selector: string): HTMLElement {
  const el = form.querySelector<HTMLElement>(selector);
  if (!el) throw new Error(`no ${selector} yet`); // waitFor tries again
  return el;
}

test('the issues a composer starts with go with the create, and each change to them is a new send', async () => {
  const prefill = [{id: 5, number: 3, repo: 'o/r', repo_id: 1, title: 'Dark mode', state: 'open', closes: true}];
  document.body.innerHTML = `<form class="agent-task-form" data-action="/o/r/agents" data-task-url="#task-" data-repo-id="1" data-repo="o/r"
    data-texts='{"failed":"Failed","issues_invalid":"An issue cannot be linked","issues_chip_closes":"Closes","issues_chip_refs":"Refs","issues_remove":"Remove %[1]s","issues_link":"Link issue","issues_suggest":"Link %[1]s?","issues_dismiss":"Do not link %[1]s"}'>
    <div class="agent-composer-issues"></div>
    <input type="hidden" name="issues" value='${JSON.stringify(prefill)}' autocomplete="off">
    <textarea name="text" data-enter-sends></textarea>
    <span class="agent-composer-issue-slot"></span>
    <input type="hidden" name="mode" value="build">
    <div class="agent-task-new-error tw-hidden"></div>
    <button type="submit"><span></span></button>
  </form>`;
  const form = document.querySelector('form')!;
  applyAreYouSure(form);
  initRepoAgentTaskNew();
  const chip = await vi.waitFor(() => shown(form, '.agent-issue-chip'));
  expect(chip.textContent).toContain('#3');
  expect(shouldTriggerAreYouSure()).toBe(false); // a prefill isn't an edit
  const text = form.querySelector('textarea')!;
  text.value = 'Fix it';
  text.dispatchEvent(new Event('input', {bubbles: true}));

  vi.mocked(POST).mockResolvedValueOnce(Response.json({error: 'invalid_issue'}, {status: 422})).mockResolvedValue(Response.json({index: 9}, {status: 201}));
  form.requestSubmit();
  await vi.waitFor(() => expect(form.hasAttribute('aria-busy')).toBe(false));
  expect(form.querySelector('.agent-task-new-error')!.textContent).toBe('An issue cannot be linked');
  expect(vi.mocked(POST).mock.calls[0][1]!.data).toMatchObject({issues: [{issue_id: 5, closes: true}]});

  chip.querySelector<HTMLButtonElement>('.agent-issue-chip-closes')!.click();
  await vi.waitFor(() => expect(chip.querySelector('.agent-issue-chip-closes')!.textContent.trim()).toBe('Refs'));
  form.requestSubmit();
  await vi.waitFor(() => expect(window.location.hash).toBe('#task-9'));
  expect(vi.mocked(POST).mock.calls[1][1]!.data).toMatchObject({issues: [{issue_id: 5, closes: false}]});
  const keys = vi.mocked(POST).mock.calls.map((c) => (c[1]!.headers as Record<string, string>)['Idempotency-Key']);
  expect(keys[1]).not.toBe(keys[0]);
});

test('an issue the instruction names is only suggested, and only when it is an issue the doer reads', async () => {
  document.body.innerHTML = `<form class="agent-task-form" data-action="/o/r/agents" data-task-url="#task-" data-repo-id="1" data-repo="o/r"
    data-texts='{"issues_chip_closes":"Closes","issues_chip_refs":"Refs","issues_remove":"Remove %[1]s","issues_link":"Link issue","issues_suggest":"Link %[1]s?","issues_dismiss":"Do not link %[1]s"}'>
    <div class="agent-composer-issues"></div>
    <input type="hidden" name="issues" value="" autocomplete="off">
    <textarea name="text" data-enter-sends></textarea>
    <span class="agent-composer-issue-slot"></span>
    <div class="agent-task-new-error tw-hidden"></div>
    <button type="submit"><span></span></button>
  </form>`;
  vi.mocked(GET).mockImplementation((url) => {
    if (url === '/o/r/issues/12/info') return Promise.resolve(Response.json({convertedIssue: {id: 40, number: 12, title: 'Crash', state: 'open', repository: {id: 1, full_name: 'o/r'}}}));
    if (url === '/o/r/issues/13/info') return Promise.resolve(Response.json({convertedIssue: {id: 41, number: 13, title: 'A pull', state: 'open', pull_request: {}, repository: {id: 1, full_name: 'o/r'}}}));
    return Promise.resolve(new Response(null, {status: 404}));
  });
  const form = document.querySelector('form')!;
  initRepoAgentTaskNew();
  const text = form.querySelector('textarea')!;
  text.value = 'See #12, #13 and other/x#2';
  text.dispatchEvent(new Event('input', {bubbles: true}));
  const suggestion = await vi.waitFor(() => shown(form, '.agent-issue-suggest'), {timeout: 2000});
  expect(form.querySelectorAll('.agent-issue-suggest')).toHaveLength(1);
  expect(suggestion.textContent).toContain('Link #12?');
  expect(form.querySelector<HTMLInputElement>('input[name=issues]')!.value).toBe(''); // never linked on its own
  suggestion.querySelector<HTMLButtonElement>('.agent-issue-suggest-link')!.click();
  await vi.waitFor(() => expect(form.querySelector('.agent-issue-suggest')).toBeNull());
  expect(JSON.parse(form.querySelector<HTMLInputElement>('input[name=issues]')!.value)).toMatchObject([{id: 40, closes: true}]);
});

test('with the code-box editor in its place the box sends its Markdown, takes a suggestion, and says why an empty one sends nothing', async () => {
  document.body.innerHTML = `<form class="agent-task-form" data-action="/o/r/agents" data-task-url="#task-" data-texts='{"failed":"Failed"}'>
    <div class="agent-composer agent-prompt"><div class="agent-uploads"></div><label for="t">Prompt</label>
      <textarea id="t" name="text" required data-enter-sends></textarea>
      <button class="agent-code tw-hidden" type="button" data-texts='{"plain_text":"Plain text","hint_new_line":"new line","hint_leaves":"leaves the box","remove":"Make it plain text","empty":"Type what the agent should do.","language":"Language: %s","languages":"Languages","search":"Search languages","in_repo":"In %s","common":"Common","rest":"Search finds every other language","none":"No language matches"}'></button>
      <button class="agent-attach" type="button"></button><input class="agent-attach-input" type="file" hidden>
      <input type="hidden" name="attachments" value=""></div>
    <div class="agent-start-suggestions"><button type="button" data-prompt="Plan the tests">tests</button></div>
    <div class="agent-task-new-mode"><button type="button" data-mode="build">Work</button><button type="button" data-mode="plan">Plan</button></div>
    <input type="hidden" name="mode" value="build">
    <div class="agent-task-new-error tw-hidden" role="alert"></div>
    <button type="submit"><span></span></button>
  </form>`;
  const form = document.querySelector('form')!;
  applyAreYouSure(form);
  initRepoAgentTaskNew();
  const button = form.querySelector<HTMLButtonElement>('.agent-code')!;
  await vi.waitFor(() => expect(button.classList.contains('tw-hidden')).toBe(false)); // swapped after the page's load
  const content = form.querySelector<HTMLElement>('.cm-content')!;

  content.focus();
  await userEvent.keyboard('{Enter}');
  expect(vi.mocked(POST)).not.toHaveBeenCalled();
  expect(form.querySelector('.agent-task-new-error')!.textContent).toBe('Type what the agent should do.');
  expect(content.getAttribute('aria-invalid')).toBe('true');

  form.querySelector<HTMLButtonElement>('[data-prompt]')!.click();
  expect(form.querySelector<HTMLTextAreaElement>('textarea')!.value).toBe('Plan the tests');
  expect(content.hasAttribute('aria-invalid')).toBe(false);
  await userEvent.keyboard('{Shift>}{Enter}{/Shift}```sh{Enter}make test{ArrowDown}Then report.');
  expect(shouldTriggerAreYouSure()).toBe(true);
  vi.mocked(POST).mockResolvedValue(Response.json({index: 2}, {status: 201}));
  await userEvent.keyboard('{Enter}');
  await vi.waitFor(() => expect(window.location.hash).toBe('#task-2'));
  expect(vi.mocked(POST).mock.calls[0][1]!.data).toMatchObject({text: 'Plan the tests\n```sh\nmake test\n```\nThen report.', mode: 'plan'});
});
