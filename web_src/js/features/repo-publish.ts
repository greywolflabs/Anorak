import {fomanticQuery} from '../modules/fomantic/base.ts';
import {GET, POST} from '../modules/fetch.ts';
import {registerGlobalInitFunc} from '../modules/observer.ts';
import {showErrorToast} from '../modules/toast.ts';
import {confirmModal} from './comp/ConfirmModal.ts';
import {ActivePageTimer, hideElem, showElem, toggleElem} from '../utils/dom.ts';
import {debounce} from '../utils/func.ts';
import {beforeText, fill, hostName, publishBusy, publishDotClass, publishShownState, renderPublishCard} from './repo-publish-card.ts';
import type {PublishAttempt, PublishBeforePush, PublishState} from './repo-publish-card.ts';
import {engineName} from './agents/agent-profiles.ts';
import type {ModelChoice} from './agents/model-choices.ts';

// Publishing a repository to GitHub, GitLab or Bitbucket (issue 1600, 1602, 1603): the
// header's Publish dialog, the On GitHub, GitLab or Bitbucket button and the Publish settings card, all kept live without a reload.

type PublishMode = 'publish' | 'again' | 'change';
type PublishHost = {host: string, base_url?: string, name: string, address: string, login: string};
type PublishOwners = {hosts: PublishHost[], host?: string, base_url?: string, sign_in: string, login?: string, owners: string[]};
type PublishTarget = {status: string, ok: boolean, reason?: string, message?: string, push_unknown?: boolean,
  projects?: {key: string, name: string}[], projects_unread?: boolean};
type BeforeEngine = {name: string, signed_in: boolean, models: ModelChoice[], efforts: string[]};
type BeforePipeline = {id: number, name: string, ci_repo: string, file: string, url: string, problem?: string};

// pipelineSelectOptions are the Before each push field's pipelines: one that can't run now can't be picked, and says why;
// the saved one stays offered even then, or when it is gone, so saving the rest never changes it.
export function pipelineSelectOptions(pipelines: BeforePipeline[], saved: BeforePipeline | undefined, texts: Record<string, string>): HTMLOptionElement[] {
  const offered = saved && pipelines.every((p) => p.id !== saved.id) ? [...pipelines, saved] : pipelines;
  return offered.map((p) => {
    const o = new Option(p.problem ? fill(texts.before_pipeline_cant_run, p.file) : p.file, String(p.id));
    o.disabled = Boolean(p.problem) && p.id !== saved?.id;
    if (p.problem) o.title = p.problem;
    return o;
  });
}

// hostValue is a host and its address as one select value; an address holds no newline
export const hostValue = (host: string, baseURL = '') => `${host}\n${baseURL}`;

// hostSelectOptions are the hosts the dialog can publish to: GitHub, then each GitLab by its address.
export function hostSelectOptions(hosts: PublishHost[]): HTMLOptionElement[] {
  return hosts.map((h) => new Option(h.host === 'github' ? h.name : `${h.name} · ${h.address}`, hostValue(h.host, h.base_url)));
}

// modelValue is an engine and one of its models ('' for its default) as one select value; an engine name holds no newline
const modelValue = (engine: string, model: string) => `${engine}\n${model}`;

// modelSelectOptions are the agent's model choices, an engine's own models under it, greyed out where the person isn't
// signed in; the saved choice stays offered when the host no longer lists it, so saving the rest never changes it.
export function modelSelectOptions(engines: BeforeEngine[], saved: PublishBeforePush | undefined, texts: Record<string, string>): HTMLElement[] {
  const groups: HTMLElement[] = [];
  const savedValue = saved?.kind === 'agent' ? modelValue(saved.engine!, saved.model ?? '') : '';
  let found = false;
  for (const e of engines) {
    const group = document.createElement('optgroup');
    const name = engineName(e.name);
    group.label = e.signed_in ? name : fill(texts.before_sign_in_first, name);
    const def = e.models.find((m) => m.default);
    const choices = [{value: modelValue(e.name, ''), label: fill(texts.before_default_model, def ? `${name} · ${def.name || def.id}` : name)},
      ...e.models.map((m) => ({value: modelValue(e.name, m.id), label: `${name} · ${m.name || m.id}`}))];
    for (const c of choices) {
      const option = new Option(c.label, c.value);
      option.disabled = !e.signed_in && c.value !== savedValue;
      found ||= c.value === savedValue;
      group.append(option);
    }
    groups.push(group);
  }
  if (savedValue && !found) {
    const name = engineName(saved!.engine!);
    groups.push(new Option(saved!.model ? `${name} · ${saved!.model}` : fill(texts.before_default_model, name), savedValue));
  }
  return groups;
}

async function answer<T>(resp: Response): Promise<T> {
  const body = await resp.json();
  if (!resp.ok) throw new Error(body.message ?? body.error ?? resp.statusText);
  return body as T;
}

function formOf(values: Record<string, string | boolean | number>): URLSearchParams {
  const data = new URLSearchParams();
  for (const [k, v] of Object.entries(values)) data.set(k, String(v));
  return data;
}

// stateListeners hear every new state, so the card and the header's button stay the same.
const stateListeners: Array<(state: PublishState) => void> = [];

let stateVersion = 0; // a poll that started before the last announced state, or before a press, is older than it
let pressing = 0; // card presses and Change saves whose answer is awaited: polls wait for them
let overlapped = false; // presses overlapped, so the server may have run them in another order

function announce(state: PublishState) {
  stateVersion++;
  for (const listener of stateListeners) listener(state);
}

function pressStarted() {
  if (pressing) overlapped = true;
  pressing++;
  stateVersion++; // a poll already on its way answers from before the press
}

// pressEnded hands on the press's answer; once overlapping presses have all answered, it asks for the state as it is.
async function pressEnded(stateUrl: string, next: PublishState | null) {
  pressing--;
  if (next) announce(next);
  if (pressing || !overlapped) return;
  overlapped = false;
  await pollState(stateUrl, announce);
}

// pollState asks for the state and hands it on, unless a newer one was announced meanwhile.
export async function pollState(url: string, handle: (state: PublishState) => void) {
  if (pressing) return;
  const version = stateVersion;
  try {
    const state = await answer<PublishState>(await GET(url));
    if (version === stateVersion && !pressing) handle(state);
  } catch {} // the next tick asks again
}

let modalReady: ((mode: PublishMode, state?: PublishState) => Promise<void>) | null = null;

function setupModal(modal: HTMLElement) {
  const url = modal.getAttribute('data-url')!;
  const texts: Record<string, string> = JSON.parse(modal.getAttribute('data-texts')!);
  const form = modal.querySelector<HTMLFormElement>('form')!;
  const title = modal.querySelector<HTMLElement>('.repo-publish-title')!;
  const loading = modal.querySelector<HTMLElement>('.repo-publish-loading')!;
  const signIn = modal.querySelector<HTMLElement>('.repo-publish-sign-in')!;
  const errorBox = modal.querySelector<HTMLElement>('.repo-publish-error')!;
  const fields = modal.querySelector<HTMLElement>('.repo-publish-form')!;
  const hostSelect = modal.querySelector<HTMLSelectElement>('.repo-publish-host')!;
  const owner = modal.querySelector<HTMLInputElement>('.repo-publish-owner')!;
  const name = modal.querySelector<HTMLInputElement>('.repo-publish-name')!;
  const ownersList = modal.querySelector<HTMLDataListElement>('#repo-publish-owners')!;
  const projectField = modal.querySelector<HTMLElement>('.repo-publish-project-field')!;
  const project = modal.querySelector<HTMLInputElement>('.repo-publish-project')!;
  const projectsList = modal.querySelector<HTMLDataListElement>('#repo-publish-projects')!;
  const projectHelp = modal.querySelector<HTMLElement>('.repo-publish-project-help')!;
  const target = modal.querySelector<HTMLElement>('.repo-publish-target')!;
  const signedIn = modal.querySelector<HTMLElement>('.repo-publish-signed-in')!;
  const submit = modal.querySelector<HTMLButtonElement>('.repo-publish-submit')!;
  const agentFields = modal.querySelector<HTMLElement>('.repo-publish-agent')!;
  const modelSelect = modal.querySelector<HTMLSelectElement>('.repo-publish-model')!;
  const enginesError = modal.querySelector<HTMLElement>('.repo-publish-engines-error')!;
  const prompt = modal.querySelector<HTMLTextAreaElement>('.repo-publish-prompt')!;
  const runsAs = modal.querySelector<HTMLElement>('.repo-publish-runs-as')!;
  const commitsWarning = modal.querySelector<HTMLElement>('.repo-publish-commits-warning')!;
  const pipelineFields = modal.querySelector<HTMLElement>('.repo-publish-pipeline')!;
  const pipelineSelect = modal.querySelector<HTMLSelectElement>('.repo-publish-pipelines')!;
  const pipelinesError = modal.querySelector<HTMLElement>('.repo-publish-pipelines-error')!;
  let mode: PublishMode = 'publish';
  let saved: PublishBeforePush | undefined; // the choice the dialog opened with
  let targetOK = false;
  let checkSeq = 0;
  let ownersSeq = 0; // each owners request; an answer for an earlier host or opening is dropped
  const where = (): Record<string, string> => {
    const [host, baseURL] = hostSelect.value.split('\n');
    return {host: host ?? '', base_url: baseURL ?? ''};
  };

  let projectShown = false; // a new Bitbucket repository's project, from the newest place check only
  const showProject = (t?: PublishTarget) => {
    projectShown = Boolean(t?.ok && t.status === 'new' && where().host === 'bitbucket');
    projectsList.replaceChildren(...(projectShown ? t!.projects ?? [] : []).map((p) => new Option(p.name, p.key)));
    projectHelp.textContent = t?.projects_unread ? texts.project_unread : texts.project_hint;
    toggleElem(projectField, projectShown);
  };

  const showError = (msg: string) => {
    errorBox.textContent = msg;
    toggleElem(errorBox, Boolean(msg));
  };

  const checkTarget = async () => {
    if (mode === 'change') return; // a check left over from the Publish again dialog
    const seq = ++checkSeq;
    targetOK = false;
    submit.disabled = true;
    showProject();
    target.classList.remove('tw-text-red');
    if (!owner.value.trim() || !name.value.trim()) {
      target.textContent = '';
      return;
    }
    target.textContent = texts.target_checking;
    try {
      const params = new URLSearchParams({...where(), owner: owner.value.trim(), name: name.value.trim()});
      const t = await answer<PublishTarget>(await GET(`${url}/target?${params}`));
      if (seq !== checkSeq) return;
      targetOK = t.ok;
      const word = texts[`target_${t.status}_${params.get('host')}`]; // a host's own words, such as GitLab's project
      target.textContent = t.ok ? word ?? texts[`target_${t.status}`] ?? t.status : t.message ?? t.reason ?? '';
      if (t.ok && t.push_unknown) target.textContent += ` ${texts.target_push_unknown}`;
      target.classList.toggle('tw-text-red', !t.ok);
      showProject(t);
    } catch (e) {
      if (seq !== checkSeq) return;
      target.textContent = (e as Error).message;
      target.classList.add('tw-text-red');
    }
    submit.disabled = !targetOK;
  };
  const checkTargetSoon = debounce(checkTarget, 400);
  const targetEdited = () => { // the last answer was for another place: Publish waits for the new one
    checkSeq++;
    targetOK = false;
    submit.disabled = true;
    project.value = ''; // a project belongs to the place it was picked for
    showProject();
    target.classList.remove('tw-text-red');
    target.textContent = texts.target_checking;
    checkTargetSoon();
  };
  owner.addEventListener('input', targetEdited);
  name.addEventListener('input', targetEdited);

  const beforeKind = () => form.querySelector<HTMLInputElement>('input[name="before_kind"]:checked')!.value;
  const beforeMode = () => form.querySelector<HTMLInputElement>('input[name="before_mode"]:checked')!.value;
  const me = modal.getAttribute('data-me')!;
  const showRunsAs = () => {
    const engine = modelSelect.value.split('\n')[0];
    const kept = saved?.kind === 'agent' && saved.runs_as && saved.runs_as !== me &&
      modelSelect.value === modelValue(saved.engine!, saved.model ?? '') && prompt.value.trim() === saved.prompt;
    if (!engine) runsAs.textContent = '';
    else runsAs.textContent = kept ? fill(texts.before_runs_as_kept, saved!.runs_as!, engineName(engine)) : fill(texts.before_runs_as, engineName(engine));
  };
  let opened = 0; // each opening of the dialog; an answer for an earlier one is dropped
  let warningSeq = 0; // each change of the choice; an answer for an earlier one is dropped
  // loadCommitsWarning says when branch protection may hold the agent's commits, for the branches it would publish
  const loadCommitsWarning = async () => {
    const mine = opened, seq = ++warningSeq;
    commitsWarning.textContent = '';
    hideElem(commitsWarning);
    if (beforeKind() !== 'agent' || beforeMode() !== 'commits') return;
    const sync = form.querySelector<HTMLInputElement>('input[name="sync"]:checked')!.value;
    try {
      const w = await answer<{warning: string}>(await GET(`${url}/commits-warning?${new URLSearchParams({sync})}`));
      if (mine !== opened || seq !== warningSeq) return;
      commitsWarning.textContent = w.warning;
    } catch (e) {
      if (mine !== opened || seq !== warningSeq) return;
      commitsWarning.textContent = (e as Error).message;
    }
    toggleElem(commitsWarning, Boolean(commitsWarning.textContent));
  };
  const showAgentFields = () => {
    const agent = beforeKind() === 'agent';
    const pipeline = beforeKind() === 'pipeline';
    toggleElem(agentFields, agent);
    prompt.required = agent;
    modelSelect.required = agent;
    toggleElem(pipelineFields, pipeline);
    pipelineSelect.required = pipeline;
    loadCommitsWarning();
  };
  for (const radio of form.querySelectorAll('input[name="before_kind"], input[name="before_mode"], input[name="sync"]')) radio.addEventListener('change', showAgentFields);
  modelSelect.addEventListener('change', showRunsAs);
  prompt.addEventListener('input', showRunsAs);

  // beforeFields are the Before each push field as the form posts it; the saved effort stays with its own model
  const beforeFields = (): Record<string, string> => {
    if (beforeKind() === 'pipeline') return {before_kind: 'pipeline', before_trigger: pipelineSelect.value};
    if (beforeKind() !== 'agent') return {before_kind: 'nothing'};
    const [engine, model] = modelSelect.value.split('\n');
    const effort = saved?.kind === 'agent' && saved.engine === engine && (saved.model ?? '') === model ? saved.effort ?? '' : '';
    return {before_kind: 'agent', before_engine: engine, before_model: model, before_effort: effort, before_prompt: prompt.value, before_mode: beforeMode()};
  };

  const loadEngines = async () => {
    const mine = opened;
    enginesError.textContent = '';
    hideElem(enginesError);
    modelSelect.replaceChildren(...modelSelectOptions([], saved, texts));
    modelSelect.disabled = true;
    try {
      const engines = await answer<BeforeEngine[]>(await GET(`${url}/engines`));
      if (mine !== opened) return;
      modelSelect.replaceChildren(...modelSelectOptions(engines, saved, texts));
      if (saved?.kind === 'agent') {
        modelSelect.value = modelValue(saved.engine!, saved.model ?? '');
      } else {
        const first = engines.find((e) => e.signed_in);
        if (first) modelSelect.value = modelValue(first.name, '');
      }
      if (!engines.length) {
        enginesError.textContent = texts.before_no_engines;
        showElem(enginesError);
      }
    } catch (e) {
      if (mine !== opened) return;
      modelSelect.replaceChildren(...modelSelectOptions([], saved, texts));
      enginesError.textContent = (e as Error).message;
      showElem(enginesError);
    }
    modelSelect.disabled = false;
    showRunsAs();
  };
  const loadPipelines = async () => {
    const mine = opened;
    hideElem(pipelinesError);
    pipelineSelect.replaceChildren();
    pipelineSelect.disabled = true;
    let list: BeforePipeline[] = [];
    try {
      list = await answer<BeforePipeline[]>(await GET(`${url}/pipelines`));
      if (mine !== opened) return;
      pipelinesError.classList.remove('tw-text-red');
      pipelinesError.textContent = list.length ? '' : texts.before_no_pipelines;
    } catch (e) {
      if (mine !== opened) return;
      pipelinesError.classList.add('tw-text-red');
      pipelinesError.textContent = (e as Error).message;
    }
    const savedPipeline = saved?.kind === 'pipeline' ? saved.pipeline : undefined;
    pipelineSelect.replaceChildren(...pipelineSelectOptions(list, savedPipeline, texts));
    const pick = savedPipeline ?? list.find((p) => !p.problem);
    pipelineSelect.value = pick ? String(pick.id) : '';
    toggleElem(pipelinesError, Boolean(pipelinesError.textContent));
    pipelineSelect.disabled = !pipelineSelect.options.length;
  };
  let asked: Record<string, string> = {}; // the host the last owners request was for, which Check again asks again
  const loadOwners = async (wanted: Record<string, string> = where()) => {
    asked = wanted;
    const mine = opened, seq = ++ownersSeq;
    const current = () => mine === opened && seq === ownersSeq;
    showElem(loading);
    hideElem([signIn, fields]);
    showError('');
    submit.disabled = true;
    try {
      const o = await answer<PublishOwners>(await GET(`${url}/options?${new URLSearchParams(wanted)}`));
      if (!current()) return;
      if (!o.sign_in && o.hosts.length && wanted.host) { // not signed in there any more: another host can still take it
        await loadOwners({});
        return;
      }
      hostSelect.replaceChildren(...hostSelectOptions(o.hosts));
      hostSelect.value = hostValue(o.host ?? '', o.base_url ?? '');
      owner.placeholder = texts[`owner_${o.host}`] ?? texts.owner;
      owner.setAttribute('aria-label', owner.placeholder);
      if (!o.sign_in) {
        showElem(signIn);
        return;
      }
      ownersList.replaceChildren(...o.owners.map((login) => new Option(login, login)));
      if (!owner.value) owner.value = o.owners[0] ?? '';
      if (o.sign_in === 'repository' && !o.login) {
        signedIn.textContent = texts.signed_in_app;
      } else if (o.sign_in === 'repository') {
        signedIn.textContent = fill(texts.signed_in_repository, o.login!);
      } else {
        const h = o.hosts.find((x) => x.host === o.host && (x.base_url ?? '') === (o.base_url ?? ''));
        signedIn.textContent = fill(texts.signed_in_account, h?.name ?? '', o.login ?? '');
      }
      showElem(fields);
      await checkTarget();
    } catch (e) {
      if (current()) showError((e as Error).message);
    } finally {
      if (current()) hideElem(loading);
    }
  };
  modal.querySelector('.repo-publish-recheck')!.addEventListener('click', () => loadOwners(asked));
  hostSelect.addEventListener('change', () => { // another host has its own owners: the place is checked again there
    owner.value = '';
    checkSeq++;
    checkTargetSoon.cancel();
    target.textContent = '';
    project.value = '';
    showProject();
    loadOwners();
  });

  let saving = false; // one save at a time
  submit.addEventListener('click', async () => {
    if (saving || !form.reportValidity() || (mode !== 'change' && !targetOK)) return;
    const sync = form.querySelector<HTMLInputElement>('input[name="sync"]:checked')!.value;
    const before = beforeFields();
    const mine = opened;
    const changing = mode === 'change';
    saving = true;
    submit.classList.add('loading');
    if (changing) pressStarted(); // like a card press
    let next: PublishState | null = null;
    try {
      if (changing) {
        next = await answer<PublishState>(await POST(`${url}/change`, {data: formOf({sync, ...before})}));
        return;
      }
      const isPrivate = form.querySelector<HTMLInputElement>('input[name="private"]:checked')!.value;
      const into: Record<string, string> = projectShown && project.value.trim() ? {project: project.value.trim()} : {};
      await answer<PublishState>(await POST(url, {data: formOf({...where(), owner: owner.value.trim(), name: name.value.trim(), private: isPrivate, sync, ...into, ...before})}));
      if (mine === opened) window.location.assign(url); // the Publish settings page shows the push as it goes
    } catch (e) {
      if (mine === opened) showError((e as Error).message);
    } finally {
      saving = false;
      submit.classList.remove('loading');
      if (changing) {
        if (next && mine === opened) fomanticQuery(modal).modal('hide');
        await pressEnded(`${url}/state`, next); // the server's answer is the newest state, also when the dialog was closed meanwhile
      }
    }
  });

  fomanticQuery(modal).modal({
    onHidden: () => { // answers for a closed dialog are dropped too
      opened++;
      checkSeq++;
      ownersSeq++;
      checkTargetSoon.cancel();
    },
  });

  modalReady = async (newMode: PublishMode, state?: PublishState) => {
    checkTargetSoon.cancel(); // checks for the dialog as it was answer nothing now
    checkSeq++;
    opened++;
    mode = newMode;
    project.value = '';
    showProject();
    const changing = mode === 'change';
    title.textContent = changing ? texts.change_title : texts.dialog_title;
    submit.textContent = changing ? texts.save : texts.publish;
    toggleElem(modal.querySelectorAll('.repo-publish-where'), !changing);
    for (const input of modal.querySelectorAll<HTMLInputElement>('.repo-publish-where input')) input.disabled = changing; // Change sends only how it keeps up to date
    if (state?.sync) form.querySelector<HTMLInputElement>(`input[name="sync"][value="${CSS.escape(state.sync)}"]`)!.checked = true;
    let wanted = where();
    if (mode === 'again' && state) {
      owner.value = state.owner!;
      name.value = state.name!;
      wanted = {host: state.host ?? '', base_url: state.base_url ?? ''};
    }
    saved = state?.before_push;
    const kind = saved?.kind === 'agent' || saved?.kind === 'pipeline' ? saved.kind : 'nothing';
    form.querySelector<HTMLInputElement>(`input[name="before_kind"][value="${CSS.escape(kind)}"]`)!.checked = true;
    prompt.value = saved?.prompt ?? '';
    const savedMode = saved?.kind === 'agent' && saved.mode === 'commits' ? 'commits' : 'check';
    form.querySelector<HTMLInputElement>(`input[name="before_mode"][value="${CSS.escape(savedMode)}"]`)!.checked = true;
    showAgentFields();
    fomanticQuery(modal).modal('show');
    const lists = Promise.all([loadEngines(), loadPipelines()]);
    if (changing) {
      hideElem([loading, signIn]);
      showError('');
      showElem(fields);
      submit.disabled = false;
      await lists;
      return;
    }
    await Promise.all([lists, loadOwners(wanted)]);
  };
}

export async function openPublishModal(mode: PublishMode, state?: PublishState) {
  if (!modalReady) {
    const modal = document.querySelector<HTMLElement>('#repo-publish-modal');
    if (!modal) return;
    setupModal(modal);
  }
  await modalReady!(mode, state);
}

function initPublishCard(card: HTMLElement) {
  const url = card.getAttribute('data-url')!;
  const opts = {
    texts: JSON.parse(card.getAttribute('data-texts')!),
    me: card.getAttribute('data-me')!,
    defaultBranch: card.getAttribute('data-default-branch')!,
    settingsUrl: url.replace(/\/publish$/, ''),
  };
  let state: PublishState = JSON.parse(card.getAttribute('data-state')!);
  let busy = ''; // the branch whose Bring them in runs, or '-' for another press: one press at a time
  const draw = (next: PublishState) => {
    state = next;
    if (!state.published) {
      window.location.reload(); // stopped: the page offers Publish again
      return;
    }
    card.innerHTML = renderPublishCard(state, opts, busy);
  };
  draw(state);

  // every 3 s while it works, every 10 s otherwise, only while the page is visible
  const timer = new ActivePageTimer({
    interval: () => (publishBusy(state) ? 3000 : 10000),
    callback: () => pollState(`${url}/state`, announce),
  });
  timer.start();
  stateListeners.push((next) => {
    draw(next);
    timer.clear(); // a button press can start a push: ask again at the busy pace
    timer.start();
  });

  const post = async (path: string, values: Record<string, string | boolean | number> = {}, what = '-') => {
    busy = what;
    pressStarted();
    draw(state);
    let next: PublishState | null = null;
    try {
      next = await answer<PublishState>(await POST(`${url}/${path}`, {data: formOf(values)}));
    } catch (e) {
      showErrorToast((e as Error).message);
    }
    busy = '';
    if (!next) draw(state);
    await pressEnded(`${url}/state`, next);
    if (!next) await pollState(`${url}/state`, announce); // what changed meanwhile, if anything did
  };

  card.addEventListener('click', async (e) => {
    const btn = (e.target as Element).closest<HTMLButtonElement>('button[data-action]');
    if (!btn || busy) return;
    const action = btn.getAttribute('data-action');
    if (action === 'push') {
      await post('push');
    } else if (action === 'push-without-check') {
      if (await confirmModal({content: fill(opts.texts.push_without_check_confirm, hostName(state)), confirmButtonColor: 'primary'})) await post('push', {skip_check: true});
    } else if (action === 'change') {
      await openPublishModal('change', state);
    } else if (action === 'bring-in') {
      const branch = btn.getAttribute('data-branch')!;
      await post('bring-in', {branch, theirs: btn.getAttribute('data-theirs')!}, branch);
    } else if (action === 'take-over') {
      await post('take-over');
    } else if (action === 'run-as-me') {
      await post('before-push/take-over');
    } else if (action === 'skip' || action === 'push-anyway' || action === 'check-again') {
      const ref = btn.getAttribute('data-ref')!, attempt = btn.getAttribute('data-attempt')!;
      const shown = (a: PublishAttempt) => a.ref === ref && a.attempt === attempt;
      if (action !== 'check-again') {
        const a = state.attempts!.find(shown)!;
        if (!await confirmModal({content: fill(beforeText(state, opts.texts, action === 'skip' ? 'skip_confirm' : 'push_anyway_confirm'), a.name, hostName(state)), confirmButtonColor: 'primary'})) return;
        if (busy || !state.attempts?.some((x) => shown(x) && x.state === a.state)) return; // it moved on while the question was open
      }
      await post(action, {ref, attempt});
    } else if (action === 'publish-again') {
      await openPublishModal('again', state);
    } else if (action === 'stop') {
      const where = `${state.address ?? 'github.com'}/${state.owner}/${state.name}`;
      if (await confirmModal({content: fill(opts.texts.stop_confirm, where), confirmButtonColor: 'red'})) await post('stop');
    } else if (action === 'not-secret') {
      const f = state.findings![Number(btn.getAttribute('data-index'))];
      await post('not-secret', {rule: f.rule, path: f.path, line: f.line, commit: f.commit});
    }
  });
}

// The header's On GitHub, GitLab or Bitbucket button: its dot follows the state, asking again only while a push is under way.
function initPublishedButton(btn: HTMLElement) {
  const url = btn.getAttribute('data-state-url')!;
  const dot = btn.querySelector<HTMLElement>('.repo-publish-dot')!;
  let state: PublishState = {published: true, state: btn.getAttribute('data-state')!};
  const show = (next: PublishState) => {
    state = next;
    dot.className = `repo-publish-dot ${publishDotClass(publishShownState(state))}`;
  };
  stateListeners.push(show);
  if (document.querySelector('.repo-publish-card')) return; // the card's own updates reach it
  const timer = new ActivePageTimer({
    interval: () => (publishBusy(state) || state.state === 'getting_ready' ? 3000 : 0),
    callback: () => pollState(url, show),
  });
  timer.start();
}

export function initRepoPublish() {
  registerGlobalInitFunc('initRepoPublishOpen', (btn: HTMLElement) => {
    btn.addEventListener('click', () => openPublishModal('publish'));
  });
  registerGlobalInitFunc('initRepoPublishCard', initPublishCard);
  registerGlobalInitFunc('initRepoPublishedButton', initPublishedButton);
}
