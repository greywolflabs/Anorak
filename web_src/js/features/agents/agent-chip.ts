import {POST} from '../../modules/fetch.ts';
import {fomanticQuery} from '../../modules/fomantic/base.ts';
import {showErrorToast} from '../../modules/toast.ts';
import {htmlEscape} from '../../utils/html.ts';
import {engineLetter, engineName, fill, modelLabel, tileClass} from './agent-profiles.ts';
import type {EngineChoices} from './model-choices.ts';
import {modelRef, type EngineModels} from './usage.ts';

// the agent chip of the composers that start a task (templates/shared/anorak/agent_menu.tmpl), from what
// routers/web/shared/anorak/task_form.go's StartAnswer gives

export type ChipAgent = {id: number, name: string, engine: string, model: string, effort: string, model_server: string, model_server_source: string};
// connected: signed in, or through a model server that answers
export type ChipEngine = EngineChoices & {connected: boolean, signed_in: boolean};
// the repo a chip starts tasks in, the doer's coding agent there (0 for none) and where its "Default for" tick posts
export type ChipRepo = {repo: string, default_agent: number, url: string};

// the agents by the host's engines, in its order; one on an engine the host lacks is left out, as on the task page
export function agentGroups(agents: ChipAgent[], engines: ChipEngine[]) {
  return engines.map((engine) => ({engine, agents: agents.filter((a) => a.engine === engine.name)})).filter((g) => g.agents.length);
}

// an agent runs on its engine's sign-in, or on its model server while that answers, as services/anorak RepoEngine.Runs
export function pickable(a: ChipAgent, engines: ChipEngine[]): boolean {
  const e = engines.find((x) => x.name === a.engine);
  if (!e) return false;
  if (!a.model_server) return e.signed_in;
  const server = a.model_server.toLowerCase();
  return (e.groups ?? []).some((g) => g.answers && g.source === a.model_server_source && g.server.toLowerCase() === server);
}

// the agent a chip starts on: the first Coding agent that can run
export function firstAgent(agents: ChipAgent[], engines: ChipEngine[]): ChipAgent | undefined {
  return agents.find((a) => pickable(a, engines));
}

// the agent a chip shows for a repo: the doer's pick when kept and still pickable, else their coding agent for the repo
// when it is, else the first that is
export function startAgent(agents: ChipAgent[], engines: ChipEngine[], kept: string, defaultAgent: number): ChipAgent | undefined {
  const can = (id: string) => agents.find((a) => String(a.id) === id && pickable(a, engines));
  return (kept ? can(kept) : undefined) ?? (defaultAgent ? can(String(defaultAgent)) : undefined) ?? firstAgent(agents, engines);
}

export function agentMenuHTML(agents: ChipAgent[], engines: ChipEngine[], texts: Record<string, string>): string {
  return agentGroups(agents, engines).map(({engine, agents}) => {
    const name = htmlEscape(engineName(engine.name));
    const state = engine.signed_in ? `<span class="agent-menu-ok">${htmlEscape(texts.signed_in)}</span>` : `<span>${htmlEscape(texts.not_signed_in)}</span>`;
    return `<div class="header agent-menu-head"><span>${name}</span>${state}</div>${agents.map((a) => {
      const runs = pickable(a, engines);
      const down = () => (a.model_server ? fill(texts.server_down, a.model_server) : fill(texts.sign_in_to, engineName(engine.name)));
      const hint = runs ? modelLabel(a, engines, texts.default_model) : down();
      const tile = `<span class="agent-eng ${htmlEscape(tileClass(a.engine, Boolean(a.model_server)))}" aria-hidden="true">${htmlEscape(engineLetter(a.engine))}</span>`;
      return `<div class="item${runs ? '' : ' disabled'}" data-value="${a.id}">${tile}<span class="gt-ellipsis">${htmlEscape(a.name)}</span><small${runs && a.model_server ? ' class="agent-menu-server"' : ''}>${htmlEscape(hint)}</small></div>`;
    }).join('')}`;
  }).join('');
}

// an agent on the engine's sign-in, so on the person's plan and its limits, not on a model server
const onPlan = (a: ChipAgent, engines: ChipEngine[]) => !a.model_server && pickable(a, engines);

// planAgent is the first agent of an engine on its sign-in: what "Use <engine>" under a prompt box picks
export const planAgent = <A extends ChipAgent>(agents: A[], engines: ChipEngine[], engine: string): A | undefined =>
  agents.find((a) => a.engine === engine && onPlan(a, engines));

// A chip whose hidden input holds the picked agent's ID, which the create sends as `agent`; busy says a send is on its
// way, which keeps the "Default for" tick as it is. onPick hears of every change of the picked agent.
export function initAgentChip(chip: HTMLElement, texts: Record<string, string>, busy: () => boolean = () => false, onPick: () => void = () => {}) {
  const input = chip.querySelector<HTMLInputElement>('input[name=agent]')!;
  const end = chip.querySelector<HTMLElement>('.agent-menu-end')!;
  const tick = chip.querySelector<HTMLElement>('.agent-menu-default')!;
  const text = chip.querySelector('.text')!;
  const $chip = fomanticQuery(chip);
  const plan = chip.closest('form')?.querySelector<HTMLButtonElement>('[data-mode=plan]');
  let repo: ChipRepo | null = null;
  let listed: ChipAgent[] = [];
  let listedEngines: ChipEngine[] = [];
  // Plan is greyed out for an engine without a planning mode Anorak checked, such as an agent from the ACP list
  const showPlan = () => {
    if (!plan) return;
    const engine = listed.find((a) => String(a.id) === input.value)?.engine ?? '';
    const plans = window.config.engines.find((e) => e.name === engine)?.plans ?? true;
    plan.setAttribute('aria-disabled', String(!plans)); // focusable, so the reason in its title reaches every reader
    plan.title = plans ? '' : fill(texts.no_plan ?? '', engineName(engine));
    if (!plans && plan.classList.contains('active')) plan.parentElement!.querySelector<HTMLButtonElement>('[data-mode=build]')!.click();
  };
  let ticking = false;
  const showTick = () => {
    const on = Boolean(repo && input.value && input.value === String(repo.default_agent));
    tick.classList.toggle('tw-hidden', !repo || !input.value);
    tick.classList.toggle('on', on);
    tick.setAttribute('role', 'menuitemcheckbox'); // over the dropdown's aria patch, which makes every item an option
    tick.setAttribute('aria-checked', String(on));
    tick.querySelector('.agent-menu-default-text')!.textContent = repo ? fill(texts.default_for, repo.repo) : '';
  };
  chip.classList.add('ays-ignore'); // the chip picks an agent itself, which isn't unsaved input to ask about when leaving
  const select = (id: string, silent: boolean) => {
    $chip.dropdown('set selected', id, undefined, silent);
    text.innerHTML = chip.querySelector(`.menu .item[data-value="${CSS.escape(id)}"]`)!.innerHTML; // a custom action leaves the text to us
    showTick();
    showPlan();
    onPick();
  };
  const toggleDefault = async () => {
    if (!repo || !input.value || ticking || busy()) return;
    const asked = repo;
    const agent = input.value === String(asked.default_agent) ? 0 : Number(input.value);
    ticking = true;
    try {
      const resp = await POST(asked.url, {data: {agent}});
      if (!resp.ok) throw new Error(String(resp.status));
      const body: {default_agent: number} = await resp.json();
      if (repo === asked) asked.default_agent = body.default_agent; // not when the chip moved to another repo meanwhile
    } catch {
      showErrorToast(texts.default_failed);
    } finally {
      ticking = false;
      showTick();
    }
  };
  $chip.dropdown({ // Manage agents… is an item, so a chip with no agents still opens, and keys reach it
    action(_text: string, value: string, item: HTMLElement | ArrayLike<HTMLElement>) {
      const el = item instanceof HTMLElement ? item : item[0]; // a click passes the item, a key its jQuery set
      if (el.classList.contains('agent-menu-default')) {
        toggleDefault(); // the menu stays open, so the tick shows its new state
        return;
      }
      if (el.classList.contains('agent-menu-foot')) {
        window.location.assign(el.getAttribute('href')!);
        return;
      }
      select(value, false);
      $chip.dropdown('hide');
    },
  });
  return {
    // lists the agents for a repo's engines and picks the doer's coding agent for the repo, or the first, or keeps the
    // doer's pick while it can still be picked; true when the pick changed
    apply(agents: ChipAgent[], engines: ChipEngine[], keep: boolean, start: ChipRepo | null = null): boolean {
      const before = input.value;
      repo = start;
      listed = agents;
      listedEngines = engines;
      for (const old of chip.querySelectorAll('.agent-menu-head, .menu .item:not(.agent-menu-foot, .agent-menu-default)')) old.remove();
      end.insertAdjacentHTML('beforebegin', agentMenuHTML(agents, engines, texts));
      end.classList.toggle('tw-hidden', !agentGroups(agents, engines).length); // only Manage agents… is left
      $chip.dropdown('refresh');
      const next = startAgent(agents, engines, keep ? before : '', repo?.default_agent ?? 0);
      if (next) {
        select(String(next.id), true);
      } else {
        $chip.dropdown('clear', true);
        text.textContent = texts.agent;
        showTick();
        onPick();
      }
      return input.value !== before;
    },
    picked: (): ChipAgent | undefined => listed.find((a) => String(a.id) === input.value),
    // the engines the chip can switch to on the person's sign-in, in the menu's order
    planEngines: (): string[] => agentGroups(listed, listedEngines).filter((g) => g.agents.some((a) => onPlan(a, listedEngines))).map((g) => g.engine.name),
    // the models the usage line counts a model's own limit for: the picked agent's, and each other engine's first agent
    // on its sign-in, which picking that engine selects
    lineModels: (): EngineModels => {
      const models: EngineModels = new Map();
      const ref = (a: ChipAgent) => modelRef(listedEngines.find((e) => e.name === a.engine), a.model);
      for (const e of listedEngines) {
        const a = planAgent(listed, listedEngines, e.name);
        if (a) models.set(e.name, ref(a));
      }
      const picked = listed.find((a) => String(a.id) === input.value);
      if (picked && !picked.model_server) models.set(picked.engine, ref(picked));
      return models;
    },
    // picks the engine's first agent on its sign-in, as a click on it in the menu does
    pickEngine(engine: string) {
      const a = planAgent(listed, listedEngines, engine);
      if (a && !busy()) select(String(a.id), false);
    },
  };
}
