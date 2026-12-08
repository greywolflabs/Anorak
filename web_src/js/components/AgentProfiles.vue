<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, useId} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentPickMenu, {type PickGroup} from './AgentPickMenu.vue';
import {GET, POST} from '../modules/fetch.ts';
import {showErrorToast, showSuccessToast} from '../modules/toast.ts';
import {confirmModal} from '../features/comp/ConfirmModal.ts';
import {createElementFromHTML} from '../utils/dom.ts';
import {html, htmlRaw} from '../utils/html.ts';
import {effortOptions, modelEfforts, modelOptions, type EngineChoices, type ModelChoice, type PickTexts} from '../features/agents/model-choices.ts';
import {
  badges, changeSummary, cloneState, copyName, deleteLines, engineLetter, fill, isDirty, maxInstructions, maxName, mergeAfterDelete,
  modelAgent, modelLabel, nameError, runes, savePayload, usedIn, valid, type Agent, type CardState, type Lists, type Texts, type Uses,
} from '../features/agents/agent-profiles.ts';

const props = defineProps<{
  url: string,
  initial: CardState,
  engines: string[],
  connected: string[],
  choices: EngineChoices[],
  pickTexts: PickTexts,
  texts: Texts,
  limit: number,
}>();

const id = useId();
const saved = ref<CardState>(cloneState(props.initial));
const working = ref<CardState>(cloneState(props.initial));
const open = shallowRef<number | null>(null);
const saving = shallowRef(false);
const busy = shallowRef(false); // a delete on its way
type Refusal = {agent: number, message: string};
const refusal = shallowRef<Refusal | null>(null);
const addOpen = shallowRef<keyof Lists | null>(null);
let nextDraft = -1;

const dirty = computed(() => isDirty(saved.value, working.value));
const canSave = computed(() => dirty.value && valid(working.value) && !saving.value && !busy.value);
const lang = document.documentElement.lang;
const summary = computed(() => changeSummary(saved.value, working.value, props.texts, lang));
const byID = (agentID: number) => working.value.agents.find((a) => a.id === agentID);
const engineTitle = (engine: string) => engine.charAt(0).toUpperCase() + engine.slice(1);
const label = (a: Agent) => modelLabel(a, props.choices, props.pickTexts.default);
const hint = (a: Agent) => label(a) === a.name.trim() ? '' : label(a); // a fresh model pick is named after its model
const shownName = (a: Agent) => a.name.trim() || props.texts.new_name;
const engineOptions = (a: Agent) => props.engines.includes(a.engine) || !a.engine ? props.engines : [...props.engines, a.engine];
const choicesOf = (a: Agent) => props.choices.find((c) => c.name === a.engine);

function modelGroups(a: Agent): PickGroup[] {
  return [{label: engineTitle(a.engine), options: modelOptions(choicesOf(a), a.model, props.pickTexts)}];
}

function effortGroups(a: Agent): PickGroup[] {
  const options = effortOptions(modelEfforts(choicesOf(a), a.model), a.effort, props.pickTexts);
  return [{label: props.texts.effort, options: options.length ? options : [{value: '', label: props.pickTexts.default}]}];
}

function setEngine(a: Agent, engine: string) {
  a.engine = engine;
  a.model = '';
  a.effort = '';
}

function setModel(a: Agent, model: string) {
  a.model = model;
  if (!modelEfforts(choicesOf(a), model).includes(a.effort)) a.effort = '';
}

function toggle(agentID: number) {
  open.value = open.value === agentID ? null : agentID;
}

// after a delete: the first chip, else the Coding agents' + Add, else the details' title
function focusAfterDelete() {
  const add = document.querySelector<HTMLButtonElement>(`#${CSS.escape(`${id}-add-button-coding`)}`);
  (document.querySelector<HTMLElement>(`#${CSS.escape(`${id}-chips`)} button`) ?? (add?.disabled ? null : add) ??
    document.querySelector<HTMLElement>(`#${CSS.escape(`${id}-details`)}`))?.focus();
}

function pushDraft(a: Omit<Agent, 'id'>): Agent {
  const draft = {...a, id: nextDraft--};
  working.value.agents.push(draft);
  return draft;
}

function addDraft(a: Omit<Agent, 'id'>) {
  const draft = pushDraft(a);
  open.value = draft.id;
  nextTick(() => document.querySelector<HTMLInputElement>(`#${CSS.escape(`${id}-name-${draft.id}`)}`)?.focus());
}

function duplicate(a: Agent) {
  addDraft({...a, name: copyName(a.name, props.texts.copy_name, working.value.agents)});
}

// tells the Repository defaults card (AgentRepoDefaults.vue) the saved agents, and the one just deleted
function announce(state: CardState, deleted?: {id: number, name: string}) {
  document.dispatchEvent(new CustomEvent('agent-profiles-changed', {detail: {state: cloneState(state), deleted}}));
}

function dropLocally(agentID: number) {
  const w = working.value;
  w.agents = w.agents.filter((a) => a.id !== agentID);
  w.lists.coding = w.lists.coding.filter((v) => v !== agentID);
  w.lists.reviewers = w.lists.reviewers.filter((v) => v !== agentID);
  if (open.value === agentID) open.value = null;
}

function deleteModal(a: Agent, uses: Uses, state: CardState): HTMLElement {
  const lines = deleteLines(uses, state, props.texts, lang, a.name);
  const p = (text: string, cls = 'tw-m-0 tw-mb-2') => html`<p class="${cls}">${text}</p>`;
  let body = lines.length ? p(props.texts.delete_used_in) + html`<ul class="tw-m-0 tw-mb-[10px] tw-pl-5 tw-text-text-light">${htmlRaw(lines.map((l) => html`<li>${l}</li>`).join(''))}</ul>` : p(props.texts.delete_not_used);
  if (state.agents.length === 1) body += p(props.texts.delete_last);
  return createElementFromHTML(html`
    <div class="ui g-modal-confirm modal agent-profiles-delete">
      <div class="header">${fill(props.texts.delete_header, a.name)}</div>
      <div class="content">${htmlRaw(body)}${htmlRaw(p(props.texts.delete_messages, 'tw-m-0 tw-text-[12.5px] tw-text-text-light-2'))}</div>
      <div class="actions">
        <button class="ui small cancel button">${props.texts.cancel}</button>
        <button class="ui small red ok button">${props.texts.delete}</button>
      </div>
    </div>`.trim());
}

async function remove(a: Agent) {
  if (a.id < 0) {
    dropLocally(a.id);
    await nextTick();
    focusAfterDelete();
    return;
  }
  const back = document.activeElement as HTMLElement | null;
  let deleted = false;
  refusal.value = null;
  busy.value = true;
  try {
    const res = await GET(`${props.url}/${a.id}/uses`);
    if (!res.ok) return await showRefusal(res);
    const {uses, state} = await res.json();
    if (!await confirmModal(deleteModal(a, uses, state))) return;
    const del = await POST(`${props.url}/${a.id}/delete`);
    if (!del.ok) return await showRefusal(del);
    const next: CardState = (await del.json()).state;
    working.value = mergeAfterDelete(saved.value, working.value, a.id, next);
    saved.value = cloneState(next);
    announce(next, {id: a.id, name: a.name});
    if (open.value === a.id) open.value = null;
    deleted = true;
  } catch {
    showErrorToast(fill(props.texts.not_saved, ''));
  } finally {
    busy.value = false;
    await nextTick(); // the fieldset takes its controls back first
    if (deleted) focusAfterDelete();
    else if (!focusRefusal()) back?.focus();
  }
}

// the name of the agent a refusal is about, when there is one
function focusRefusal(): boolean {
  const refused = refusal.value as Refusal | null; // showRefusal may have set it since the reset
  const input = refused && document.querySelector<HTMLElement>(`#${CSS.escape(`${id}-name-${refused.agent}`)}`);
  input?.focus();
  return Boolean(input);
}

async function showRefusal(res: Response) {
  let message = res.statusText;
  try {
    const body = await res.json();
    message = body.message ?? message;
    const agent = body.current?.agent;
    if (typeof agent === 'number' && byID(agent)) {
      open.value = agent;
      refusal.value = {agent, message};
      return;
    }
  } catch {} // not JSON: the status says it
  showErrorToast(fill(props.texts.not_saved, message));
}

async function save() {
  if (!canSave.value) return;
  saving.value = true;
  refusal.value = null;
  const was = open.value;
  const openName = was === null ? '' : byID(was)?.name.trim().toLowerCase();
  try {
    const res = await POST(props.url, {data: savePayload(saved.value, working.value)});
    if (!res.ok) return await showRefusal(res);
    const state: CardState = await res.json();
    saved.value = cloneState(state);
    working.value = cloneState(state);
    announce(state);
    open.value = was !== null && was > 0 ? (state.agents.some((a) => a.id === was) ? was : null) :
      state.agents.find((a) => a.name.toLowerCase() === openName)?.id ?? null; // a new agent's ID is the server's now
    showSuccessToast(props.texts.saved);
  } catch {
    showErrorToast(fill(props.texts.not_saved, ''));
  } finally {
    saving.value = false;
    await nextTick();
    focusRefusal();
  }
}

const pickLists = computed(() => [
  {key: 'coding' as const, title: props.texts.coding, help: props.texts.coding_help, add: props.texts.add_to_coding, remove: props.texts.remove_coding},
  {key: 'reviewers' as const, title: props.texts.reviewers, help: props.texts.reviewers_help, add: props.texts.add_to_reviewers, remove: props.texts.remove_reviewers},
]);

// the list's + Add, else row i's open button (the last row when i is past the end)
function focusInList(list: keyof Lists, i: number) {
  const add = document.querySelector<HTMLButtonElement>(`#${CSS.escape(`${id}-add-button-${list}`)}`);
  const rows = document.querySelectorAll<HTMLElement>(`#${CSS.escape(`${id}-rows-${list}`)} .agent-card-open`);
  (add && !add.disabled ? add : rows[Math.min(i, rows.length - 1)])?.focus();
}

async function takeOut(list: keyof Lists, i: number) {
  const ids = working.value.lists[list];
  ids.splice(i, 1);
  await nextTick();
  const rows = document.querySelectorAll<HTMLElement>(`#${CSS.escape(`${id}-rows-${list}`)} .agent-card-open`);
  (rows[Math.min(i, rows.length - 1)] ?? document.querySelector<HTMLElement>(`#${CSS.escape(`${id}-add-button-${list}`)}`))?.focus();
}

function move(list: keyof Lists, i: number, by: number) {
  const ids = working.value.lists[list];
  [ids[i], ids[i + by]] = [ids[i + by], ids[i]];
}

const addable = (list: keyof Lists) => working.value.agents.filter((a) => !working.value.lists[list].includes(a.id));
const connected = shallowRef(props.connected);
const addModels = computed(() => props.choices.filter((c) => connected.value.includes(c.name) && c.models.length));
const onConnections = (e: Event) => connected.value = (e as CustomEvent<{connected: string[]}>).detail.connected;

async function toggleAdd(list: keyof Lists) {
  addOpen.value = addOpen.value === list ? null : list;
  if (addOpen.value) {
    await nextTick();
    document.querySelector<HTMLElement>(`#${CSS.escape(`${id}-add-${list}`)} [role=menuitem]`)?.focus();
  }
}

async function addTo(list: keyof Lists, agentID: number) {
  working.value.lists[list].push(agentID);
  open.value = agentID;
  addOpen.value = null;
  await nextTick();
  focusInList(list, working.value.lists[list].length - 1);
}

function addModel(list: keyof Lists, engine: string, m: ModelChoice) {
  addTo(list, pushDraft(modelAgent(engine, m, working.value.agents)).id);
}

function addMenuKey(e: KeyboardEvent, list: keyof Lists) {
  const items = Array.from(document.querySelectorAll<HTMLElement>(`#${CSS.escape(`${id}-add-${list}`)} [role=menuitem]`));
  const at = items.indexOf(document.activeElement as HTMLElement);
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    items[(at + (e.key === 'ArrowDown' ? 1 : items.length - 1)) % items.length]?.focus();
  } else if (e.key === 'Escape') {
    e.preventDefault();
    addOpen.value = null;
    document.querySelector<HTMLElement>(`#${CSS.escape(`${id}-add-button-${list}`)}`)?.focus();
  }
}

function closeAdd(e: Event) {
  if (addOpen.value && !(e.target as Element).closest?.('.agent-profiles-dd, .agent-card-add')) addOpen.value = null;
}

function beforeUnload(e: BeforeUnloadEvent) {
  if (dirty.value) e.preventDefault();
}

onMounted(() => {
  document.body.addEventListener('click', closeAdd);
  document.addEventListener('agent-connections-changed', onConnections);
  window.addEventListener('beforeunload', beforeUnload);
});
onBeforeUnmount(() => {
  document.body.removeEventListener('click', closeAdd);
  document.removeEventListener('agent-connections-changed', onConnections);
  window.removeEventListener('beforeunload', beforeUnload);
});
</script>

<template>
  <fieldset class="agent-card tw-border-0 tw-p-0 tw-m-0 tw-min-w-0" :disabled="saving || busy">
    <p v-if="!engines.length" class="help">{{ texts.no_engines }}</p>
    <div class="agent-card-cols">
      <div v-for="l in pickLists" :key="l.key" class="tw-min-w-0">
        <p :id="`${id}-title-${l.key}`" class="agent-card-lt">{{ l.title }}</p>
        <p class="agent-card-help">{{ l.help }}</p>
        <ol v-if="working.lists[l.key].length" :id="`${id}-rows-${l.key}`" class="agent-card-rows" :aria-labelledby="`${id}-title-${l.key}`">
          <li v-for="(agentID, i) in working.lists[l.key]" :key="agentID" class="agent-card-row" :class="{sel: open === agentID, new: agentID < 0}">
            <span class="agent-card-n" aria-hidden="true">{{ i + 1 }}</span>
            <button type="button" class="agent-card-open" :aria-pressed="open === agentID" :aria-controls="open === agentID ? `${id}-edit` : undefined" @click="toggle(agentID)">
              <span class="agent-eng" :class="{claude: byID(agentID)!.engine === 'claude'}" aria-hidden="true">{{ engineLetter(byID(agentID)!.engine) }}</span>
              <span class="agent-card-nm">{{ shownName(byID(agentID)!) }}</span>
              <span v-if="hint(byID(agentID)!)" class="agent-card-hint">{{ hint(byID(agentID)!) }}</span>
            </button>
            <span v-if="l.key === 'coding' && i === 0" class="agent-profiles-badge default">{{ texts.badge_default }}</span>
            <span v-if="agentID < 0" class="agent-profiles-badge new">{{ texts.badge_new }}</span>
            <span class="tw-flex">
              <button type="button" class="agent-card-ib" :disabled="i === 0" :aria-label="fill(texts.move_up, shownName(byID(agentID)!))" @click="move(l.key, i, -1)">↑</button>
              <button type="button" class="agent-card-ib" :disabled="i === working.lists[l.key].length - 1" :aria-label="fill(texts.move_down, shownName(byID(agentID)!))" @click="move(l.key, i, 1)">↓</button>
              <button type="button" class="agent-card-ib" :aria-label="fill(l.remove, shownName(byID(agentID)!))" @click="takeOut(l.key, i)">✕</button>
            </span>
          </li>
        </ol>
        <div class="tw-relative">
          <button
            :id="`${id}-add-button-${l.key}`" type="button" class="agent-profiles-btn agent-card-add" :aria-label="l.add" aria-haspopup="menu" :aria-expanded="addOpen === l.key"
            :disabled="working.lists[l.key].length >= limit || (!addable(l.key).length && !addModels.length)" @click="toggleAdd(l.key)"
          >
            + {{ texts.add }}
          </button>
          <div v-if="addOpen === l.key" :id="`${id}-add-${l.key}`" class="agent-profiles-dd agent-card-menu" role="menu" :aria-label="l.add" @keydown="addMenuKey($event, l.key)">
            <div v-if="addable(l.key).length" role="group" :aria-label="texts.add_agents">
              <div class="agent-card-mh" aria-hidden="true">{{ texts.add_agents }}</div>
              <button v-for="a in addable(l.key)" :key="a.id" type="button" class="agent-profiles-it" role="menuitem" @click="addTo(l.key, a.id)">
                <span class="agent-eng" :class="{claude: a.engine === 'claude'}" aria-hidden="true">{{ engineLetter(a.engine) }}</span>
                <span class="gt-ellipsis">{{ shownName(a) }}</span>
                <small>{{ label(a) }}</small>
              </button>
            </div>
            <div v-for="c in addModels" :key="c.name" role="group" :aria-label="fill(texts.add_models, engineTitle(c.name))">
              <div class="agent-card-mh" aria-hidden="true">
                <span class="agent-eng" :class="{claude: c.name === 'claude'}">{{ engineLetter(c.name) }}</span>{{ fill(texts.add_models, engineTitle(c.name)) }}
              </div>
              <button v-for="m in c.models" :key="m.id" type="button" class="agent-profiles-it" role="menuitem" @click="addModel(l.key, c.name, m)">
                <span class="gt-ellipsis">{{ m.name || m.id }}</span>
              </button>
            </div>
          </div>
        </div>
        <p v-if="working.lists[l.key].length >= limit" class="help">{{ fill(texts.at_limit, limit) }}</p>
      </div>
    </div>

    <div class="agent-card-details">
      <p :id="`${id}-details`" class="agent-card-lt" tabindex="-1">{{ texts.details }}</p>
      <p class="agent-card-help">{{ texts.details_help }}</p>
      <div v-if="working.agents.length" :id="`${id}-chips`" class="agent-card-chips" role="group" :aria-labelledby="`${id}-details`">
        <button
          v-for="a in working.agents" :key="a.id" type="button" class="agent-card-chip" :class="{sel: open === a.id}" :aria-pressed="open === a.id"
          :aria-controls="open === a.id ? `${id}-edit` : undefined" @click="toggle(a.id)"
        >
          <span class="agent-eng" :class="{claude: a.engine === 'claude'}" aria-hidden="true">{{ engineLetter(a.engine) }}</span>
          <span class="gt-ellipsis">{{ shownName(a) }}</span>
          <span v-for="b in badges(a.id, working.lists)" :key="b" class="agent-profiles-badge" :class="b">{{ texts[`badge_${b}`] }}</span>
        </button>
      </div>
      <p v-else class="agent-card-help">{{ texts.no_agents }}</p>
      <template v-for="a in working.agents" :key="a.id">
        <div v-if="open === a.id" :id="`${id}-edit`" class="agent-card-edit" role="group" :aria-label="shownName(a)">
          <div class="agent-card-grid">
            <div>
              <label class="agent-card-label" :for="`${id}-name-${a.id}`">{{ texts.name }}</label>
              <input :id="`${id}-name-${a.id}`" v-model="a.name" class="agent-profiles-in" :aria-invalid="Boolean(nameError(a, working.agents))" autocomplete="off">
            </div>
            <div>
              <label class="agent-card-label" :for="`${id}-engine-${a.id}`">{{ texts.engine }}</label>
              <div class="tw-relative">
                <select :id="`${id}-engine-${a.id}`" class="agent-profiles-in agent-profiles-select" :value="a.engine" @change="setEngine(a, ($event.target as HTMLSelectElement).value)">
                  <option v-for="e in engineOptions(a)" :key="e" :value="e">{{ engineTitle(e) }}</option>
                </select>
                <SvgIcon name="octicon-triangle-down" :size="14" class="agent-profiles-car"/>
              </div>
            </div>
            <div>
              <span class="agent-card-label" aria-hidden="true">{{ texts.model }}</span>
              <AgentPickMenu
                class="tw-w-full" downward button-class="agent-profiles-in agent-profiles-pick" :groups="modelGroups(a)" :value="a.model" :label="texts.model"
                :filter-placeholder="texts.model_filter" :none-text="texts.model_none" @pick="setModel(a, $event)"
              />
            </div>
            <div>
              <span class="agent-card-label" aria-hidden="true">{{ texts.effort }}</span>
              <AgentPickMenu
                class="tw-w-full" downward button-class="agent-profiles-in agent-profiles-pick" :groups="effortGroups(a)" :value="a.effort" :label="texts.effort"
                :filter-placeholder="texts.effort_filter" :none-text="texts.model_none" :disabled="effortGroups(a)[0].options.length < 2" @pick="a.effort = $event"
              />
            </div>
          </div>
          <p v-if="nameError(a, working.agents)" class="agent-profiles-err">{{ fill(texts[nameError(a, working.agents)], maxName) }}</p>
          <label class="agent-card-label tw-mt-[10px]" :for="`${id}-ins-${a.id}`">{{ texts.instructions }}</label>
          <textarea
            :id="`${id}-ins-${a.id}`" v-model="a.instructions" class="agent-profiles-in agent-card-ta" :placeholder="texts.instructions_placeholder"
            :aria-describedby="a.instructions ? `${id}-cnt-${a.id}` : undefined"
          />
          <p v-if="a.instructions" :id="`${id}-cnt-${a.id}`" class="agent-card-cnt" :class="{'tw-text-red': runes(a.instructions) > maxInstructions}">
            {{ fill(texts.count, runes(a.instructions).toLocaleString(), maxInstructions.toLocaleString()) }}
          </p>
          <p v-if="refusal?.agent === a.id" class="agent-profiles-err" role="alert">{{ refusal.message }}</p>
          <div class="tw-flex tw-items-center tw-gap-2 tw-mt-[10px]">
            <span class="agent-card-used">{{ usedIn(a.id, working.lists, texts, lang) }}</span>
            <span class="tw-flex-1"/>
            <button type="button" class="agent-profiles-btn" @click="duplicate(a)">{{ texts.duplicate }}</button>
            <button type="button" class="agent-profiles-btn danger" @click="remove(a)">{{ texts.delete }}</button>
          </div>
        </div>
      </template>
    </div>

    <div class="agent-card-save">
      <span class="agent-card-help tw-m-0" aria-live="polite">{{ summary }}</span>
      <button type="button" class="ui small primary button tw-m-0" :class="{loading: saving}" :disabled="!canSave" @click="save()">{{ texts.save }}</button>
    </div>
  </fieldset>
</template>
