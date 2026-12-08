import {GET} from '../modules/fetch.ts';
import {fomanticQuery} from '../modules/fomantic/base.ts';
import {onUserEvent} from '../modules/worker.ts';
import {toggleElem} from '../utils/dom.ts';
import {initAgentChip, type ChipAgent, type ChipEngine} from './agents/agent-chip.ts';

// a repo the box can start a task in, and what GET {repo}/agents/start answers for it
export type StartRepo = {id: number, name: string, link: string, branch: string, note?: string};
export type StartAnswer = {engines: ChipEngine[], agents: ChipAgent[], repo: string, default_agent: number, base_branch: string, error: string, link?: string, attach?: {accept: string, max_files: number}};

// what the box says under itself for an answer's code, a link last when the doer can fix it
export function blockedText(answer: StartAnswer, texts: Record<string, string>): {text: string, link?: string, linkText?: string} | null {
  switch (answer.error) {
    case '': return null;
    case 'no_host': return answer.link ? {text: texts.home_no_host, link: answer.link, linkText: texts.home_no_host_link} : {text: `${texts.home_no_host} ${texts.home_no_host_ask}`};
    case 'no_own_host': return {text: texts.home_no_own_host, link: answer.link, linkText: texts.home_no_own_host_link};
    case 'not_connected': return {text: texts.home_not_connected, link: answer.link, linkText: texts.home_connect};
    default: return {text: texts[answer.error] ?? texts.failed};
  }
}

// a create refused for these says the repo's state changed since it was read
const staleCodes = new Set(['no_host', 'no_own_host', 'not_mapped', 'not_connected', 'no_engines']);

// The prompt box of Home (templates/user/agents_home_composer.tmpl): it starts a task through the AI tab's form code
// (repo-agents-new.ts) in the picked repo, and blocks sending while that repo's state is read or says no task can
// start. A refresh of the page keeps it and hands it the repos again (reconcile).
export function initHomeComposer(wrap: HTMLElement): {reconcile: () => void} | null {
  const form = wrap.querySelector<HTMLFormElement>('form');
  if (!form) return null;
  const texts: Record<string, string> = JSON.parse(form.getAttribute('data-texts')!);
  const repoPick = form.querySelector<HTMLElement>('.agents-home-repo')!;
  const agentPick = form.querySelector<HTMLElement>('.agent-pick')!;
  const attachButton = form.querySelector<HTMLElement>('.agent-attach')!;
  const attachInput = form.querySelector<HTMLInputElement>('.agent-attach-input')!;
  const repoInput = repoPick.querySelector<HTMLInputElement>('input[name=repo]')!;
  const branchInput = form.querySelector<HTMLInputElement>('input[name=base_branch]')!;
  const repoItems = repoPick.querySelector<HTMLElement>('.agents-home-repo-items')!;
  const stateBox = form.querySelector<HTMLElement>('.agents-home-start-state')!;
  const errorBox = form.querySelector<HTMLElement>('.agent-task-new-error')!;
  let repos: StartRepo[] = JSON.parse(wrap.getAttribute('data-repos')!);
  let current = repos.find((r) => String(r.id) === repoInput.value);
  let seq = 0; // only the latest read applies
  let listed = ''; // the repo, engines and agents the agent menu lists, which a re-read leaves alone when they're the same
  let offered = false; // the repo's host has engines, so the chip opens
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

  const chip = initAgentChip(agentPick, texts, busy);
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
  const apply = (answer: StartAnswer) => {
    const sentBranch = branchInput.value;
    branchInput.value = answer.base_branch || current!.branch;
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
    const blocked = blockedText(answer, texts);
    showState(blocked);
    block(Boolean(blocked));
    if (branchInput.value !== sentBranch || picked) edited(); // a re-read that changes nothing keeps a retry's key
  };
  const read = async (repo: StartRepo) => {
    const mine = ++seq;
    block(true);
    showState(null);
    try {
      const resp = await GET(`${repo.link}/agents/start`);
      if (mine !== seq) return;
      if (!resp.ok || resp.redirected) throw new Error(String(resp.status));
      const answer: StartAnswer = await resp.json();
      if (mine === seq) apply(answer);
    } catch {
      if (mine === seq) showState({text: texts.home_check_failed, retry: () => { read(repo) }});
    }
  };
  const pick = (repo: StartRepo | undefined) => {
    current = repo;
    toggleElem(errorBox, false); // a refusal was the other repo's
    attachTo(undefined, undefined); // until the repo's read says its host takes files
    if (!repo) {
      seq++; // a read on its way no longer counts
      block(true);
      form.removeAttribute('data-repo-id');
      form.removeAttribute('data-repo');
      return;
    }
    form.setAttribute('data-action', `${repo.link}/agents`);
    form.setAttribute('data-repo-id', String(repo.id)); // the linked issues' refs and search follow it
    form.setAttribute('data-repo', repo.name);
    form.setAttribute('data-task-url', `${repo.link}/agents/`);
    branchInput.value = repo.branch;
    if (repoInput.value !== String(repo.id)) fomanticQuery(repoPick).dropdown('set selected', String(repo.id), undefined, true);
    edited();
    read(repo);
  };

  fomanticQuery(repoPick).dropdown({fullTextSearch: true});
  repoInput.addEventListener('change', () => { // as the AI tab's pickers, the hidden input's change, which bubbles to the form's
    if (!busy() && repoInput.value !== String(current?.id)) pick(repos.find((r) => String(r.id) === repoInput.value));
  });
  const settle = () => { // once nothing is on its way, the picked repo follows Home's list: gone, it gives way to the first; moved or on a new default branch, it's picked again
    if (busy()) return;
    const still = repos.find((r) => r.id === current?.id);
    if (!still) pick(repos[0]);
    else if (still.link !== current!.link || still.branch !== current!.branch) pick(still);
  };
  new MutationObserver(() => { // what's on its way keeps the repo and agent it asked for, and the form the mode
    repoPick.classList.toggle('disabled', busy());
    agentPick.classList.toggle('disabled', busy() || !offered);
    settle();
  }).observe(form, {attributes: true, attributeFilter: ['aria-busy']});

  form.addEventListener('agent-task-refused', (e) => {
    if (current && staleCodes.has((e as CustomEvent<string>).detail)) read(current);
  });
  const recheck = () => {
    if (current && !busy()) read(current);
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

  return {
    reconcile() {
      repos = JSON.parse(wrap.getAttribute('data-repos')!);
      toggleElem(wrap, repos.length > 0);
      repoItems.replaceChildren(...repos.map((r) => {
        const item = document.createElement('div');
        item.className = 'item';
        item.setAttribute('data-value', String(r.id));
        const name = document.createElement('span');
        name.className = 'gt-ellipsis';
        name.textContent = r.name;
        item.append(name);
        if (r.note) {
          const note = document.createElement('small');
          note.textContent = r.note;
          item.append(note);
        }
        return item;
      }));
      fomanticQuery(repoPick).dropdown('refresh');
      if (repos.some((r) => r.id === current?.id)) fomanticQuery(repoPick).dropdown('set selected', String(current!.id), undefined, true);
      settle();
    },
  };
}
