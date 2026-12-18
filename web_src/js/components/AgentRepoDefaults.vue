<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, useId} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentPickMenu from './AgentPickMenu.vue';
import {GET, POST} from '../modules/fetch.ts';
import {showErrorToast, showSuccessToast} from '../modules/toast.ts';
import {engineLetter, fill, modelLabel, tileClass, type Agent, type CardState, type Lists, type Texts} from '../features/agents/agent-profiles.ts';
import type {EngineChoices, PickTexts} from '../features/agents/model-choices.ts';
import {
  cloneRows, codingOptions, maxReviewers, mergeRows, reviewerChoices, reviewerSummary, rowError, rowsDirty, rowsPayload,
  textParts, toggleReviewer, type Row,
} from '../features/agents/repo-defaults.ts';

const props = defineProps<{
  url: string,
  initial: Row[],
  agents: CardState,
  choices: EngineChoices[],
  pickTexts: PickTexts,
  texts: Texts,
}>();

const id = useId();
const lang = document.documentElement.lang;
const saved = ref<Row[]>(cloneRows(props.initial));
const working = ref<Row[]>(cloneRows(props.initial));
const agents = ref<Agent[]>(props.agents.agents);
const lists = ref<Lists>(props.agents.lists);
const open = shallowRef<number | null>(null);
const saving = shallowRef(false);
type Refusal = {repo: number, message: string};
const refusal = shallowRef<Refusal | null>(null);

const searchOpen = shallowRef(false);
const query = shallowRef('');
type Hit = {id: number, repository: string};
const hits = ref<Hit[]>([]);
const searchState = shallowRef<'' | 'loading' | 'failed'>('');
let searchSeq = 0;

const dirty = computed(() => rowsDirty(saved.value, working.value));
const canSave = computed(() => dirty.value && working.value.every((r) => !rowError(r)) && !saving.value);
const byID = (agentID: number) => agents.value.find((a) => a.id === agentID);
const label = (a: Agent) => modelLabel(a, props.choices, props.pickTexts.default);
const firstCoding = computed(() => lists.value.coding.map(byID).find(Boolean));
const options = computed(() => codingOptions(agents.value, lists.value, props.texts, label));
const yourReviewers = computed(() => lists.value.reviewers.slice(0, maxReviewers).map(byID).filter(Boolean).map((a) => a!.name).join(', '));
const helpParts = computed(() => textParts(props.texts.coding_help, props.texts.your_default));
const shownHits = computed(() => hits.value.filter((h) => working.value.every((r) => r.repo_id !== h.id)));

function toggle(repoID: number) {
  open.value = open.value === repoID ? null : repoID;
}

function setCoding(row: Row, value: string) {
  row.coding_agent = Number(value);
}

function setOnly(row: Row, only: boolean) {
  if (only === Boolean(row.reviewers)) return;
  row.reviewers = only ? lists.value.reviewers.slice(0, maxReviewers).filter((v) => byID(v)) : null;
}

function tick(row: Row, agentID: number, on: boolean) {
  row.reviewers = toggleReviewer(row, agentID, on, reviewerChoices(row, agents.value, lists.value));
}

const atLimit = (row: Row, agentID: number) => Boolean(row.reviewers && row.reviewers.length >= maxReviewers && !row.reviewers.includes(agentID));

function remove(row: Row) {
  working.value = working.value.filter((r) => r.repo_id !== row.repo_id);
  if (open.value === row.repo_id) open.value = null;
}

function warnings(row: Row) {
  const out: ReturnType<typeof textParts>[] = [];
  if (row.coding_gone) {
    const first = firstCoding.value;
    out.push(first ? textParts(props.texts.coding_gone, row.coding_gone, first.name) : textParts(props.texts.coding_gone_no_default, row.coding_gone));
  }
  if (row.reviewers_gone) out.push(textParts(props.texts.reviewers_gone, row.reviewers_gone));
  return out;
}

async function search() {
  const mine = ++searchSeq;
  searchState.value = 'loading';
  try {
    const res = await GET(`${props.url}/search?q=${encodeURIComponent(query.value.trim())}`);
    if (!res.ok) throw new Error(String(res.status));
    const found: Hit[] = await res.json();
    if (mine !== searchSeq) return;
    hits.value = found;
    searchState.value = '';
  } catch {
    if (mine === searchSeq) searchState.value = 'failed';
  }
}

let searchTimer: ReturnType<typeof setTimeout> | undefined;
function typed() {
  clearTimeout(searchTimer);
  searchTimer = setTimeout(search, 250);
}

async function toggleSearch(show = !searchOpen.value) {
  searchOpen.value = show;
  if (!show) return;
  query.value = '';
  search();
  await nextTick();
  document.querySelector<HTMLInputElement>(`#${CSS.escape(`${id}-search`)}`)?.focus();
}

function addRepo(hit: Hit) {
  working.value.push({repo_id: hit.id, repository: hit.repository, coding_agent: 0, reviewers: null});
  searchOpen.value = false;
  open.value = hit.id;
  nextTick(() => document.querySelector<HTMLElement>(`#${CSS.escape(`${id}-row-${hit.id}`)}`)?.focus());
}

function searchKey(e: KeyboardEvent) {
  const items = Array.from(document.querySelectorAll<HTMLElement>(`#${CSS.escape(`${id}-hits`)} [role=menuitem]`));
  const at = items.indexOf(document.activeElement as HTMLElement);
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    const down = e.key === 'ArrowDown';
    items[at < 0 ? (down ? 0 : items.length - 1) : (at + (down ? 1 : items.length - 1)) % items.length]?.focus();
  } else if (e.key === 'Escape') {
    e.preventDefault();
    searchOpen.value = false;
    document.querySelector<HTMLElement>(`#${CSS.escape(`${id}-add`)}`)?.focus();
  }
}

function closeSearch(e: Event) {
  if (searchOpen.value && !(e.target as Element).closest?.('.agent-repo-addwrap')) searchOpen.value = false;
}

async function showRefusal(res: Response) {
  let message = res.statusText;
  try {
    const body = await res.json();
    message = body.message ?? message;
    const repo = body.current?.repo;
    if (typeof repo === 'number' && working.value.some((r) => r.repo_id === repo)) {
      open.value = repo;
      refusal.value = {repo, message};
      return;
    }
  } catch {} // not JSON: the status says it
  showErrorToast(fill(props.texts.not_saved, message));
}

async function save() {
  if (!canSave.value) return;
  saving.value = true;
  refusal.value = null;
  const started = refreshSeq;
  try {
    const res = await POST(props.url, {data: rowsPayload(saved.value, working.value)});
    if (!res.ok) return await showRefusal(res);
    const {rows} = await res.json();
    const raced = refreshSeq !== started; // an agent was deleted while it was on its way: its rows may predate that
    refreshSeq++; // a read still on its way started before the save answered
    saved.value = cloneRows(rows);
    working.value = cloneRows(rows);
    showSuccessToast(props.texts.saved);
    if (raced) refresh();
    else gone = new Map();
  } catch {
    showErrorToast(fill(props.texts.not_saved, ''));
  } finally {
    saving.value = false;
  }
}

let refreshSeq = 0; // only the latest read applies, and none older than a save's answer
let gone = new Map<number, string>(); // the agents deleted since the last read applied, in the order they went

// reads the rows again after a delete, which fell some back, keeping the card's unsaved changes
async function refresh() {
  const mine = ++refreshSeq;
  try {
    const res = await GET(props.url);
    if (!res.ok) throw new Error(String(res.status));
    const {rows} = await res.json();
    if (mine !== refreshSeq) return;
    working.value = mergeRows(saved.value, working.value, rows, agents.value, gone);
    gone = new Map();
    saved.value = cloneRows(rows);
  } catch {
    showErrorToast(fill(props.texts.not_saved, ''));
  }
}

// the Your agents card's changes (AgentProfiles.vue): its agents, and after a delete the rows the server fell back
async function agentsChanged(e: Event) {
  const {state, deleted} = (e as CustomEvent<{state: CardState, deleted?: {id: number, name: string}}>).detail;
  agents.value = state.agents;
  lists.value = state.lists;
  if (!deleted) return;
  gone.set(deleted.id, deleted.name);
  await refresh();
}

function beforeUnload(e: BeforeUnloadEvent) {
  if (dirty.value) e.preventDefault();
}

onMounted(() => {
  document.addEventListener('agent-profiles-changed', agentsChanged);
  document.body.addEventListener('click', closeSearch);
  window.addEventListener('beforeunload', beforeUnload);
});
onBeforeUnmount(() => {
  document.removeEventListener('agent-profiles-changed', agentsChanged);
  document.body.removeEventListener('click', closeSearch);
  window.removeEventListener('beforeunload', beforeUnload);
});
</script>

<template>
  <fieldset class="tw-border-0 tw-p-0 tw-m-0 tw-min-w-0" :disabled="saving">
    <div v-if="working.length" class="agent-profiles-list">
      <template v-for="row in working" :key="row.repo_id">
        <button
          :id="`${id}-row-${row.repo_id}`" type="button" class="agent-repo-row" :class="{open: open === row.repo_id}" :aria-expanded="open === row.repo_id"
          :aria-controls="`${id}-edit-${row.repo_id}`" @click="toggle(row.repo_id)"
        >
          <SvgIcon name="octicon-repo" :size="14" class="tw-text-text-light-3"/>
          <b class="gt-ellipsis">{{ row.repository }}</b>
          <span v-if="byID(row.coding_agent)" class="agent-repo-coding">
            <span class="agent-eng" :class="tileClass(byID(row.coding_agent)!.engine, Boolean(byID(row.coding_agent)!.model_server))" aria-hidden="true">{{ engineLetter(byID(row.coding_agent)!.engine) }}</span>
            <span class="gt-ellipsis">{{ byID(row.coding_agent)!.name }}</span>
          </span>
          <span v-else class="agent-repo-coding tw-text-text-light-2">{{ texts.your_default }}</span>
          <span class="agent-profiles-mdl gt-ellipsis">{{ reviewerSummary(row, texts, lang) }}</span>
          <span class="agent-profiles-chev" aria-hidden="true">{{ open === row.repo_id ? '▾' : '▸' }}</span>
        </button>
        <div v-if="open === row.repo_id" :id="`${id}-edit-${row.repo_id}`" class="agent-profiles-edit">
          <div class="tw-max-w-[420px] tw-mb-[14px]">
            <span class="agent-profiles-label" aria-hidden="true">{{ texts.coding_agent }}</span>
            <AgentPickMenu
              class="tw-w-full" downward show-hint button-class="agent-profiles-in agent-profiles-pick" :groups="[{label: texts.coding_agent, options}]"
              :value="String(byID(row.coding_agent) ? row.coding_agent : 0)" :label="texts.coding_agent" :filter-placeholder="texts.agent_filter"
              :none-text="texts.agent_none" @pick="setCoding(row, $event)"
            />
            <p class="agent-profiles-help tw-mt-1">
              <template v-for="(part, i) in helpParts" :key="i"><b v-if="part.value" class="tw-font-medium tw-text-text-light">{{ part.text }}</b><template v-else>{{ part.text }}</template></template>
            </p>
          </div>
          <div role="radiogroup" :aria-labelledby="`${id}-rev-${row.repo_id}`">
            <span :id="`${id}-rev-${row.repo_id}`" class="agent-profiles-label">{{ texts.reviewers }}</span>
            <label class="agent-repo-radio">
              <input type="radio" :name="`${id}-mode-${row.repo_id}`" :checked="!row.reviewers" @change="setOnly(row, false)">
              <span>{{ texts.your_reviewers }}<span v-if="yourReviewers" class="agent-profiles-help tw-block tw-m-0">{{ yourReviewers }}</span></span>
            </label>
            <label class="agent-repo-radio">
              <input type="radio" :name="`${id}-mode-${row.repo_id}`" :checked="Boolean(row.reviewers)" @change="setOnly(row, true)">
              <span>{{ texts.only_these }}</span>
            </label>
            <div class="tw-pl-6">
              <label v-for="a in reviewerChoices(row, agents, lists)" :key="a.id" class="agent-repo-chk">
                <input
                  type="checkbox" :checked="Boolean(row.reviewers?.includes(a.id))" :disabled="atLimit(row, a.id)"
                  @change="tick(row, a.id, ($event.target as HTMLInputElement).checked)"
                >
                <span class="agent-eng" :class="tileClass(a.engine, Boolean(a.model_server))" aria-hidden="true">{{ engineLetter(a.engine) }}</span>
                <span class="gt-ellipsis">{{ a.name }}</span>
                <small>{{ label(a) }}</small>
              </label>
              <p v-if="row.reviewers && row.reviewers.length >= maxReviewers" class="agent-profiles-help">{{ fill(texts.only_limit, maxReviewers) }}</p>
            </div>
            <p v-if="rowError(row)" class="agent-profiles-err">{{ fill(texts[rowError(row)], maxReviewers) }}</p>
          </div>
          <p v-if="refusal?.repo === row.repo_id" class="agent-profiles-err" role="alert">{{ refusal.message }}</p>
          <div class="tw-flex tw-gap-2 tw-mt-3">
            <button type="button" class="agent-profiles-btn danger" @click="remove(row)">{{ texts.remove }}</button>
          </div>
        </div>
        <div v-for="(parts, i) in warnings(row)" :key="i" class="agent-repo-warn" role="status">
          <template v-for="(part, j) in parts" :key="j"><b v-if="part.value">{{ part.text }}</b><template v-else>{{ part.text }}</template></template>
        </div>
      </template>
    </div>
    <p v-else class="agent-profiles-help">{{ texts.empty }}</p>
    <span class="agent-profiles-addwrap agent-repo-addwrap">
      <button :id="`${id}-add`" type="button" class="agent-profiles-btn" aria-haspopup="menu" :aria-expanded="searchOpen" @click="toggleSearch()">{{ texts.add }}</button>
      <div v-if="searchOpen" class="agent-profiles-dd" @keydown="searchKey">
        <input
          :id="`${id}-search`" v-model="query" class="agent-profiles-in tw-mb-1" autocomplete="off" :placeholder="texts.search" :aria-label="texts.search"
          @input="typed()" @keydown.enter.prevent="shownHits[0] && addRepo(shownHits[0])"
        >
        <div :id="`${id}-hits`" role="menu" :aria-label="texts.add">
          <button v-for="h in shownHits" :key="h.id" type="button" class="agent-profiles-it" role="menuitem" @click="addRepo(h)">
            <SvgIcon name="octicon-repo" :size="14" class="tw-text-text-light-3"/>
            <span class="gt-ellipsis">{{ h.repository }}</span>
          </button>
        </div>
        <p v-if="searchState === 'failed'" class="agent-profiles-help tw-m-2">{{ texts.search_failed }}</p>
        <p v-else-if="searchState === '' && !shownHits.length" class="agent-profiles-help tw-m-2">{{ texts.search_none }}</p>
      </div>
    </span>
    <div class="tw-mt-[14px]">
      <button type="button" class="ui primary button" :class="{loading: saving}" :disabled="!canSave" @click="save()">{{ texts.save }}</button>
    </div>
  </fieldset>
</template>
