<script lang="ts" setup>
import {computed, shallowRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {engineName} from '../features/agents/agent-profiles.ts';
import {counted, reference, sessionDetail, sessionLabel, splitContext, type ContextGroup, type ContextRow, type ContextTurn} from '../features/agents/context-model.ts';

// The task page's Context used card, folded to a line: what a turn's engine had in its context, the latest turn's unless
// one is picked, with what it only had at hand folded again.
// issues are the linked issues the page's events name that the reader reads, by ID
const props = defineProps<{turns: ContextTurn[], texts: Record<string, string>, taskUrl: string, issues: Record<string, {ref: string, title: string, url: string}>}>();
const emit = defineEmits<{showEvent: [seq: number]}>(); // the chat row of an event

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const groups: ContextGroup[] = ['history', 'instructions', 'skills', 'mcp', 'plugins', 'tasks', 'issues'];

const picked = shallowRef(''); // a turn the reader picked, else the latest
const shown = computed(() => props.turns.find((t) => t.turn === picked.value) ?? props.turns.at(-1));
watch(() => props.turns.length, () => { if (!props.turns.some((t) => t.turn === picked.value)) picked.value = '' });
const hasPrivate = computed(() => groups.some((g) => shown.value?.groups[g].some(counted)));
const split = computed(() => shown.value && splitContext(shown.value));
const parts = computed(() => split.value ? [{key: 'main', fold: false, rows: split.value.main}, ...(split.value.atHandCount ? [{key: 'at-hand', fold: true, rows: split.value.atHand}] : [])] : []);

// another task of the repo, beside this one's URL
const otherTask = (index: number) => props.taskUrl.replace(/\/\d+$/, `/${index}`);

const sessionRow = (row: ContextRow) => row.kind === 'session' || row.kind === 'compaction';

function label(row: ContextRow): string {
  switch (row.kind) {
    case 'session':
    case 'compaction':
      return sessionLabel(row, props.texts);
    case 'tasks_snapshot':
      if (!row.count) return props.texts.context_tasks_snapshot;
      return row.leftOut ? format(props.texts.context_tasks_snapshot_more, row.count, row.leftOut) : format(props.texts.context_tasks_snapshot_count, row.count);
    case 'tasks_list':
      return props.texts.context_tasks_list;
    case 'history_summary':
    case 'history_left_out': {
      const text = row.kind === 'history_summary' ? 'context_history_summary' : 'context_history_left_out';
      if (!row.fromTurn) return props.texts[`${text}_any`];
      return row.fromTurn === row.toTurn ? format(props.texts[`${text}_one`], row.fromTurn) : format(props.texts[text], row.fromTurn, row.toTurn);
    }
  }
  return counted(row) ? format(props.texts.context_more, row.count) : row.path || row.name;
}

// detail is what follows a row's words: why the engine loaded a file, or how the session started
function detail(row: ContextRow): string {
  if (sessionRow(row)) return sessionDetail(row, shown.value!, props.texts, engineName);
  if (!row.reason || row.reason === 'session_start' || row.reason === 'kept') return '';
  return props.texts[`context_reason_${row.reason}`] ?? row.reason;
}

function state(row: ContextRow): string {
  if (row.reason === 'kept') return props.texts.context_kept;
  if (row.kind === 'mcp' && row.status && row.status !== 'connected') return row.status;
  if (counted(row) || reference(row)) return '';
  return row.loaded ? props.texts.context_loaded : props.texts.context_available;
}
</script>

<template>
  <aside v-if="shown && split" class="agent-ctx" :aria-label="texts.context_title">
    <details class="agent-ctx-card">
      <summary class="agent-ctx-top agent-side-handle">
        <span class="agent-ctx-head"><SvgIcon name="octicon-book" :size="14"/> {{ texts.context_title }}</span>
        <span class="agent-ctx-faint">{{ format(texts.context_turn, shown.number) }} · {{ format(texts.context_loaded_count, split.loaded) }}</span>
        <span class="tw-flex-1"/>
        <SvgIcon name="octicon-chevron-down" :size="14" class="agent-ctx-chevron"/>
      </summary>
      <div class="agent-ctx-body">
        <select v-if="turns.length > 1" v-model="picked" class="agent-ctx-turn" :aria-label="texts.context_pick_turn">
          <option value="">{{ format(texts.context_turn, turns.at(-1)!.number) }}</option>
          <option v-for="t in turns.slice(0, -1).reverse()" :key="t.turn" :value="t.turn">{{ format(texts.context_turn, t.number) }}</option>
        </select>
        <div class="agent-ctx-meta">{{ format(texts.context_during, shown.number) }}</div>
        <component :is="part.fold ? 'details' : 'div'" v-for="part in parts" :key="part.key" :class="{'agent-ctx-more': part.fold}">
          <summary v-if="part.fold">{{ format(texts.context_more_available, split.atHandCount) }}</summary>
          <template v-for="g in groups" :key="g">
            <div v-if="part.rows[g].length" class="agent-ctx-group">
              <div class="agent-ctx-group-name">{{ texts[`context_group_${g}`] }}</div>
              <ul>
                <li v-for="row in part.rows[g]" :key="row.key" class="agent-ctx-row">
                  <span class="agent-ctx-dot" :class="{off: !row.loaded}"/>
                  <a v-if="row.kind === 'task_conversation' && row.task" :href="otherTask(row.task)">{{ format(texts.context_task_read, row.task, row.fromSeq, row.toSeq) }}</a>
                  <a v-else-if="row.kind === 'history_summary' && row.summarySeq" :href="`#agent-e${row.summarySeq}`" class="agent-ctx-label" @click.prevent="emit('showEvent', row.summarySeq)">{{ label(row) }}</a>
                  <a v-else-if="row.kind === 'issue' && issues[row.issue]" :href="issues[row.issue].url" class="agent-ctx-label">{{ issues[row.issue].ref }} {{ issues[row.issue].title }}</a>
                  <span v-else :class="{'tw-font-mono': row.path || row.name}" class="agent-ctx-label">{{ label(row) }}</span>
                  <span v-if="row.scope" class="ui mini basic label">{{ texts[`context_scope_${row.scope}`] ?? row.scope }}</span>
                  <span v-if="detail(row)" class="agent-ctx-faint">{{ detail(row) }}</span>
                  <span class="tw-flex-1"/>
                  <span v-if="state(row)" class="agent-ctx-faint">{{ state(row) }}</span>
                </li>
              </ul>
            </div>
          </template>
        </component>
        <div v-if="hasPrivate" class="agent-ctx-meta">{{ texts.context_private_hint }}</div>
      </div>
    </details>
  </aside>
</template>

<style scoped>
.agent-ctx-card {
  padding: 10px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  font-size: 13px;
}

.agent-ctx-top {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  cursor: pointer;
  list-style: none;
}

.agent-ctx-top::-webkit-details-marker {
  display: none;
}

.agent-ctx summary:focus-visible { /* base.css rings links and buttons only */
  outline: 2px solid var(--color-primary);
  outline-offset: 2px;
  border-radius: var(--border-radius);
}

.agent-ctx-card[open] .agent-ctx-chevron {
  transform: rotate(180deg);
}

.agent-ctx-body {
  margin-top: 6px;
}

.agent-ctx-more {
  margin-top: 8px;
}

.agent-ctx-more > summary {
  cursor: pointer;
  font-size: 12px;
  color: var(--color-text-light);
}

.agent-ctx-head {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0;
  font-size: 11px;
  font-weight: var(--font-weight-semibold);
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--color-text-light);
}

.agent-ctx-turn {
  padding: 1px 4px;
  font-size: 12px;
}

.agent-ctx-meta,
.agent-ctx-faint {
  font-size: 12px;
  color: var(--color-text-light);
}

.agent-ctx-group {
  margin-top: 8px;
}

.agent-ctx-group-name {
  font-weight: var(--font-weight-semibold);
}

.agent-ctx-group ul {
  margin: 2px 0 0;
  padding: 0;
  list-style: none;
}

.agent-ctx-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 6px;
  padding: 2px 0;
}

.agent-ctx-label {
  overflow-wrap: anywhere;
}

.agent-ctx-dot {
  flex-shrink: 0;
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--color-green);
}

.agent-ctx-dot.off {
  background: transparent;
  border: 1px solid var(--color-text-light-3);
}

@media (pointer: coarse) { /* 32px to tap, the head taking the card's padding so nothing moves */
  .agent-ctx-top {
    min-height: 32px;
    margin-block: -6px;
  }

  .agent-ctx-more > summary,
  .agent-ctx-row > a {
    padding-block: 6px;
  }
}
</style>
