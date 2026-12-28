import {hostSelectOptions, hostValue, openPublishModal, pipelineSelectOptions, pollState} from './repo-publish.ts';
import type {PublishState} from './repo-publish-card.ts';

const {pending, hooks} = vi.hoisted(() => ({
  pending: [] as Array<{url: string, data?: unknown, resolve: (r: Response) => void}>,
  hooks: {onHidden: () => {}},
}));
const ask = (url: string, data?: unknown) => new Promise<Response>((resolve) => {
  pending.push({url, data, resolve});
});
vi.mock('../modules/fetch.ts', async (importOriginal) => ({
  ...await importOriginal<Record<string, unknown>>(),
  GET: (url: string) => ask(url),
  POST: (url: string, opts?: {data?: unknown}) => ask(url, opts?.data),
}));
vi.mock('../modules/fomantic/base.ts', async (importOriginal) => ({
  ...await importOriginal<Record<string, unknown>>(),
  fomanticQuery: () => ({modal: (arg: unknown) => {
    if (arg && typeof arg === 'object') hooks.onHidden = (arg as {onHidden: () => void}).onHidden;
  }}),
}));
vi.mock('./comp/ConfirmModal.ts', async (importOriginal) => ({
  ...await importOriginal<Record<string, unknown>>(),
  confirmModal: vi.fn(),
}));

// take answers the oldest request whose URL holds part
function take(part: string, body: unknown) {
  const i = pending.findIndex((p) => p.url.includes(part));
  expect(i).toBeGreaterThanOrEqual(0);
  pending.splice(i, 1)[0].resolve(Response.json(body));
}

const radio = (name: string, value: string, checked = false) => `<input type="radio" name="${name}" value="${value}"${checked ? ' checked' : ''}>`;

beforeAll(() => {
  document.body.innerHTML = `
    <div id="repo-publish-modal" data-url="/o/r/settings/publish" data-texts='{"before_runs_as":"Runs as you, with your %s sign-in.","before_default_model":"%s · its default model","before_sign_in_first":"%s (sign in first)","before_no_engines":"none","before_no_pipelines":"no pipelines","before_pipeline_cant_run":"%s (can&#39;t run now)","signed_in_account":"Publishes with your %s sign-in, %s.","target_new":"New repository","target_new_gitlab":"New project","owner":"Owner","owner_gitlab":"User or group","owner_bitbucket":"Workspace","project_hint":"Pick a project","project_unread":"Type a key","target_push_unknown":"(may not push)"}'>
      <div class="repo-publish-title"></div>
      <form>
        <div class="repo-publish-loading"></div><div class="repo-publish-sign-in"><button class="repo-publish-recheck"></button></div>
        <div class="repo-publish-error"></div>
        <div class="repo-publish-form">
          <div class="repo-publish-where"><select class="repo-publish-host"></select><input class="repo-publish-owner"><input class="repo-publish-name"><datalist id="repo-publish-owners"></datalist></div>
          <div class="repo-publish-target"></div><div class="repo-publish-signed-in"></div>
          <div class="repo-publish-project-field tw-hidden"><input class="repo-publish-project"><datalist id="repo-publish-projects"></datalist><div class="repo-publish-project-help"></div></div>
          ${radio('private', 'true', true)}${radio('sync', 'default', true)}${radio('sync', 'all')}${radio('sync', 'manual')}
          ${radio('before_kind', 'nothing', true)}${radio('before_kind', 'agent')}${radio('before_kind', 'pipeline')}
          <div class="repo-publish-agent"><select class="repo-publish-model"></select><div class="repo-publish-engines-error"></div>
            <textarea class="repo-publish-prompt"></textarea>${radio('before_mode', 'check', true)}${radio('before_mode', 'commits')}
            <div class="repo-publish-commits-warning"></div><div class="repo-publish-runs-as"></div></div>
          <div class="repo-publish-pipeline"><select class="repo-publish-pipelines"></select><div class="repo-publish-pipelines-error"></div></div>
        </div>
      </form>
      <button class="repo-publish-submit"></button>
    </div>`;
});

const published: PublishState = {published: true, state: 'published', sync: 'default', before_push: {kind: 'nothing'}};

test('an engines answer for an earlier opening of the dialog is dropped', async () => {
  const first = openPublishModal('change', published);
  hooks.onHidden(); // closed before the answer came
  const second = openPublishModal('change', published);
  const [earlier, later] = pending.filter((p) => p.url.endsWith('/engines'));
  const pipelines = pending.filter((p) => p.url.endsWith('/pipelines'));
  pending.length = 0;
  later.resolve(Response.json([{name: 'claude', signed_in: true, models: [], efforts: []}]));
  for (const p of pipelines) p.resolve(Response.json([]));
  await second;
  earlier.resolve(Response.json([{name: 'codex', signed_in: true, models: [], efforts: []}]));
  await first;
  const options = Array.from(document.querySelectorAll<HTMLOptionElement>('.repo-publish-model option'), (o) => o.value);
  expect(options).toEqual(['claude\n']);
  expect(document.querySelector('.repo-publish-runs-as')!.textContent).toBe('Runs as you, with your Claude sign-in.');
});

test('a poll that started before a save never draws over it', async () => {
  const opening = openPublishModal('change', published);
  take('/engines', []);
  take('/pipelines', []);
  await opening;
  const seen: string[] = [];
  const poll = pollState('/o/r/settings/publish/state', (s) => {
    seen.push(s.state!);
  });
  document.querySelector<HTMLButtonElement>('.repo-publish-submit')!.click();
  take('/state', {...published, state: 'from before the save'});
  await poll;
  take('/change', {...published, state: 'queued'});
  await vi.waitFor(() => expect(document.querySelector('.repo-publish-submit')!.classList.contains('loading')).toBe(false));
  expect(seen).toEqual([]);
});

test('the pipelines answer for an earlier opening is dropped, and one that can\'t run can\'t be picked', async () => {
  const saved: PublishState = {...published, before_push: {kind: 'pipeline', pipeline: {id: 7, name: 'before', ci_repo: 'o/ci', file: 'before.yaml', url: ''}}};
  const first = openPublishModal('change', saved);
  hooks.onHidden();
  const second = openPublishModal('change', saved);
  const [earlier, later] = pending.filter((p) => p.url.endsWith('/pipelines'));
  const engines = pending.filter((p) => p.url.endsWith('/engines'));
  pending.length = 0;
  for (const p of engines) p.resolve(Response.json([]));
  later.resolve(Response.json([
    {id: 6, name: 'broken', ci_repo: 'o/ci', file: 'broken.yaml', url: '', problem: 'The pipeline broken.yaml can\'t be read'},
    {id: 7, name: 'before', ci_repo: 'o/ci', file: 'before.yaml', url: ''},
  ]));
  await second;
  earlier.resolve(Response.json([{id: 8, name: 'other', ci_repo: 'o/ci', file: 'other.yaml', url: ''}]));
  await first;
  const select = document.querySelector<HTMLSelectElement>('.repo-publish-pipelines')!;
  expect(Array.from(select.options, (o) => [o.value, o.text, o.disabled])).toEqual([['6', 'broken.yaml (can\'t run now)', true], ['7', 'before.yaml', false]]);
  expect(select.value).toBe('7');
  expect(document.querySelector<HTMLInputElement>('input[name="before_kind"]:checked')!.value).toBe('pipeline');
});

test('the saved pipeline stays offered when it can\'t run or is gone', () => {
  const texts = {before_pipeline_cant_run: '%s (can\'t run now)'};
  const broken = {id: 6, name: 'broken', ci_repo: 'o/ci', file: 'broken.yaml', url: '', problem: 'can\'t be read'};
  const gone = {id: 9, name: 'gone', ci_repo: '', file: 'gone.yaml', url: '', problem: 'The pipeline gone.yaml is gone'};
  const shown = (saved?: typeof broken) => pipelineSelectOptions([broken], saved, texts).map((o) => [o.value, o.disabled]);
  expect(shown()).toEqual([['6', true]]);
  expect(shown(broken)).toEqual([['6', false]]);
  expect(shown(gone)).toEqual([['6', true], ['9', false]]);
});

test('the hosts are offered by address, and an owners answer for a host left meanwhile is dropped', async () => {
  const github = {host: 'github', name: 'GitHub', address: 'github.com', login: 'octo'};
  const gitlab = {host: 'gitlab', base_url: 'https://git.example.com', name: 'GitLab', address: 'git.example.com', login: 'tj'};
  expect(hostSelectOptions([github, gitlab]).map((o) => [o.value, o.text])).toEqual([['github\n', 'GitHub'], ['gitlab\nhttps://git.example.com', 'GitLab · git.example.com']]);

  document.querySelector<HTMLInputElement>('.repo-publish-name')!.value = 'app';
  const opening = openPublishModal('publish');
  take('/engines', []);
  take('/pipelines', []);
  take('/options?host=&base_url=', {hosts: [github, gitlab], host: 'github', sign_in: 'account', login: 'octo', owners: ['octo']});
  await vi.waitFor(() => expect(pending.some((p) => p.url.includes('/target?host=github'))).toBe(true));
  const select = document.querySelector<HTMLSelectElement>('.repo-publish-host')!;
  const owner = document.querySelector<HTMLInputElement>('.repo-publish-owner')!;
  expect([select.value, owner.value]).toEqual([hostValue('github'), 'octo']);
  take('/target', {status: 'new', ok: true});
  await opening;

  select.value = hostValue('gitlab', 'https://git.example.com');
  select.dispatchEvent(new Event('change'));
  select.value = hostValue('github');
  select.dispatchEvent(new Event('change')); // back again before the GitLab answer came
  const [left, back] = pending.filter((p) => p.url.includes('/options?'));
  pending.length = 0;
  back.resolve(Response.json({hosts: [github, gitlab], host: 'github', sign_in: 'account', login: 'octo', owners: ['octo', 'octo-org']}));
  await vi.waitFor(() => expect(pending.some((p) => p.url.includes('/target?host=github&base_url=&owner=octo'))).toBe(true));
  left.resolve(Response.json({hosts: [github, gitlab], host: 'gitlab', base_url: 'https://git.example.com', sign_in: 'account', login: 'tj', owners: ['tj']}));
  await new Promise((r) => setTimeout(r, 0));
  expect([select.value, owner.value, document.querySelector('.repo-publish-signed-in')!.textContent]).toEqual([hostValue('github'), 'octo', 'Publishes with your GitHub sign-in, octo.']);
  expect(back.url).toContain('host=github');
  expect(left.url).toContain('base_url=https%3A%2F%2Fgit.example.com');
  pending.length = 0;
});

test('Publish again on a GitLab the admin isn\'t signed in to offers the hosts they are, in GitLab\'s words there', async () => {
  const github = {host: 'github', name: 'GitHub', address: 'github.com', login: 'octo'};
  const gitlab = {host: 'gitlab', base_url: 'https://git.example.com', name: 'GitLab', address: 'git.example.com', login: 'tj'};
  const opening = openPublishModal('again', {...published, state: 'paused', host: 'gitlab', base_url: 'https://git.example.com', owner: 'acme/web', name: 'app'});
  take('/engines', []);
  take('/pipelines', []);
  take('/options?host=gitlab', {hosts: [github], host: 'gitlab', base_url: 'https://git.example.com', sign_in: '', owners: []});
  await vi.waitFor(() => expect(pending.some((p) => p.url.includes('/options?'))).toBe(true));
  take('/options?', {hosts: [github, gitlab], host: 'github', sign_in: 'account', login: 'octo', owners: ['octo']});
  await vi.waitFor(() => expect(pending.some((p) => p.url.includes('/target?host=github'))).toBe(true));
  const select = document.querySelector<HTMLSelectElement>('.repo-publish-host')!;
  expect([select.value, document.querySelector<HTMLInputElement>('.repo-publish-owner')!.value]).toEqual([hostValue('github'), 'acme/web']);
  take('/target', {status: 'new', ok: true});
  await opening;

  select.value = hostValue('gitlab', 'https://git.example.com');
  select.dispatchEvent(new Event('change'));
  take('/options?host=gitlab', {hosts: [github, gitlab], host: 'gitlab', base_url: 'https://git.example.com', sign_in: 'account', login: 'tj', owners: ['tj', 'acme']});
  await vi.waitFor(() => expect(pending.some((p) => p.url.includes('/target?host=gitlab'))).toBe(true));
  take('/target', {status: 'new', ok: true});
  await vi.waitFor(() => expect(document.querySelector('.repo-publish-target')!.textContent).toBe('New project'));
  expect(document.querySelector<HTMLInputElement>('.repo-publish-owner')!.placeholder).toBe('User or group');
  pending.length = 0;
});

test('a new Bitbucket repository offers its workspace\'s projects, from the newest place check only', async () => {
  const bitbucket = {host: 'bitbucket', name: 'Bitbucket', address: 'bitbucket.org', login: 'tj'};
  const field = document.querySelector<HTMLElement>('.repo-publish-project-field')!;
  const owner = document.querySelector<HTMLInputElement>('.repo-publish-owner')!;
  const options = () => [...document.querySelectorAll<HTMLOptionElement>('#repo-publish-projects option')].map((o) => o.value);
  owner.value = ''; // the test before left its owner
  const opening = openPublishModal('publish');
  take('/engines', []);
  take('/pipelines', []);
  take('/options?', {hosts: [bitbucket], host: 'bitbucket', sign_in: 'account', login: 'tj', owners: ['acme', 'tj']});
  await vi.waitFor(() => expect(pending.some((p) => p.url.includes('/target?host=bitbucket&base_url=&owner=acme'))).toBe(true));
  expect(owner.placeholder).toBe('Workspace');
  take('/target', {status: 'new', ok: true, projects: [{key: 'WEB', name: 'Web'}, {key: 'OPS', name: 'Ops'}], projects_unread: false});
  await opening;
  await vi.waitFor(() => expect(field.classList.contains('tw-hidden')).toBe(false));
  expect([options(), document.querySelector('.repo-publish-project-help')!.textContent]).toEqual([['WEB', 'OPS'], 'Pick a project']);
  const project = document.querySelector<HTMLInputElement>('.repo-publish-project')!;
  project.value = 'WEB';

  owner.value = 'locked';
  owner.dispatchEvent(new Event('input'));
  expect([field.classList.contains('tw-hidden'), project.value]).toEqual([true, '']); // another place: its project is picked again
  await vi.waitFor(() => expect(pending.some((p) => p.url.includes('owner=locked'))).toBe(true));
  const stale = pending.splice(pending.findIndex((p) => p.url.includes('owner=locked')), 1)[0];
  owner.value = 'tj';
  owner.dispatchEvent(new Event('input'));
  await vi.waitFor(() => expect(pending.some((p) => p.url.includes('owner=tj'))).toBe(true));
  take('owner=tj', {status: 'existing_empty', ok: true, push_unknown: true});
  stale.resolve(Response.json({status: 'new', ok: true, projects: [], projects_unread: true}));
  await vi.waitFor(() => expect(document.querySelector('.repo-publish-target')!.textContent).toContain('(may not push)'));
  await new Promise((r) => setTimeout(r, 0));
  expect([field.classList.contains('tw-hidden'), options()]).toEqual([true, []]); // an existing repository keeps its project
  pending.length = 0;
});

test('an agent saved to add commits opens with that choice, warns about protection, and saves it', async () => {
  const saved: PublishState = {...published, before_push: {kind: 'agent', engine: 'claude', prompt: 'Add notes', mode: 'commits'}};
  const opening = openPublishModal('change', saved);
  expect(document.querySelector<HTMLInputElement>('input[name="before_mode"]:checked')!.value).toBe('commits');
  take('/commits-warning?sync=default', {warning: "Branch protection doesn't let alice push to main"});
  take('/engines', [{name: 'claude', signed_in: true, models: [], efforts: []}]);
  take('/pipelines', []);
  await opening;
  const warning = document.querySelector<HTMLElement>('.repo-publish-commits-warning')!;
  await vi.waitFor(() => expect(warning.textContent).toBe("Branch protection doesn't let alice push to main"));
  const check = document.querySelector<HTMLInputElement>('input[name="before_mode"][value="check"]')!;
  check.checked = true;
  check.dispatchEvent(new Event('change'));
  expect(warning.textContent).toBe('');
  expect(pending.some((p) => p.url.includes('/commits-warning'))).toBe(false);
  const commits = document.querySelector<HTMLInputElement>('input[name="before_mode"][value="commits"]')!;
  commits.checked = true;
  commits.dispatchEvent(new Event('change'));
  take('/commits-warning', {warning: ''});
  document.querySelector<HTMLButtonElement>('.repo-publish-submit')!.click();
  const i = pending.findIndex((p) => p.url.endsWith('/change'));
  expect(i).toBeGreaterThanOrEqual(0);
  expect(String(pending[i].data)).toContain('before_mode=commits');
  take('/change', saved);
  await vi.waitFor(() => expect(document.querySelector('.repo-publish-submit')!.classList.contains('loading')).toBe(false));
});
