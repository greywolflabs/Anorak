<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, shallowRef, useTemplateRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET} from '../modules/fetch.ts';
import {foundIssues, issueIcon, issueSearchUrl, maxIssueLinks, type FoundIssue, type TaskIssue} from '../features/agents/task-issues.ts';

const props = defineProps<{issues: TaskIssue[], linesStale: boolean, canLink: boolean, busy: boolean, repoId: number, driverName: string, noIssue: string, texts: Record<string, string>}>();
const emit = defineEmits<{link: [id: number], unlink: [id: number], closes: [id: number, closes: boolean]}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const full = computed(() => props.issues.length >= maxIssueLinks);

// why the issue's line is missing from the pull request or won't close it, as the server decides it
function pullNote(issue: TaskIssue): string {
  switch (issue.pull_note) {
    case 'private': return props.texts.issues_not_in_pr_private;
    case 'cant_close': return format(props.texts.issues_cant_close, props.driverName, issue.ref.slice(0, issue.ref.lastIndexOf('#')));
    case 'cant_reference': return format(props.texts.issues_cant_reference, props.driverName);
    default: return '';
  }
}

// the picker searches as the dependency picker does, every repo the doer reads with the task's first
const picking = shallowRef(false);
const query = shallowRef('');
const results = shallowRef<FoundIssue[]>([]);
const searching = shallowRef(false);
const active = shallowRef(-1);
const input = useTemplateRef<HTMLInputElement>('input');
let timer = 0;
let searches = 0;

async function search() {
  const n = ++searches;
  searching.value = true;
  let found: FoundIssue[] = [];
  try {
    const resp = await GET(issueSearchUrl(window.config.appSubUrl, props.repoId, query.value.trim()));
    if (resp.ok) found = foundIssues(await resp.json(), props.issues, props.repoId);
  } catch {}
  if (n !== searches) return; // a newer search answers
  results.value = found;
  searching.value = false;
  active.value = found.length ? 0 : -1;
}
function onInput() {
  clearTimeout(timer);
  searches++; // an answer for the previous text can't be picked
  results.value = [];
  active.value = -1;
  searching.value = true;
  timer = window.setTimeout(search, 300);
}
async function openPicker() {
  picking.value = true;
  query.value = '';
  results.value = [];
  await nextTick();
  input.value!.focus();
  search();
}
function closePicker() {
  clearTimeout(timer);
  searches++;
  picking.value = false;
  searching.value = false;
}
function pick(issue: FoundIssue) {
  emit('link', issue.id);
  closePicker();
}
function onKey(e: KeyboardEvent) {
  const n = results.value.length;
  if (e.key === 'Escape') closePicker();
  else if (e.key === 'ArrowDown' && n) active.value = (active.value + 1) % n;
  else if (e.key === 'ArrowUp' && n) active.value = (active.value + n - 1) % n;
  else if (e.key === 'Enter' && active.value >= 0) pick(results.value[active.value]);
  else return;
  e.preventDefault();
}
function onCloses(issue: TaskIssue, e: Event) {
  const box = e.target as HTMLInputElement;
  const closes = box.checked;
  box.checked = issue.closes; // the saved link's value shows until the change is saved
  emit('closes', issue.issue_id, closes);
}
onBeforeUnmount(() => clearTimeout(timer));
</script>

<template>
  <section class="agent-issues" :aria-label="texts.issues_title">
    <h3 class="agent-issues-head"><SvgIcon name="octicon-issue-opened" :size="14"/> {{ texts.issues_title }}</h3>
    <ul v-if="issues.length" class="agent-issues-list">
      <li v-for="issue in issues" :key="issue.issue_id">
        <div class="flex-text-block tw-items-start">
          <span role="img" :aria-label="texts[`issues_state_${issue.state}`]" :data-tooltip-content="texts[`issues_state_${issue.state}`]">
            <SvgIcon :name="issueIcon(issue.state).icon" :class="issueIcon(issue.state).color" :size="14"/>
          </span>
          <a class="agent-issues-name" :href="issue.url"><span class="agent-issues-ref">{{ issue.ref }}</span> {{ issue.title }}</a>
          <button
            v-if="canLink" type="button" class="btn interact-bg tw-p-1" :disabled="busy"
            :aria-label="format(texts.issues_unlink, issue.ref)" :title="format(texts.issues_unlink, issue.ref)" @click="emit('unlink', issue.issue_id)"
          >
            <SvgIcon name="octicon-x" :size="14"/>
          </button>
        </div>
        <label v-if="canLink" class="agent-issues-meta agent-issues-closes">
          <input type="checkbox" :checked="issue.closes" :disabled="busy" @change="onCloses(issue, $event)"> {{ texts.issues_closes }}
        </label>
        <div v-else-if="issue.closes && issue.pull_note !== 'cant_close'" class="agent-issues-meta agent-issues-closes">{{ texts.issues_closes_read }}</div>
        <div v-if="issue.pull_note" class="agent-issues-meta agent-issues-note">
          <SvgIcon name="octicon-info" :size="12"/> {{ pullNote(issue) }}
        </div>
        <div v-if="issue.agent_hidden" class="agent-issues-meta agent-issues-hidden">
          <SvgIcon name="octicon-alert" :size="12"/> {{ format(texts.issues_agent_hidden, driverName) }}
        </div>
      </li>
    </ul>
    <div v-else class="agent-issues-meta">{{ texts.issues_none }}</div>
    <div v-if="!issues.length && texts[`issues_no_issue_${noIssue}`]" class="agent-issues-meta tw-mt-1">
      {{ format(texts[`issues_no_issue_${noIssue}`], driverName) }}
    </div>
    <div v-if="linesStale" class="agent-issues-meta agent-issues-stale tw-mt-1">
      <SvgIcon name="octicon-alert" :size="12"/> {{ texts.issues_lines_stale }}
    </div>
    <template v-if="canLink">
      <div v-if="picking" class="agent-issues-picker">
        <input
          ref="input" v-model="query" type="search" class="agent-issues-search" role="combobox" autocomplete="off"
          aria-autocomplete="list" aria-controls="agent-issues-results" :aria-expanded="results.length > 0"
          :aria-activedescendant="active >= 0 ? `agent-issues-result-${results[active].id}` : undefined"
          :placeholder="texts.issues_search" :aria-label="texts.issues_search" @input="onInput" @keydown="onKey" @blur="closePicker"
        >
        <ul id="agent-issues-results" class="agent-issues-results" role="listbox" :aria-label="texts.issues_search" :aria-busy="searching">
          <li
            v-for="(issue, i) in results" :id="`agent-issues-result-${issue.id}`" :key="issue.id" role="option" :aria-selected="i === active"
            :class="{active: i === active}" @mousedown.prevent="pick(issue)" @mousemove="active = i"
          >
            <div class="flex-text-block">
              <SvgIcon :name="issueIcon(issue.state).icon" :class="issueIcon(issue.state).color" :size="14"/>
              <span class="agent-issues-name"><span class="agent-issues-ref">{{ issue.ref }}</span> {{ issue.title }}</span>
            </div>
          </li>
        </ul>
        <div v-if="!searching && !results.length" class="agent-issues-meta">{{ texts.issues_no_results }}</div>
      </div>
      <button
        v-else class="ui mini basic button agent-issues-link tw-mt-2" type="button" :class="{loading: busy}" :disabled="busy || full"
        :title="full ? format(texts.issues_full, maxIssueLinks) : undefined" @click="openPicker"
      >
        <SvgIcon name="octicon-link" :size="14"/> {{ texts.issues_link }}
      </button>
      <div v-if="full && !picking" class="agent-issues-meta tw-mt-1">{{ format(texts.issues_full, maxIssueLinks) }}</div>
    </template>
  </section>
</template>

<style scoped>
.agent-issues {
  padding: 10px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  font-size: 13px;
  margin-bottom: 12px;
}

.agent-issues-head {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0 0 6px;
  font-size: 11px;
  font-weight: var(--font-weight-semibold);
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--color-text-light);
}

.agent-issues-list,
.agent-issues-results {
  margin: 0;
  padding: 0;
  list-style: none;
}

.agent-issues-list li + li {
  margin-top: 8px;
}

.agent-issues-name {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
  color: var(--color-text);
}

.agent-issues-ref {
  color: var(--color-text-light);
}

.agent-issues-meta {
  font-size: 12px;
  color: var(--color-text-light);
}

.agent-issues-closes,
.agent-issues-hidden,
.agent-issues-note {
  display: flex;
  align-items: center;
  gap: 4px;
  margin: 2px 0 0 20px; /* under the title, past the state icon */
}

.agent-issues-hidden,
.agent-issues-stale {
  color: var(--color-warning-text);
}

.agent-issues-stale {
  display: flex;
  align-items: center;
  gap: 4px;
}

.agent-issues-picker {
  margin-top: 8px;
}

.agent-issues-search {
  width: 100%;
  padding: 4px 8px;
  border: 1px solid var(--color-input-border);
  border-radius: var(--border-radius);
  background: var(--color-input-background);
  color: var(--color-input-text);
}

.agent-issues-results li {
  padding: 4px 6px;
  border-radius: var(--border-radius);
  cursor: pointer;
}

.agent-issues-results li.active {
  background: var(--color-hover);
}

@media (pointer: coarse) {
  .ui.ui.ui.ui.mini.button.agent-issues-link { /* 32px to tap, over button.css's mini size */
    min-height: 32px;
  }
}
</style>
