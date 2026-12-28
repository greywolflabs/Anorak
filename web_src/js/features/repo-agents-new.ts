import {createApp, h, reactive} from 'vue';
import AgentComposerIssues from '../components/AgentComposerIssues.vue';
import AgentComposerRepos from '../components/AgentComposerRepos.vue';
import {POST} from '../modules/fetch.ts';
import {applyAreYouSure} from '../modules/are-you-sure.ts';
import {svg} from '../svg.ts';
import {autosize, createElementFromHTML, toggleElem} from '../utils/dom.ts';
import {newIdempotencyKey} from './agents/idempotency.ts';
import {sendsOnEnter} from './agents/enter-sends.ts';
import {takeComposer} from './agents/compose.ts';
import {promptSurface, upgradePrompt, type PromptSurface} from './agents/prompt-surface.ts';
import {languageSource} from './agents/language-source.ts';
import {pastedFiles, removeAttachment, uploadAttachment} from './agents/uploads.ts';
import {createIssues} from './agents/composer-issues.ts';

// the codes routers/web/repo/agents_tasks.go answers a refused create with, as the API does, by the text they show
const errorTexts: Record<string, string> = {
  not_connected: 'not_connected', no_server: 'no_server', no_host: 'no_host', no_own_host: 'no_own_host', not_mapped: 'not_mapped', invalid: 'invalid', too_large: 'too_large',
  forbidden: 'forbidden', not_eligible: 'forbidden', no_base: 'no_base', invalid_attachment: 'invalid_attachment',
  host_too_old: 'host_too_old', invalid_issue: 'issues_invalid',
  name_needed: 'repos_err_name_needed', name_changed: 'repos_err_name_changed', too_many: 'repos_err_too_many', exists: 'repos_err_exists',
  added_repo_private: 'repos_err_private', refused: 'repos_err_refused', project_mode: 'repos_blocked_project_mode', not_available: 'repos_blocked_not_available',
};

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

// the fields a create sends, with the attachments; agent is the picked agent's ID, a number the route takes or none
const textFields = ['title', 'base_branch', 'text', 'mode'];
const sentFields = [...textFields, 'agent', 'issues', 'repos', 'workspace_mode'];

// a create's body from the composer's fields
export function createBody(fields: FormData, attachments: string[]): Record<string, unknown> {
  const body: Record<string, unknown> = Object.fromEntries(textFields.map((name) => {
    const value = fields.get(name);
    return [name, typeof value === 'string' ? value.trim() : ''];
  }));
  const agent = Number(fields.get('agent'));
  if (agent > 0) body.agent = agent;
  body.attachments = attachments;
  const issuesValue = fields.get('issues');
  const issues = createIssues(typeof issuesValue === 'string' ? issuesValue : '');
  if (issues.length) body.issues = issues;
  const repos = fields.get('repos');
  if (typeof repos === 'string' && repos) body.repos = JSON.parse(repos);
  const where = fields.get('workspace_mode'); // a project's: Same files or Own branch
  if (typeof where === 'string' && where) body.workspace_mode = where;
  return body;
}

// a file attached to the instruction, uploaded as it's added to the attachments route of url
type Upload = {name: string, file: File, url: string, gen: number, uuid: string, state: 'uploading' | 'done' | 'failed' | 'waiting', chip: HTMLElement, settled: Promise<void>};

// a form's fields as a send would take them, to tell whether they changed since
function formState(form: HTMLFormElement): string {
  return new URLSearchParams(Array.from(new FormData(form), ([name, value]) => [name, typeof value === 'string' ? value : value.name])).toString();
}

export function initRepoAgentTaskNew() {
  for (const form of document.querySelectorAll<HTMLFormElement>('form.agent-task-form')) initTaskForm(form);
  takeComposer(); // the jump box's New task from another page, once the box's own listeners are there
}

// Home's composer, which starts a task and sends its instruction on Enter; a form marked
// data-blocked sends nothing, and one sending is aria-busy
function initTaskForm(form: HTMLFormElement) {
  const sendOnEnter = form.querySelector<HTMLTextAreaElement>('textarea[data-enter-sends]');
  const surface = sendOnEnter ? promptSurface(sendOnEnter) : null;
  if (sendOnEnter) {
    autosize(sendOnEnter);
    sendOnEnter.setSelectionRange(sendOnEnter.value.length, sendOnEnter.value.length); // typing goes after a prefill
    sendOnEnter.addEventListener('keydown', (e) => {
      if (!sendsOnEnter(e)) return;
      e.preventDefault();
      if (!e.repeat) form.requestSubmit(); // held down since the jump box put the cursor here, it sends nothing
    });
  }
  const errorBox = form.querySelector<HTMLElement>('.agent-task-new-error')!;
  const submit = form.querySelector<HTMLButtonElement>('button[type=submit]')!;
  const texts: Record<string, string> = JSON.parse(form.getAttribute('data-texts')!);
  let key = ''; // the same submission keeps its key across retries; any edit makes it a new one
  let sending = false;
  for (const type of ['input', 'change']) {
    form.addEventListener(type, (e) => { // a picker's filter sends nothing, so typing there keeps a retry's key
      if (e.target === form || sentFields.includes((e.target as HTMLInputElement).name)) key = '';
    });
  }
  window.addEventListener('pageshow', (e) => { // back from the task it started, the page as it was left
    if (!e.persisted) return;
    sending = false;
    key = '';
    form.removeAttribute('aria-busy');
    submit.classList.remove('loading', 'disabled');
  });

  // the first turn plans or builds, as the composer's switch does
  const modeInput = form.querySelector<HTMLInputElement>('input[name=mode]')!;
  for (const button of form.querySelectorAll<HTMLButtonElement>('.agent-task-new-mode [data-mode]')) {
    button.addEventListener('click', () => {
      if (sending || button.getAttribute('aria-disabled') === 'true') return; // the create on its way keeps the mode it asked for, and its key
      modeInput.value = button.getAttribute('data-mode')!;
      key = '';
      for (const other of form.querySelectorAll('.agent-task-new-mode [data-mode]')) {
        const on = other === button;
        other.classList.toggle('active', on);
        other.setAttribute('aria-pressed', String(on));
      }
    });
  }

  // a suggestion starts the instruction, to plan, and leaves sending it to the doer; they make way once one is typed.
  // Home's box swaps them per repo (agents-home-composer.ts)
  const suggestions = form.querySelector<HTMLElement>('.agent-start-suggestions');
  if (suggestions && surface) {
    surface.field.addEventListener('input', () => toggleElem(suggestions, !surface.value().trim() && suggestions.querySelector('[data-prompt]') !== null));
    suggestions.addEventListener('click', (e) => {
      const chip = (e.target as Element).closest<HTMLElement>('[data-prompt]');
      if (!chip || sending) return;
      surface.setValue(chip.getAttribute('data-prompt')!); // as typed: it grows to fit, and the send gets a new key
      form.querySelector<HTMLButtonElement>('.agent-task-new-mode [data-mode=plan]')!.click();
      surface.focus();
    });
  }

  const showText = (text: string) => {
    errorBox.replaceChildren(text);
    toggleElem(errorBox, true);
  };
  const showError = (code: string, connectUrl?: string) => {
    errorBox.replaceChildren(texts[errorTexts[code] ?? 'failed']);
    if ((code === 'not_connected' || code === 'no_server') && connectUrl) {
      const link = document.createElement('a');
      link.href = new URL(connectUrl, window.location.href).pathname; // the server's AppURL may name another host
      link.textContent = texts.connect;
      errorBox.append(' ', link);
    }
    toggleElem(errorBox, true);
  };

  const uploads = composerUploads(form, texts, showText, () => sending, surface);
  if (surface) {
    composerIssues(form, texts, surface);
    composerRepos(form, texts, surface);
    const codeButton = form.querySelector<HTMLButtonElement>('.agent-code');
    if (codeButton) {
      upgradePrompt(surface, {button: codeButton, onSend: () => form.requestSubmit(), languages: languageSource(form)});
      surface.field.addEventListener('input', () => surface.invalid(false));
    }
  }

  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    if (sending || form.hasAttribute('data-blocked')) return; // pressing Enter again while the first one is on its way
    if (surface?.editor() && !surface.value()) { // the hidden field's own check, which the browser can't show
      surface.invalid(true);
      showText(JSON.parse(form.querySelector('.agent-code')!.getAttribute('data-texts')!).empty);
      surface.focus();
      return;
    }
    const manage = form.querySelector<HTMLAnchorElement>('.agent-menu-foot');
    if (manage && !form.querySelector<HTMLInputElement>('input[name=agent]')!.value) { // the server would pick one the chip can't
      const link = document.createElement('a');
      link.href = manage.href;
      link.textContent = manage.textContent;
      errorBox.replaceChildren(texts.no_agent, ' ', link);
      toggleElem(errorBox, true);
      return;
    }
    sending = true;
    form.setAttribute('aria-busy', 'true');
    const action = form.getAttribute('data-action')!; // where the send started, whatever Home's repo picker does meanwhile
    const taskUrl = form.getAttribute('data-task-url')!;
    toggleElem(errorBox, false);
    submit.classList.add('loading', 'disabled');
    uploads.lock(true);
    let leaving = false;
    try {
      const sent = await uploads.settled(); // a send waits for its files
      if (!sent) return;
      key ||= newIdempotencyKey(); // taken once the files are up, as their UUIDs are part of the request
      const sentState = formState(form);
      const data = createBody(new FormData(form), sent.map((u) => u.uuid));
      const resp = await POST(action, {data, headers: {'Idempotency-Key': key}});
      if (resp.redirected) { // the session ended and the server sent the request to sign in
        form.dispatchEvent(new Event('keyup')); // nothing was sent: the leave prompt still guards the text
        window.location.assign(resp.url); // and who stays finds the composer ready again
        return;
      }
      let body: {index?: number, error?: string, connect_url?: string} = {};
      try {
        body = await resp.json();
      } catch {} // a refusal the web layer answered before the route, which carries no JSON
      if (resp.ok && typeof body.index === 'number') {
        const edited = formState(form) !== sentState;
        if (sent.length) uploads.forget(sent); // the task's now: a Back to this page mustn't send them again
        if (!edited) {
          leaving = true;
          form.dispatchEvent(new Event('agent-task-started'));
          applyAreYouSure(form); // what's there was sent: Enter's keyup, after the submit, mustn't mark it unsaved
        } else { // edited on the way: those edits weren't sent, and who stays to keep them can send again
          key = '';
          form.dispatchEvent(new Event('keyup'));
        }
        window.location.assign(`${taskUrl}${body.index}`);
        return;
      }
      if (resp.status < 500 && body.error !== 'in_progress') key = ''; // a definite answer: the next try is a new one
      showError(body.error ?? '', body.connect_url);
      form.dispatchEvent(new CustomEvent('agent-task-refused', {detail: body.error ?? ''}));
    } catch {
      showError('failed');
    } finally {
      if (!leaving) {
        sending = false;
        form.removeAttribute('aria-busy');
        submit.classList.remove('loading', 'disabled');
        uploads.lock(false);
        form.dispatchEvent(new Event('keyup')); // the submit cleared the leave prompt's mark, yet nothing was sent
      }
    }
  });
}

// the composer's linked issues, for the repo the form names (Home's box names the one picked) and locked while a send is
// on its way
function composerIssues(form: HTMLFormElement, texts: Record<string, string>, surface: PromptSurface) {
  const field = form.querySelector<HTMLInputElement>('input[name=issues]');
  const mount = form.querySelector<HTMLElement>('.agent-composer-issues');
  if (!field || !mount) return;
  const state = reactive({repoId: 0, repoName: '', busy: false});
  const sync = () => {
    state.repoId = Number(form.getAttribute('data-repo-id')) || 0;
    state.repoName = form.getAttribute('data-repo') ?? '';
    state.busy = form.hasAttribute('aria-busy');
  };
  sync();
  new MutationObserver(sync).observe(form, {attributes: true, attributeFilter: ['data-repo-id', 'data-repo', 'aria-busy']});
  createApp({
    render: () => h(AgentComposerIssues, {
      field, texts, surface,
      buttonSlot: form.querySelector<HTMLElement>('.agent-composer-issue-slot')!, ...state,
      onChange: (value: string) => {
        field.value = value;
        field.dispatchEvent(new Event('change', {bubbles: true})); // a new send with a new key, and the leave prompt
      },
    }),
  }).mount(mount);
}

// the repos the task changes besides the form's, for the repo the form names, and locked while a send is on its way
function composerRepos(form: HTMLFormElement, texts: Record<string, string>, surface: PromptSurface) {
  const field = form.querySelector<HTMLInputElement>('input[name=repos]');
  const chipSlot = form.querySelector<HTMLElement>('.agent-composer-repo-slot');
  const notesSlot = form.querySelector<HTMLElement>('.agent-repo-notes');
  if (!field || !chipSlot || !notesSlot) return;
  const state = reactive({repoId: 0, repoName: '', busy: false});
  const sync = () => {
    state.repoId = Number(form.getAttribute('data-repo-id')) || 0;
    state.repoName = form.getAttribute('data-repo') ?? '';
    state.busy = form.hasAttribute('aria-busy');
  };
  sync();
  new MutationObserver(sync).observe(form, {attributes: true, attributeFilter: ['data-repo-id', 'data-repo', 'aria-busy']});
  const mount = document.createElement('span');
  mount.hidden = true; // what it draws goes to its slots
  form.append(mount);
  createApp({
    render: () => h(AgentComposerRepos, {
      texts, surface, issuesField: form.querySelector<HTMLInputElement>('input[name=issues]')!,
      chipSlot, notesSlot, ...state,
      onChange: (value: string) => {
        field.value = value;
        field.dispatchEvent(new Event('change', {bubbles: true})); // a new send with a new key, and the leave prompt
      },
    }),
  }).mount(mount);
}

// the composer's attachments, uploaded as they're added to the attachments route the form names, their UUIDs in one
// field that the leave prompt and a send's key follow. Home's box names the picked repo's route, or none while that
// repo's host can't take files: the files follow it, uploaded again to the new one.
function composerUploads(form: HTMLFormElement, texts: Record<string, string>, showText: (text: string) => void, sending: () => boolean, surface: PromptSurface | null) {
  const field = form.querySelector<HTMLInputElement>('input[name=attachments]');
  const chips = form.querySelector<HTMLElement>('.agent-uploads');
  const attachUrl = () => form.getAttribute('data-attach-url') ?? '';
  let uploads: Upload[] = [];
  const sync = () => { // a file still on its way counts too, so leaving the page asks first
    field!.value = uploads.filter((u) => u.state !== 'failed').map((u) => u.uuid || `uploading:${u.name}`).join(',');
    form.dispatchEvent(new Event('change'));
  };
  const forget = (gone: Upload[]) => {
    uploads = uploads.filter((u) => !gone.includes(u));
    for (const u of gone) u.chip.remove();
    sync();
  };
  const icon = (u: Upload, name: 'octicon-sync' | 'octicon-paperclip') => {
    u.chip.querySelector('svg')!.replaceWith(createElementFromHTML(name === 'octicon-sync' ? svg(name, 14, 'rotate-clockwise') : svg(name, 14)));
  };

  const upload = async (u: Upload) => {
    const url = u.url;
    const gen = ++u.gen; // only the latest upload counts, also after a move away and back to the same repo
    u.state = 'uploading';
    u.chip.classList.remove('agent-upload-failed');
    icon(u, 'octicon-sync');
    try {
      const uuid = await uploadAttachment(url, u.file);
      if (u.gen !== gen || !uploads.includes(u)) { // its chip was removed, or the box moved, while it uploaded
        await removeAttachment(url, uuid);
        return;
      }
      u.uuid = uuid;
      u.state = 'done';
    } catch {
      if (u.gen !== gen) return;
      u.state = 'failed';
      u.chip.classList.add('agent-upload-failed');
      if (uploads.includes(u)) showText(format(texts.attach_failed, u.name));
    } finally {
      if (u.gen === gen) {
        icon(u, 'octicon-paperclip');
        if (uploads.includes(u)) sync(); // one removed changes nothing a send on its way took, nor its key
      }
    }
  };
  const wait = (u: Upload) => { // the box's repo can't take files, or isn't read yet
    u.gen++;
    u.state = 'waiting';
    u.chip.classList.add('agent-upload-failed');
    icon(u, 'octicon-paperclip');
    u.settled = Promise.resolve();
  };
  const add = (files: File[]) => {
    if (sending() || !attachUrl()) return; // what's on its way keeps the files it asked for
    for (const file of files) {
      if (uploads.filter((u) => u.state !== 'failed').length >= Number(form.getAttribute('data-max-files'))) {
        showText(format(texts.attach_too_many, Number(form.getAttribute('data-max-files'))));
        break;
      }
      const chip = createElementFromHTML<HTMLElement>(`<span class="agent-upload">${svg('octicon-sync', 14, 'rotate-clockwise')}<span class="gt-ellipsis"></span><button class="agent-upload-remove" type="button">${svg('octicon-x', 12)}</button></span>`);
      chip.querySelector('.gt-ellipsis')!.textContent = file.name;
      const remove = chip.querySelector('button')!;
      remove.setAttribute('aria-label', format(texts.attach_remove, file.name));
      const u: Upload = {name: file.name, file, url: attachUrl(), gen: 0, uuid: '', state: 'uploading', chip, settled: Promise.resolve()};
      remove.addEventListener('click', () => {
        forget([u]);
        if (u.uuid) removeAttachment(u.url, u.uuid);
      });
      uploads.push(u);
      chips!.append(chip);
      u.settled = upload(u);
    }
    sync();
  };

  if (field && chips) {
    const input = form.querySelector<HTMLInputElement>('.agent-attach-input')!;
    form.querySelector('.agent-attach')!.addEventListener('click', () => {
      if (!sending() && attachUrl()) input.click();
    });
    input.addEventListener('change', () => {
      add(Array.from(input.files ?? []));
      input.value = '';
    });
    const composer = form.querySelector<HTMLElement>('.agent-composer')!;
    composer.addEventListener('paste', (e) => { // in the capture phase, before the code-box editor pastes the clipboard's text too
      if (!surface?.element().contains(e.target as Node)) return;
      const files = pastedFiles(e);
      if (!files.length || sending() || !attachUrl()) return;
      e.preventDefault();
      e.stopPropagation();
      add(files);
    }, {capture: true});
    const carriesFiles = (e: DragEvent) => Boolean(attachUrl() && e.dataTransfer?.types.includes('Files')); // text dropped in stays text
    composer.addEventListener('dragover', (e) => {
      if (carriesFiles(e)) e.preventDefault();
    });
    composer.addEventListener('drop', (e) => { // in the capture phase, before the editor inserts the file's contents
      if (!carriesFiles(e)) return;
      e.preventDefault();
      e.stopPropagation();
      add(Array.from(e.dataTransfer!.files));
    }, {capture: true});
    let target = attachUrl();
    new MutationObserver(() => {
      if (attachUrl() === target) return;
      target = attachUrl();
      for (const u of uploads) {
        if (u.uuid) removeAttachment(u.url, u.uuid); // an upload belongs to its repo, so a task elsewhere can't take it
        u.uuid = '';
        u.url = target;
        if (target) u.settled = upload(u);
        else wait(u);
      }
      if (uploads.length) sync();
    }).observe(form, {attributes: true, attributeFilter: ['data-attach-url']});
  }

  return {
    forget,
    lock(locked: boolean) {
      for (const button of chips?.querySelectorAll<HTMLButtonElement>('button') ?? []) button.disabled = locked;
    },
    // the files once every upload settled, or null with one failed or waiting, which its sender removes or adds again
    async settled(): Promise<Upload[] | null> {
      await Promise.all(uploads.map((u) => u.settled));
      if (uploads.some((u) => u.state === 'waiting')) {
        showText(texts.attach_not_here);
        return null;
      }
      const failed = uploads.find((u) => u.state === 'failed');
      if (failed) showText(format(texts.attach_failed, failed.name));
      return failed ? null : [...uploads];
    },
  };
}
