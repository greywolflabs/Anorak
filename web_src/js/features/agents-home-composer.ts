import {GET} from '../modules/fetch.ts';
import {fomanticQuery} from '../modules/fomantic/base.ts';
import {onUserEvent} from '../modules/worker.ts';
import {toggleElem} from '../utils/dom.ts';
import {initAgentChip, type ChipAgent, type ChipEngine} from './agents/agent-chip.ts';
import {keepHomeDraft} from './agents/drafts.ts';
import {focusComposer} from './agents/compose.ts';
import {openNewProject} from './agents/new-project.ts';
import {initUsageLine} from './agents/usage-line.ts';
import {initVoicePrompt} from './agents/voice-prompt.ts';
import {promptSurface} from './agents/prompt-surface.ts';
import {applyAreYouSure} from '../modules/are-you-sure.ts';
import {svg, type SvgName} from '../svg.ts';

// a repo the box can start a task in, and what GET {repo}/agents/start answers for it
export type StartRepo = {id: number, name: string, short: string, link: string, branch: string, note?: string, color: string, icon: SvgName,
  project?: boolean, seen?: 'only_you' | 'others'};

// repoTile is the repo's colour and icon as the doer picked them, as templates/shared/anorak/repo_tile.tmpl draws it
export function repoTile(repo: StartRepo): HTMLElement {
  const tile = document.createElement('span');
  tile.className = `repo-tile repo-c-${repo.color}`;
  tile.setAttribute('aria-hidden', 'true');
  tile.innerHTML = svg(repo.icon, 11);
  return tile;
}
export type StartSuggestion = {kind: string, title: string, prompt: string};
export type WorkspacePick = 'same_files' | 'own_branch';
export type StartAnswer = {engines: ChipEngine[], agents: ChipAgent[], repo: string, default_agent: number, base_branch: string, branches: string[], suggestions: StartSuggestion[],
  error: string, link?: string, attach?: {accept: string, max_files: number}, workspace_mode?: WorkspacePick};
const pickIcons: Record<WorkspacePick, SvgName> = {same_files: 'octicon-file', own_branch: 'octicon-git-branch'};
const phoneWidth = window.matchMedia('(max-width: 640px)'); // agents.css's phone rules for the prompt box

// what the box says under itself for an answer's code, a link last when the doer can fix it; project: about a project
export function blockedText(answer: StartAnswer, texts: Record<string, string>, project = false): {text: string, link?: string, linkText?: string} | null {
  const of = project ? 'project' : 'home';
  switch (answer.error) {
    case '': return null;
    case 'no_host': return answer.link ? {text: texts[`${of}_no_host`], link: answer.link, linkText: texts.home_no_host_link} : {text: `${texts[`${of}_no_host`]} ${texts[`${of}_no_host_ask`]}`};
    case 'no_own_host': return {text: texts[`${of}_no_own_host`], link: answer.link, linkText: texts.home_no_own_host_link};
    case 'not_connected': return {text: texts[`${of}_not_connected`], link: answer.link, linkText: texts.home_connect};
    default: return {text: texts[answer.error] ?? texts.failed};
  }
}

// a create refused for these says the repo's state changed since it was read
const staleCodes = new Set(['no_host', 'no_own_host', 'not_mapped', 'not_connected', 'no_engines']);

// The prompt box of Home (templates/user/agents_home_composer.tmpl): it starts a task through the form code of
// repo-agents-new.ts in the picked repo, and blocks sending while that repo's state is read or says no task can
// start. A refresh of the page keeps it and hands it the repos again (reconcile); a project just made is picked (add).
export function initHomeComposer(wrap: HTMLElement, onPick: (repo: StartRepo | undefined) => void = () => {}): {reconcile: () => void, add: (repo: StartRepo) => void, follow: (id: number) => void} | null {
  const form = wrap.querySelector<HTMLFormElement>('form');
  if (!form) return null;
  const texts: Record<string, string> = JSON.parse(form.getAttribute('data-texts')!);
  const repoPick = form.querySelector<HTMLElement>('.agents-home-repo')!;
  const branchPick = form.querySelector<HTMLElement>('.agent-prompt-branch')!;
  const agentPick = form.querySelector<HTMLElement>('.agent-pick')!;
  const wherePick = form.querySelector<HTMLElement>('.agent-prompt-where')!;
  const whereInput = wherePick.querySelector<HTMLInputElement>('input[name=workspace_mode]')!;
  const attachButton = form.querySelector<HTMLElement>('.agent-attach')!;
  const attachInput = form.querySelector<HTMLInputElement>('.agent-attach-input')!;
  const repoInput = repoPick.querySelector<HTMLInputElement>('input[name=repo]')!;
  const branchInput = form.querySelector<HTMLInputElement>('input[name=base_branch]')!;
  const repoItems = repoPick.querySelector<HTMLElement>('.agents-home-repo-items')!;
  const branchItems = branchPick.querySelector<HTMLElement>('.agent-prompt-branch-items')!;
  const text = form.querySelector<HTMLTextAreaElement>('textarea[name=text]')!;
  const suggestions = form.querySelector<HTMLElement>('.agents-home-suggestions')!;
  const stateBox = form.querySelector<HTMLElement>('.agents-home-start-state')!;
  const errorBox = form.querySelector<HTMLElement>('.agent-task-new-error')!;
  const draft = keepHomeDraft(text);
  if (text.value.trim()) {
    toggleElem(suggestions, false);
    applyAreYouSure(form); // what's kept is no unsaved change
  }
  form.addEventListener('agent-task-started', draft.sent);
  initVoicePrompt(form);
  let repos: StartRepo[] = JSON.parse(wrap.getAttribute('data-repos')!);
  let current = repos.find((r) => String(r.id) === repoInput.value);
  let seq = 0; // only the latest read applies
  let listed = ''; // the repo, engines and agents the agent menu lists, which a re-read leaves alone when they're the same
  let offered = false; // the repo's host has engines, so the chip opens
  let wherePicked = false; // the person picked how the project's chat works since they picked the project, which a re-read keeps
  let handPicked = false; // the person picked a repo here, which a new focus leaves be
  const busy = () => form.hasAttribute('aria-busy');
  const edited = () => form.dispatchEvent(new Event('change')); // a programmatic pick is a new send, with a new key

  const showState = (state: {text: string, link?: string, linkText?: string, retry?: () => void} | null) => {
    if (!state) {
      stateBox.replaceChildren();
      toggleElem(stateBox, false);
      return;
    }
    const dot = document.createElement('span');
    dot.className = 'agents-home-block-dot';
    dot.setAttribute('aria-hidden', 'true');
    dot.textContent = '●';
    const text = document.createElement('span');
    text.textContent = state.text;
    stateBox.replaceChildren(dot, text);
    if (state.link) {
      const link = document.createElement('a');
      link.href = state.link;
      link.textContent = state.linkText!;
      stateBox.append(link);
    } else if (state.retry) {
      const retry = document.createElement('button');
      retry.type = 'button';
      retry.textContent = texts.home_retry;
      retry.addEventListener('click', state.retry);
      stateBox.append(retry);
    }
    toggleElem(stateBox, true);
  };
  const send = form.querySelector<HTMLButtonElement>('button[type=submit]')!;
  const block = (blocked: boolean) => {
    form.toggleAttribute('data-blocked', blocked);
    send.setAttribute('aria-disabled', String(blocked));
  };

  let usageLine: {update: () => void} | null = null;
  const chip = initAgentChip(agentPick, texts, busy, () => usageLine?.update());
  usageLine = initUsageLine(wrap.querySelector<HTMLElement>('.agent-usage-line'), wrap.querySelector<HTMLElement>('.agent-usage-line-said'), {
    picked: () => {
      const a = chip.picked();
      return a && !a.model_server ? a.engine : null;
    },
    others: chip.planEngines,
    models: chip.lineModels,
    swap: (engine) => {
      chip.pickEngine(engine);
      promptSurface(text).focus(); // the line goes with its button, so the focus goes back to the message
    },
    busy,
  });
  if (usageLine) new MutationObserver(usageLine.update).observe(form, {attributeFilter: ['aria-busy']}); // Use waits for a send, as the chip does
  const listBranches = (branches: string[], branch: string) => {
    branchItems.replaceChildren(...branches.map((name) => {
      const item = document.createElement('div');
      item.className = 'item';
      item.setAttribute('data-value', name);
      const label = document.createElement('span');
      label.className = 'gt-ellipsis';
      label.textContent = name;
      item.append(label);
      return item;
    }));
    fomanticQuery(branchPick).dropdown('refresh');
    fomanticQuery(branchPick).dropdown('set selected', branch, undefined, true);
    branchInput.value = branch;
  };
  const suggest = (list: StartSuggestion[]) => { // a click fills the box in (repo-agents-new.ts)
    suggestions.replaceChildren(...list.map((s) => {
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'agent-start-suggestion';
      button.setAttribute('data-prompt', s.prompt);
      const kind = document.createElement('span');
      kind.className = 'agent-start-suggestion-kind';
      kind.textContent = s.kind;
      const title = document.createElement('span');
      title.className = 'gt-ellipsis';
      title.textContent = s.title;
      button.append(kind, ' ', title);
      return button;
    }));
    toggleElem(suggestions, list.length > 0 && !text.value.trim());
  };
  const attachTo = (repo: StartRepo | undefined, attach: StartAnswer['attach']) => { // the repo's host takes files: + uploads them to it
    toggleElem(attachButton, Boolean(attach));
    if (!repo || !attach) {
      form.removeAttribute('data-attach-url');
      return;
    }
    attachInput.accept = attach.accept;
    form.setAttribute('data-max-files', String(attach.max_files));
    form.setAttribute('data-attach-url', `${repo.link}/agents/attachments`);
  };
  const showWhere = (mode: WorkspacePick | '') => { // the dropdown sets no text with an action of its own
    const sent = whereInput.value;
    whereInput.value = mode;
    const label = wherePick.querySelector<HTMLElement>(':scope > .text')!;
    if (mode) {
      const name = document.createElement('span');
      name.textContent = texts[`where_${mode}`];
      label.innerHTML = svg(pickIcons[mode], 14);
      label.append(name);
    } else {
      label.replaceChildren();
    }
    for (const item of wherePick.querySelectorAll<HTMLElement>('.agent-prompt-where-item')) {
      const on = item.getAttribute('data-value') === mode;
      item.classList.toggle('active', on);
      item.setAttribute('aria-selected', String(on)); // the hidden input makes the dropdown a listbox of options
    }
    if (whereInput.value !== sent) edited();
  };
  // asked is the branch a re-read asked about, which the answer keeps while it exists
  const apply = (answer: StartAnswer, asked = '') => {
    const sentBranch = branchInput.value;
    const branches = answer.branches.length ? answer.branches : [answer.base_branch || current!.branch];
    const moved = sentBranch !== (asked || current!.branch) && branches.includes(sentBranch); // picked while the read was on its way
    const branch = moved ? sentBranch : answer.base_branch || current!.branch;
    listBranches(branches.includes(branch) ? branches : [...branches, branch], branch);
    suggest(answer.suggestions);
    const list = JSON.stringify([current!.id, answer.engines, answer.agents, answer.default_agent]);
    let picked = false;
    if (list !== listed) {
      const same = listed.startsWith(`[${current!.id},`); // the same repo keeps the doer's pick
      listed = list;
      picked = chip.apply(answer.agents, answer.engines, same, {repo: answer.repo, default_agent: answer.default_agent, url: `${current!.link}/agents/default`});
    }
    offered = answer.engines.length > 0;
    attachTo(current, answer.attach);
    agentPick.classList.toggle('disabled', busy() || !offered);
    if (current!.project && !wherePicked) showWhere(answer.workspace_mode ?? 'same_files');
    const blocked = blockedText(answer, texts, current!.project);
    showState(blocked);
    block(Boolean(blocked));
    if (branchInput.value !== sentBranch || picked) edited(); // a re-read that changes nothing keeps a retry's key
  };
  const read = async (repo: StartRepo, again = false) => { // again: the same repo, keeping the doer's branch while it exists
    const mine = ++seq;
    const asked = again ? branchInput.value : '';
    block(true);
    showState(null);
    try {
      const resp = await GET(`${repo.link}/agents/start${asked ? `?${new URLSearchParams({branch: asked})}` : ''}`);
      if (mine !== seq) return;
      if (!resp.ok || resp.redirected) throw new Error(String(resp.status));
      const answer: StartAnswer = await resp.json();
      if (mine === seq) apply(answer, asked);
    } catch {
      if (mine === seq) showState({text: repo.project ? texts.project_check_failed : texts.home_check_failed, retry: () => { read(repo, again) }});
    }
  };
  const chipTile = repoPick.querySelector<HTMLElement>('.agents-home-repo-tile')!;
  const showOnChip = (repo: StartRepo) => { // the dropdown sets no text with an action of its own
    chipTile.replaceChildren(repoTile(repo));
    repoPick.querySelector(':scope > .text')!.textContent = repo.short;
  };
  const seenText = form.querySelector<HTMLElement>('.agents-home-seen')!;
  const markKind = (repo: StartRepo | undefined) => { // a project has no issues to link, takes no other repos, and says who sees its tasks
    form.toggleAttribute('data-project', Boolean(repo?.project));
    if (!repo?.project) showWhere(''); // a code repo's chat has no such pick, and its form sends none
    seenText.textContent = repo?.project ? texts[`seen_${repo.seen}`] : texts.seen_repo;
  };
  const pick = (repo: StartRepo | undefined) => {
    current = repo;
    onPick(repo);
    wherePicked = false; // the project's own pick comes with its read
    markKind(repo);
    toggleElem(errorBox, false); // a refusal was the other repo's
    attachTo(undefined, undefined); // until the repo's read says its host takes files
    if (!repo) {
      chipTile.replaceChildren();
      seq++; // a read on its way no longer counts
      block(true);
      form.removeAttribute('data-repo-id');
      form.removeAttribute('data-repo');
      return;
    }
    showOnChip(repo);
    form.setAttribute('data-action', `${repo.link}/agents`);
    form.setAttribute('data-repo-id', String(repo.id)); // the linked issues' refs and search follow it
    form.setAttribute('data-repo', repo.name);
    form.setAttribute('data-task-url', `${repo.link}/agents/`);
    listBranches([repo.branch], repo.branch); // until the read lists the others
    suggest([]);
    if (repoInput.value !== String(repo.id)) fomanticQuery(repoPick).dropdown('set selected', String(repo.id), undefined, true);
    edited();
    read(repo);
  };

  const newProject = repoItems.querySelector<HTMLElement>('.agents-home-new-project'); // for whoever may make one
  fomanticQuery(repoPick).dropdown({
    fullTextSearch: true,
    selectOnKeydown: false, // the arrow keys go past repos to New project without picking them
    action(_text: string, value: string, item: HTMLElement | ArrayLike<HTMLElement>) {
      const el = item instanceof HTMLElement ? item : item[0]; // a click passes the item, a key its jQuery set
      if (el !== newProject) fomanticQuery(repoPick).dropdown('set selected', value);
      else if (current) fomanticQuery(repoPick).dropdown('set selected', String(current.id), undefined, true); // where the next arrow key starts
      fomanticQuery(repoPick).dropdown('hideAndClear');
      if (el === newProject) openNewProject(repoPick);
    },
  });
  fomanticQuery(branchPick).dropdown({fullTextSearch: true});
  const whereMenu = wherePick.querySelector<HTMLElement>(':scope > .menu')!;
  fomanticQuery(wherePick).dropdown({
    selectOnKeydown: false,
    action(_text: string, value: string) {
      wherePicked = true;
      showWhere(value as WorkspacePick);
      fomanticQuery(wherePick).dropdown('hide');
    },
    onShow() { // on a phone a sheet of the screen, which the AI pages' size container would otherwise hold
      if (!phoneWidth.matches) {
        whereMenu.removeAttribute('popover');
        return;
      }
      whereMenu.popover = 'manual';
      whereMenu.showPopover();
    },
    onHide() {
      if (whereMenu.matches(':popover-open')) whereMenu.hidePopover();
    },
  });
  const scrim = document.createElement('div'); // the phone sheet's dimmed page: a tap there closes it and reaches nothing under it, which ::backdrop doesn't stop
  scrim.className = 'agent-prompt-where-scrim';
  whereMenu.prepend(scrim);
  scrim.addEventListener('click', (e) => {
    e.stopPropagation();
    fomanticQuery(wherePick).dropdown('hide');
  });
  phoneWidth.addEventListener('change', () => fomanticQuery(wherePick).dropdown('hide')); // a turned phone gets the computer's menu
  repoInput.addEventListener('change', () => { // the hidden input's change, which bubbles to the form's
    if (busy() || repoInput.value === String(current?.id)) return;
    handPicked = true;
    pick(repos.find((r) => String(r.id) === repoInput.value));
  });
  const settle = () => { // once nothing is on its way, the picked repo follows Home's list: gone, it gives way to the first; moved, on a new default branch or a project given code pages, it's picked again
    if (busy()) return;
    const still = repos.find((r) => r.id === current?.id);
    if (!still) pick(repos[0]);
    else if (still.link !== current!.link || still.branch !== current!.branch || Boolean(still.project) !== Boolean(current!.project)) pick(still);
  };
  new MutationObserver(() => { // what's on its way keeps the repo and agent it asked for, and the form the mode
    repoPick.classList.toggle('disabled', busy());
    branchPick.classList.toggle('disabled', busy());
    wherePick.classList.toggle('disabled', busy());
    agentPick.classList.toggle('disabled', busy() || !offered);
    settle();
  }).observe(form, {attributes: true, attributeFilter: ['aria-busy']});

  form.addEventListener('agent-task-refused', (e) => {
    if (current && staleCodes.has((e as CustomEvent<string>).detail)) read(current, true);
  });
  const recheck = () => {
    if (current && !busy()) read(current, true);
  };
  onUserEvent('agent-connections', recheck);
  window.addEventListener('pageshow', (e) => e.persisted && recheck());

  if (current) {
    const start = form.getAttribute('data-start');
    if (start && start !== 'null') apply(JSON.parse(start));
    else read(current);
  } else {
    block(true);
  }

  const itemOf = (r: StartRepo) => {
    const item = document.createElement('div');
    item.className = r.project ? 'item agents-home-project' : 'item';
    item.setAttribute('data-value', String(r.id));
    item.setAttribute('data-text', r.short); // what the filter reads
    const name = document.createElement('span');
    name.className = 'gt-ellipsis';
    name.textContent = r.project ? r.short : r.name;
    item.append(repoTile(r), name);
    if (r.note) {
      const note = document.createElement('small');
      note.textContent = r.note;
      item.append(note);
    }
    return item;
  };
  const headOf = (kind: 'projects' | 'repos') => {
    const head = document.createElement('div');
    head.className = `header agents-home-${kind}-head`;
    head.textContent = texts[`picker_${kind}`];
    return head;
  };
  const list = () => { // projects first, as templates/shared/anorak/task_prompt.tmpl draws them
    toggleElem(wrap, repos.length > 0);
    const projects = repos.filter((r) => r.project);
    const grouped = projects.length > 0 || Boolean(newProject);
    repoItems.replaceChildren(
      ...(grouped ? [headOf('projects')] : []), ...projects.map(itemOf),
      ...(grouped ? [headOf('repos')] : []), ...repos.filter((r) => !r.project).map(itemOf),
      ...(newProject ? [newProject] : []),
    );
    fomanticQuery(repoPick).dropdown('refresh');
  };

  return {
    add(repo: StartRepo) {
      handPicked = true;
      repos = [repo, ...repos.filter((r) => r.id !== repo.id)];
      list();
      if (busy()) return; // what's on its way keeps the repo it asked for, and a refusal its text and reason
      pick(repo);
      focusComposer();
    },
    reconcile() {
      repos = JSON.parse(wrap.getAttribute('data-repos')!);
      list();
      const still = repos.find((r) => r.id === current?.id);
      if (still) {
        showOnChip(still); // a new colour or icon
        onPick(still); // or name
        markKind(still);
        fomanticQuery(repoPick).dropdown('set selected', String(current!.id), undefined, true);
      }
      settle();
    },
    follow(id: number) { // a new focus's repo, while nothing was typed or picked here
      const to = repos.find((r) => r.id === id);
      if (!to || to.id === current?.id || handPicked || text.value.trim() || busy()) return;
      pick(to);
    },
  };
}
