<script lang="ts" setup>
import {computed, onBeforeUnmount, shallowRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET} from '../modules/fetch.ts';
import {localUserSettings} from '../modules/user-settings.ts';
import {engineLetter, engineName, tileClass} from '../features/agents/agent-profiles.ts';
import {
  agentLabel, agentLine, ago, dot, duration, flatten, groups, headline, loadPrevious, mergePrevious, metaLine, minutes, ranFor, stateWord, subAgentName, turnHead,
  type AgentsUsed, type SubAgent, type SubAgentRow,
} from '../features/agents/agents-used.ts';

// The task page's Agents card, folded to a line: the sub-agents working now, the task's own agents, and the finished
// sub-agents by turn, 20 and then every page. A sub-agent's row opens it beside the chat.
const props = defineProps<{agents: AgentsUsed, texts: Record<string, string>, agentsUrl: string, unfold: boolean}>(); // unfold: a link named one the task doesn't have
const emit = defineEmits<{open: [seq: number, from: HTMLElement]}>();

const pageSize = 50; // the route's most, services/anorak MaxSubAgentsPage
const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

const open = shallowRef(localUserSettings.getBoolean('agent-task-agents-open'));
watch(open, (v) => localUserSettings.setBoolean('agent-task-agents-open', v));
watch(() => props.unfold, (on) => { if (on) open.value = true }, {immediate: true});
const previousOpen = shallowRef(false);

const subs = computed(() => props.agents.sub_agents);
const head = computed(() => headline(props.agents));
const working = computed(() => flatten(subs.value.running));
const agentRunning = computed(() => props.agents.agents.some((a) => a.running));

// Show all: every page, under the state's first, read again when the list grew or a turn ended meanwhile
const loaded = shallowRef<SubAgent[] | null>(null);
let wanted = false; // Show all was asked for, so a change reads the pages again, also one while they load
const loading = shallowRef(false);
const loadFailed = shallowRef(false);
let reads = 0;
async function showAll() {
  const read = ++reads; // a newer read wins over one still loading
  wanted = true;
  loading.value = true;
  loadFailed.value = false;
  try {
    const tops = await loadPrevious(GET, props.agentsUrl, pageSize);
    if (read !== reads) return;
    if (tops) loaded.value = tops;
    else loadFailed.value = true;
  } catch {
    if (read === reads) loadFailed.value = true;
  } finally {
    if (read === reads) loading.value = false;
  }
}
watch([() => subs.value.previous_total, agentRunning], () => { if (wanted) showAll() });
const previous = computed(() => (loaded.value ? mergePrevious(subs.value.previous, loaded.value) : subs.value.previous));
const previousGroups = computed(() => groups(previous.value));
const more = computed(() => Math.max(0, subs.value.previous_total - previous.value.length));

// the time running ones have run, and a running agent's time worked, count up while the card is open
const now = shallowRef(Date.now());
const readAt = shallowRef(Date.now()); // when the state was read, which worked_seconds counts to
watch(() => props.agents, () => { readAt.value = Date.now(); now.value = readAt.value });
let clock: ReturnType<typeof setInterval> | null = null;
watch([open, () => working.value.length > 0 || agentRunning.value], ([isOpen, ticking]) => {
  if (clock) clearInterval(clock);
  now.value = Date.now();
  clock = isOpen ? setInterval(() => { now.value = Date.now() }, ticking ? 1000 : 30000) : null; // idle, only the ages move
}, {immediate: true});
onBeforeUnmount(() => { if (clock) clearInterval(clock) });

const worked = (a: AgentsUsed['agents'][number]) => a.worked_seconds + (a.running ? Math.max(0, Math.floor((now.value - readAt.value) / 1000)) : 0);
const lastWorked = (a: AgentsUsed['agents'][number]) => (a.running ? props.texts.agents_now : ago(now.value - Date.parse(a.last_active)));
const ran = (sa: SubAgent) => (sa.status === 'running' ? duration : minutes)(ranFor(sa, now.value)); // live to the second, finished to the minute
const openRow = (row: SubAgentRow, e: MouseEvent) => emit('open', row.sa.seq, e.currentTarget as HTMLElement);
</script>

<template>
  <aside v-if="agents.agents.length || subs.total" class="agent-used" :aria-label="texts.agents_title">
    <details class="agent-used-card" :open="open" @toggle="open = ($event.target as HTMLDetailsElement).open">
      <summary class="agent-used-top agent-side-handle">
        <SvgIcon name="octicon-dependabot" :size="13"/>
        <span class="agent-used-title">{{ texts.agents_title }}</span>
        <span class="agent-used-count">
          ·
          <template v-if="'working' in head"><span class="agent-used-pulse" aria-hidden="true"/> {{ format(texts.agents_working, head.working) }}</template>
          <template v-else>{{ format(texts.agents_used, head.used) }}</template>
        </span>
        <span class="tw-flex-1"/>
        <SvgIcon name="octicon-chevron-down" :size="13" class="agent-used-chevron"/>
      </summary>

      <template v-if="working.length">
        <div class="agent-used-sec">{{ texts.agents_working_now }}</div>
        <button v-for="row in working" :key="row.sa.seq" type="button" class="agent-used-row" :data-sub="row.sa.seq" :style="{'--depth': row.depth}" @click="openRow(row, $event)">
          <span class="agent-eng" :class="tileClass(row.sa.engine)" aria-hidden="true">{{ engineLetter(row.sa.engine) }}<i :class="dot(row.sa)"/></span>
          <span class="agent-used-what">
            <span class="agent-used-name">{{ subAgentName(row.sa, texts) }}</span>
            <span class="agent-used-meta">{{ metaLine(row.sa, texts, row.sa.status === 'running') }}</span>
          </span>
          <span class="tw-sr-only">{{ stateWord(row.sa, texts) }}</span>
          <span v-if="row.sa.status !== 'launched'" class="agent-used-time">{{ ran(row.sa) }}</span>
        </button>
      </template>

      <div class="agent-used-sec">{{ texts.agents_this_task }}</div>
      <div v-for="a in agents.agents" :key="`${a.id}:${a.engine}:${a.model}:${a.effort}:${a.model_server}`" class="agent-used-row">
        <span class="agent-eng" :class="tileClass(a.engine)" aria-hidden="true">{{ engineLetter(a.engine) }}</span>
        <span class="agent-used-what">
          <span class="agent-used-name">
            <span class="gt-ellipsis">{{ agentLabel(a, texts, engineName) }}</span>
            <span v-for="role in a.roles" :key="role" class="agent-used-role">{{ texts[`agents_role_${role}`] }}</span>
          </span>
          <span class="agent-used-meta">{{ agentLine(a, texts, engineName, worked(a)) }}</span>
        </span>
        <span class="agent-used-time">{{ lastWorked(a) }}</span>
      </div>

      <div v-if="!subs.total" class="agent-used-empty">{{ texts.agents_none }}</div>
      <template v-else-if="subs.previous_total">
        <button type="button" class="agent-used-fold" :aria-expanded="previousOpen" @click="previousOpen = !previousOpen">
          <SvgIcon name="octicon-dependabot" :size="13"/>
          {{ texts.agents_previous }} <span class="agent-used-faint">· {{ subs.previous_total }}</span>
          <span class="tw-flex-1"/>
          <SvgIcon :name="previousOpen ? 'octicon-chevron-down' : 'octicon-chevron-right'" :size="13"/>
        </button>
        <template v-if="previousOpen">
          <template v-for="g in previousGroups" :key="g.turn">
            <div class="agent-used-turn">{{ turnHead(g, texts, engineName) }}</div>
            <button v-for="row in g.rows" :key="row.sa.seq" type="button" class="agent-used-row" :data-sub="row.sa.seq" :style="{'--depth': row.depth}" @click="openRow(row, $event)">
              <span class="agent-eng" :class="tileClass(row.sa.engine)" aria-hidden="true">{{ engineLetter(row.sa.engine) }}<i :class="dot(row.sa)"/></span>
              <span class="agent-used-what">
                <span class="agent-used-name">{{ subAgentName(row.sa, texts) }}</span>
                <span class="agent-used-meta">{{ metaLine(row.sa, texts, false) }}</span>
              </span>
              <span class="tw-sr-only">{{ stateWord(row.sa, texts) }}</span>
              <span v-if="row.sa.status !== 'launched'" class="agent-used-time">{{ ran(row.sa) }}</span>
            </button>
          </template>
          <div v-if="more || loadFailed" class="agent-used-empty">
            <template v-if="loadFailed">{{ texts.agents_load_failed }} · </template>
            <template v-else>{{ format(texts.agents_more, more) }} · </template>
            <button type="button" class="agent-used-link" :disabled="loading" @click="showAll">{{ texts.agents_show_all }}</button>
          </div>
        </template>
      </template>
    </details>
  </aside>
</template>

<style scoped>
/* sizes from docs/anorak/design/agents/agents-used.html, scene 1 */
.agent-used-card {
  padding: 10px 10px 8px;
  border: 1px solid var(--color-secondary);
  border-radius: 8px;
  background: var(--color-box-body);
  font-size: 12.5px;
  line-height: 1.45;
}

.agent-used-top {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0 2px;
  cursor: pointer;
  list-style: none;
  color: var(--color-text-light-2);
}

.agent-used-card[open] > .agent-used-top {
  margin-bottom: 6px;
}

.agent-used-top::-webkit-details-marker {
  display: none;
}

.agent-used-title {
  font: var(--font-weight-semibold) 11px/1 var(--fonts-regular);
  letter-spacing: 0.04em;
  text-transform: uppercase;
}

.agent-used-count {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 11px;
  line-height: 1;
  color: var(--color-text-light-3);
}

.agent-used-pulse {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--color-blue);
}

.agent-used-card[open] .agent-used-chevron {
  transform: rotate(180deg);
}

.agent-used-sec {
  margin: 10px 4px 3px;
  font: var(--font-weight-semibold) 10px/1 var(--fonts-regular);
  letter-spacing: 0.08em;
  text-transform: uppercase;
  color: var(--color-text-light-3);
}

.agent-used-row {
  display: grid;
  grid-template-columns: 20px minmax(0, 1fr) auto;
  gap: 8px;
  align-items: center;
  width: 100%;
  padding: 5px 6px 5px calc(6px + var(--depth, 0) * 28px); /* one started by another sits a tile in */
  border: 0;
  border-radius: 6px;
  background: none;
  color: inherit;
  font: inherit;
  text-align: start;
}

button.agent-used-row {
  cursor: pointer;
}

button.agent-used-row:hover {
  background: var(--color-hover);
}

.agent-used-row > .agent-eng {
  margin: 0;
}

.agent-used-row > .agent-eng > i {
  position: absolute;
  right: -3px;
  bottom: -3px;
  width: 9px;
  height: 9px;
  border: 2px solid var(--color-box-body);
  border-radius: 50%;
}

.agent-eng > i.running {
  background: var(--color-blue);
}

.agent-eng > i.none {
  background: var(--color-text-light-3);
}

.agent-used-what {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.agent-used-name {
  display: flex;
  align-items: center;
  gap: 6px;
  overflow: hidden;
  font-weight: var(--font-weight-semibold);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.agent-used-meta {
  overflow: hidden;
  font-size: 11px;
  color: var(--color-text-light-3);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.agent-used-time {
  font-size: 11px;
  color: var(--color-text-light-2);
  white-space: nowrap;
}

.agent-used-fold {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  margin-top: 8px;
  padding: 6px 8px;
  border: 0;
  border-radius: 7px;
  background: var(--color-hover);
  color: var(--color-text-light);
  font: inherit;
  font-weight: var(--font-weight-medium);
  cursor: pointer;
}

.agent-used-faint {
  font-weight: var(--font-weight-normal);
  color: var(--color-text-light-3);
}

.agent-used-turn {
  margin: 7px 6px 1px;
  font-size: 10.5px;
  color: var(--color-text-light-3);
}

.agent-used-empty {
  padding: 4px 6px 6px;
  font-size: 11.5px;
  color: var(--color-text-light-3);
}

.agent-used-link {
  padding: 0;
  border: 0;
  background: none;
  font: inherit;
  cursor: pointer;
}

.agent-used summary:focus-visible,
.agent-used button:focus-visible { /* base.css rings links and buttons only, not these unstyled ones */
  outline: 2px solid var(--color-primary);
  outline-offset: 1px;
}

@media (pointer: coarse) { /* 32px to tap, as Context used */
  .agent-used-top {
    min-height: 32px;
    margin-block: -6px;
  }
}
</style>
