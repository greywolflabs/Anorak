import '../../fomantic/build/fomantic.js';
import {initGiteaFomantic} from '../modules/fomantic.ts';
import {GET, POST} from '../modules/fetch.ts';
import {blockedText, initHomeComposer, type StartAnswer} from './agents-home-composer.ts';
import {initRepoAgentTaskNew} from './repo-agents-new.ts';
import {onUserEvent} from '../modules/worker.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn(), POST: vi.fn()}));
vi.mock('../modules/worker.ts', () => ({onUserEvent: vi.fn()}));

initGiteaFomantic();

const texts = {home_no_host: 'No host.', home_no_host_ask: 'Ask an admin.', home_no_host_link: 'Set one up', home_no_own_host: 'No own host.', home_no_own_host_link: 'Set it up', home_not_connected: 'Not signed in.',
  home_connect: 'Connect one', home_check_failed: 'Check failed.', home_retry: 'Try again', not_mapped: 'Not added.', no_engines: 'No engines.',
  attach_failed: '%[1]s failed', attach_remove: 'Remove %[1]s', attach_not_here: 'No files here.', signed_in: 'signed in', not_signed_in: 'not signed in', failed: 'Failed', agent: 'Agent', no_agent: 'No agent.', sign_in_to: 'Sign in to %[1]s', default_model: 'default model', default_for: 'Default for %[1]s', default_failed: 'Not saved.'};
const engines = [{name: 'claude', connected: true, models: [], efforts: []}, {name: 'codex', connected: false, models: [], efforts: []}];
const agents = [{id: 3, name: 'Quick fixes', engine: 'codex', model: '', effort: ''}, {id: 7, name: 'Go backend', engine: 'claude', model: '', effort: 'high'}, {id: 9, name: 'Planner', engine: 'claude', model: '', effort: ''}];
const ok: StartAnswer = {engines, agents, repo: 'u/a', default_agent: 0, base_branch: 'main', error: ''};

function box() {
  const repos = [{id: 1, name: 'u/a', link: '/u/a', branch: 'main'}, {id: 2, name: 'u/b', link: '/u/b', branch: 'trunk'}];
  document.body.innerHTML = `<div id="agents-home-composer" data-live-keep data-repos='${JSON.stringify(repos)}'>
    <form class="agent-task-form" data-action="/u/a/agents" data-task-url="#a-" data-texts='${JSON.stringify(texts)}' data-start="null">
      <div class="agent-composer">
      <div class="agent-uploads"></div>
      <textarea name="text" data-enter-sends></textarea>
      <button class="agent-attach tw-hidden" type="button"></button>
      <input class="agent-attach-input" type="file" multiple hidden>
      <input type="hidden" name="attachments" value="" autocomplete="off">
      <input type="hidden" name="base_branch" value="main">
      <div class="ui dropdown custom agents-home-repo"><input type="hidden" name="repo" value="1"><div class="text">u/a</div>
        <div class="menu"><div class="scrolling menu agents-home-repo-items"><div class="item" data-value="1">u/a</div><div class="item" data-value="2">u/b</div></div></div></div>
      <div class="ui dropdown custom agent-pick"><input type="hidden" name="agent" value=""><div class="text">Agent</div>
        <div class="menu agent-menu"><div class="divider agent-menu-end"></div><div class="item agent-menu-default tw-hidden" data-value="default"><span class="agent-menu-cb"></span><span class="agent-menu-default-text"></span></div><a class="item agent-menu-foot" data-value="manage" href="/user/settings/agents">Manage agents…</a></div></div>
      <div class="agent-seg agent-task-new-mode"><button class="active" type="button" data-mode="build">Work</button><button type="button" data-mode="plan">Plan</button></div>
      <input type="hidden" name="mode" value="build">
      </div>
      <button type="submit">Start task</button>
      <div class="agents-home-start-state tw-hidden"></div>
      <div class="agent-task-new-error tw-hidden"></div>
    </form></div>`;
  initRepoAgentTaskNew();
  const wrap = document.querySelector<HTMLElement>('#agents-home-composer')!;
  return {wrap, form: wrap.querySelector('form')!, composer: initHomeComposer(wrap)!};
}

afterEach(() => {
  vi.mocked(GET).mockReset();
  vi.mocked(POST).mockReset();
  document.body.replaceChildren();
});

test('only the latest pick applies, and nothing sends while a repo is read', async () => {
  const reads: Record<string, PromiseWithResolvers<Response>> = {};
  vi.mocked(GET).mockImplementation((url) => {
    reads[url] = Promise.withResolvers<Response>();
    return reads[url].promise;
  });
  const {form} = box();
  form.querySelector('textarea')!.value = 'Add a retry';
  form.requestSubmit(); // Enter while the first repo is read
  expect(POST).not.toHaveBeenCalled();
  $(form.querySelector('.agents-home-repo')!).dropdown('set selected', '2');
  expect(form.getAttribute('data-action')).toBe('/u/b/agents');
  expect(form.querySelector<HTMLInputElement>('input[name=base_branch]')!.value).toBe('trunk');
  reads['/u/b/agents/start'].resolve(Response.json({...ok, engines: [], error: 'no_host'}));
  await vi.waitFor(() => expect(form.querySelector('.agents-home-start-state')!.textContent).toContain('No host. Ask an admin.'));
  reads['/u/a/agents/start'].resolve(Response.json(ok)); // the first repo's answer, late
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(form.hasAttribute('data-blocked')).toBe(true);
  expect(form.querySelector('.agents-home-start-state')!.textContent).toContain('No host.');
});

test('a failed read offers a retry, and a repo gone from Home falls back to the first', async () => {
  vi.mocked(GET).mockResolvedValueOnce(new Response(null, {status: 500})).mockResolvedValue(Response.json(ok));
  const {wrap, form, composer} = box();
  await vi.waitFor(() => expect(form.querySelector('.agents-home-start-state button')).not.toBeNull());
  form.querySelector<HTMLButtonElement>('.agents-home-start-state button')!.click();
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  expect(form.querySelector<HTMLInputElement>('input[name=agent]')!.value).toBe('7');
  wrap.setAttribute('data-repos', JSON.stringify([{id: 2, name: 'u/b', link: '/u/b', branch: 'trunk', note: '1 running'}]));
  composer.reconcile();
  expect(form.getAttribute('data-action')).toBe('/u/b/agents');
  expect(form.querySelector('.agents-home-repo-items')!.textContent).toBe('u/b1 running');
});

test("a re-read that changes nothing keeps a lost send's key, so its retry acts once", async () => {
  vi.mocked(GET).mockImplementation(() => Promise.resolve(Response.json(ok)));
  vi.mocked(POST).mockResolvedValueOnce(new Response(null, {status: 502})).mockResolvedValue(Response.json({error: 'invalid'}, {status: 422}));
  const {form} = box();
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  form.querySelector('textarea')!.value = 'Add a retry';
  form.requestSubmit();
  await vi.waitFor(() => expect(form.hasAttribute('aria-busy')).toBe(false));
  vi.mocked(onUserEvent).mock.calls.at(-1)![1]({} as never); // a sign-in changed somewhere: the repo is read again
  await vi.waitFor(() => expect(GET).toHaveBeenCalledTimes(2));
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  form.requestSubmit();
  await vi.waitFor(() => expect(POST).toHaveBeenCalledTimes(2));
  const keys = vi.mocked(POST).mock.calls.map((c) => (c[1]!.headers as Record<string, string>)['Idempotency-Key']);
  expect(keys[1]).toBe(keys[0]);
});

test('a repo gone from Home stops its read, and one gone while a send is on its way gives way after it', async () => {
  const read = Promise.withResolvers<Response>();
  vi.mocked(GET).mockReturnValueOnce(read.promise).mockImplementation(() => Promise.resolve(Response.json(ok)));
  const {wrap, form, composer} = box();
  wrap.setAttribute('data-repos', '[]');
  composer.reconcile();
  read.resolve(Response.json(ok)); // the vanished repo's answer, late
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(form.hasAttribute('data-blocked')).toBe(true);

  wrap.setAttribute('data-repos', JSON.stringify([{id: 1, name: 'u/a', link: '/u/a', branch: 'main'}, {id: 2, name: 'u/b', link: '/u/b', branch: 'trunk'}]));
  composer.reconcile();
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  const sent = Promise.withResolvers<Response>();
  vi.mocked(POST).mockReturnValue(sent.promise);
  form.querySelector('textarea')!.value = 'Add a retry';
  form.requestSubmit();
  wrap.setAttribute('data-repos', JSON.stringify([{id: 2, name: 'u/b', link: '/u/b', branch: 'trunk'}]));
  composer.reconcile();
  expect(form.getAttribute('data-action')).toBe('/u/a/agents'); // the send keeps where it started
  sent.resolve(Response.json({error: 'forbidden'}, {status: 403}));
  await vi.waitFor(() => expect(form.getAttribute('data-action')).toBe('/u/b/agents'));
});

test('a repo moved or on a new default branch while a send is on its way is picked again after it', async () => {
  vi.mocked(GET).mockImplementation((url) => Promise.resolve(Response.json({...ok, base_branch: url.startsWith('/u/a2/') ? 'next' : 'main'})));
  const {wrap, form, composer} = box();
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  const sent = Promise.withResolvers<Response>();
  vi.mocked(POST).mockReturnValue(sent.promise);
  form.querySelector('textarea')!.value = 'Add a retry';
  form.requestSubmit();
  wrap.setAttribute('data-repos', JSON.stringify([{id: 1, name: 'u/a2', link: '/u/a2', branch: 'next'}]));
  composer.reconcile();
  expect(form.getAttribute('data-action')).toBe('/u/a/agents');
  sent.resolve(Response.json({error: 'forbidden'}, {status: 403}));
  await vi.waitFor(() => expect(form.getAttribute('data-action')).toBe('/u/a2/agents'));
  expect(form.getAttribute('data-task-url')).toBe('/u/a2/agents/');
  await vi.waitFor(() => expect(form.querySelector<HTMLInputElement>('input[name=base_branch]')!.value).toBe('next'));
});

test('the blocked texts link where the doer can fix them', () => {
  expect(blockedText(ok, texts)).toBeNull();
  expect(blockedText({...ok, error: 'no_host', link: '/u/a/settings/agents'}, texts)).toEqual({text: 'No host.', link: '/u/a/settings/agents', linkText: 'Set one up'});
  expect(blockedText({...ok, error: 'not_connected', link: '/user/settings/agents'}, texts)!.linkText).toBe('Connect one');
  expect(blockedText({...ok, error: 'no_own_host', link: '/user/settings/agents'}, texts)).toEqual({text: 'No own host.', link: '/user/settings/agents', linkText: 'Set it up'});
  expect(blockedText({...ok, error: 'not_mapped'}, texts)).toEqual({text: 'Not added.'});
});

test('the agent chip starts on the first agent signed in, keeps a pick on a re-read and sends it as a number', async () => {
  const renamed = {...ok, agents: agents.map((a) => (a.id === 9 ? {...a, name: 'Careful planner'} : a))};
  vi.mocked(GET).mockResolvedValueOnce(Response.json(ok)).mockImplementation(() => Promise.resolve(Response.json(renamed)));
  vi.mocked(POST).mockResolvedValue(Response.json({error: 'invalid'}, {status: 422}));
  const {form} = box();
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  const chip = form.querySelector<HTMLElement>('.agent-pick')!;
  expect(chip.querySelector('.text')!.textContent).toBe('CGo backenddefault model · high'); // the tile, the name and its hint, which CSS hides in the chip
  expect(Array.from(chip.querySelectorAll('.menu .header, .menu .item:not(.agent-menu-foot, .agent-menu-default)'), (el) => el.textContent)).toEqual(
    ['Claudesigned in', 'CGo backenddefault model · high', 'CPlannerdefault model', 'Codexnot signed in', 'XQuick fixesSign in to Codex']);
  expect(chip.querySelector('.item[data-value="3"]')!.classList.contains('disabled')).toBe(true);
  $(chip).dropdown('set selected', '9');
  vi.mocked(onUserEvent).mock.calls.at(-1)![1]({} as never);
  await vi.waitFor(() => expect(GET).toHaveBeenCalledTimes(2));
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  await vi.waitFor(() => expect(chip.querySelector('.text')!.textContent).toBe('CCareful plannerdefault model'));
  expect(form.querySelector<HTMLInputElement>('input[name=agent]')!.value).toBe('9');
  form.querySelector('textarea')!.value = 'Add a retry';
  form.requestSubmit();
  await vi.waitFor(() => expect(POST).toHaveBeenCalled());
  expect(vi.mocked(POST).mock.calls[0][1]!.data).toEqual({title: '', base_branch: 'main', text: 'Add a retry', mode: 'build', agent: 9, attachments: []});
});

test("the chip starts on the repo's default agent, whose tick takes the repo back to the first", async () => {
  vi.mocked(GET).mockImplementation(() => Promise.resolve(Response.json({...ok, default_agent: 9})));
  vi.mocked(POST).mockResolvedValue(Response.json({default_agent: 0}));
  const {form} = box();
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  const chip = form.querySelector<HTMLElement>('.agent-pick')!;
  const tick = chip.querySelector<HTMLElement>('.agent-menu-default')!;
  expect(form.querySelector<HTMLInputElement>('input[name=agent]')!.value).toBe('9');
  expect([tick.textContent, tick.getAttribute('aria-checked'), tick.classList.contains('tw-hidden')]).toEqual(['Default for u/a', 'true', false]);
  $(chip).dropdown('show');
  tick.click();
  await vi.waitFor(() => expect(tick.getAttribute('aria-checked')).toBe('false'));
  expect(vi.mocked(POST).mock.calls[0]).toEqual(['/u/a/agents/default', {data: {agent: 0}}]);
  expect(form.querySelector<HTMLInputElement>('input[name=agent]')!.value).toBe('9'); // the pick stays
});

test('with no agent to pick the chip still opens, on Manage agents… alone, and a send says why instead', async () => {
  vi.mocked(GET).mockImplementation(() => Promise.resolve(Response.json({...ok, agents: [agents[0]]}))); // on Codex, not signed in
  const {form} = box();
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  const chip = form.querySelector<HTMLElement>('.agent-pick')!;
  expect(chip.querySelector('.text')!.textContent).toBe('Agent');
  $(chip).dropdown('show');
  expect($(chip).dropdown('is visible')).toBe(true);
  form.querySelector('textarea')!.value = 'Add a retry';
  form.requestSubmit();
  expect(POST).not.toHaveBeenCalled();
  expect(form.querySelector('.agent-task-new-error')!.textContent).toBe('No agent. Manage agents…');
});

test('+ shows once the repo takes files, which follow a pick of another repo and stop a send where none are taken', async () => {
  const attach = {accept: '.png', max_files: 5};
  vi.mocked(GET).mockImplementation((url) => Promise.resolve(Response.json(url.startsWith('/u/a/') ? {...ok, attach} : ok)));
  vi.mocked(POST).mockImplementation((url) => Promise.resolve(url.endsWith('/remove') ? new Response(null, {status: 204}) : Response.json({uuid: `${url}#1`})));
  const {form} = box();
  const plus = form.querySelector<HTMLElement>('.agent-attach')!;
  await vi.waitFor(() => expect(plus.classList.contains('tw-hidden')).toBe(false));
  expect(form.querySelector<HTMLInputElement>('.agent-attach-input')!.accept).toBe('.png');
  const input = form.querySelector<HTMLInputElement>('.agent-attach-input')!;
  const files = new DataTransfer();
  files.items.add(new File(['x'], 'shot.png'));
  input.files = files.files;
  input.dispatchEvent(new Event('change'));
  const field = form.querySelector<HTMLInputElement>('input[name=attachments]')!;
  await vi.waitFor(() => expect(field.value).toBe('/u/a/agents/attachments#1'));

  $(form.querySelector('.agents-home-repo')!).dropdown('set selected', '2'); // u/b's host takes no files
  await vi.waitFor(() => expect(form.hasAttribute('data-blocked')).toBe(false));
  expect(plus.classList.contains('tw-hidden')).toBe(true);
  expect(vi.mocked(POST).mock.calls.map((c) => c[0])).toContain('/u/a/agents/attachments/%2Fu%2Fa%2Fagents%2Fattachments%231/remove');
  form.querySelector('textarea')!.value = 'Add a retry';
  form.requestSubmit();
  await vi.waitFor(() => expect(form.querySelector('.agent-task-new-error')!.textContent).toBe('No files here.'));
  expect(vi.mocked(POST).mock.calls.map((c) => c[0])).not.toContain('/u/b/agents');

  $(form.querySelector('.agents-home-repo')!).dropdown('set selected', '1'); // back where files are taken: uploaded there again
  await vi.waitFor(() => expect(field.value).toBe('/u/a/agents/attachments#1'));
  expect(vi.mocked(POST).mock.calls.filter((c) => c[0] === '/u/a/agents/attachments')).toHaveLength(2);
});

test("an upload on its way when the repo changes leaves its old repo, and the send takes the new repo's file and the switch's mode", async () => {
  vi.mocked(GET).mockImplementation(() => Promise.resolve(Response.json({...ok, attach: {accept: '', max_files: 5}})));
  const first = Promise.withResolvers<Response>();
  vi.mocked(POST).mockImplementation((url) => {
    if (url === '/u/a/agents/attachments') return first.promise;
    if (url.endsWith('/remove')) return Promise.resolve(new Response(null, {status: 204}));
    if (url === '/u/b/agents/attachments') return Promise.resolve(Response.json({uuid: 'b1'}));
    return Promise.resolve(Response.json({error: 'invalid'}, {status: 422}));
  });
  const {form} = box();
  await vi.waitFor(() => expect(form.hasAttribute('data-attach-url')).toBe(true));
  const input = form.querySelector<HTMLInputElement>('.agent-attach-input')!;
  const files = new DataTransfer();
  files.items.add(new File(['x'], 'shot.png'));
  input.files = files.files;
  input.dispatchEvent(new Event('change'));
  const field = form.querySelector<HTMLInputElement>('input[name=attachments]')!;
  $(form.querySelector('.agents-home-repo')!).dropdown('set selected', '2');
  expect(field.value).toBe('uploading:shot.png'); // still guarded while it moves
  first.resolve(Response.json({uuid: 'a1'})); // the old repo's upload lands late
  await vi.waitFor(() => expect(field.value).toBe('b1'));
  expect(vi.mocked(POST).mock.calls.map((c) => c[0])).toContain('/u/a/agents/attachments/a1/remove');
  form.querySelector<HTMLButtonElement>('[data-mode=plan]')!.click();
  form.querySelector('textarea')!.value = 'Add a retry';
  form.requestSubmit();
  await vi.waitFor(() => expect(vi.mocked(POST).mock.calls.some((c) => c[0] === '/u/b/agents')).toBe(true));
  expect(vi.mocked(POST).mock.calls.find((c) => c[0] === '/u/b/agents')![1]!.data).toMatchObject({mode: 'plan', base_branch: 'main', attachments: ['b1']});
});

test('an upload still on its way after a move away and back gives way to the new one', async () => {
  vi.mocked(GET).mockImplementation(() => Promise.resolve(Response.json({...ok, attach: {accept: '', max_files: 5}})));
  const first = Promise.withResolvers<Response>();
  let toA = 0;
  vi.mocked(POST).mockImplementation((url) => {
    if (url.endsWith('/remove')) return Promise.resolve(new Response(null, {status: 204}));
    if (url === '/u/a/agents/attachments') return ++toA === 1 ? first.promise : Promise.resolve(Response.json({uuid: 'a2'}));
    return new Promise<Response>(() => {}); // u/b's upload never lands
  });
  const {form} = box();
  await vi.waitFor(() => expect(form.hasAttribute('data-attach-url')).toBe(true));
  const input = form.querySelector<HTMLInputElement>('.agent-attach-input')!;
  const files = new DataTransfer();
  files.items.add(new File(['x'], 'shot.png'));
  input.files = files.files;
  input.dispatchEvent(new Event('change'));
  const field = form.querySelector<HTMLInputElement>('input[name=attachments]')!;
  $(form.querySelector('.agents-home-repo')!).dropdown('set selected', '2');
  await vi.waitFor(() => expect(form.getAttribute('data-attach-url')).toBe('/u/b/agents/attachments'));
  $(form.querySelector('.agents-home-repo')!).dropdown('set selected', '1');
  await vi.waitFor(() => expect(field.value).toBe('a2'));
  first.resolve(Response.json({uuid: 'a1'})); // the first upload to u/a lands last
  await vi.waitFor(() => expect(vi.mocked(POST).mock.calls.map((c) => c[0])).toContain('/u/a/agents/attachments/a1/remove'));
  expect(field.value).toBe('a2');
});
