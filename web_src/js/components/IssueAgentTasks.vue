<script lang="ts" setup>
import {nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET} from '../modules/fetch.ts';
import {showErrorToast} from '../modules/toast.ts';
import {onUserEvent} from '../modules/worker.ts';
import {runCommand} from '../features/agents/task-commands.ts';
import {issueTasksPage, linkErrorText, mergeRows, pageUrl, refreshedRows, type IssueTaskPage, type IssueTaskRow} from '../features/agents/issue-tasks.ts';

const props = defineProps<{
  tasks: IssueTaskRow[], next?: number, issueId: number, signedIn: boolean, canLink: boolean, listUrl: string, linkableUrl?: string,
  startUrl?: string, texts: Record<string, string>,
}>();

const format = (text: string, ...args: string[]) => text.replace(/%\[(\d+)\]s/g, (m, n) => args[Number(n) - 1] ?? m);

const rows = shallowRef<IssueTaskRow[]>(props.tasks);
const next = shallowRef(props.next ?? 0);
const loadingMore = shallowRef(false);
const linking = shallowRef(false);
const linked = new Set<number>(); // tasks linked from this page

async function readPage(before: number, limit: number): Promise<IssueTaskPage | null> {
  try {
    const resp = await GET(pageUrl(props.listUrl, before, limit));
    if (resp.ok) return await resp.json();
  } catch {}
  return null;
}

// refresh reads the first page again, as many rows as shown, after a link of the doer's or a change they may have made
// elsewhere; a Show more on its way when a refresh starts or lands is stale, as it could bring back a row the refresh
// dropped
let reads = 0;
let pages = 0;
async function refresh() {
  if (document.hidden) return;
  const n = ++reads;
  pages++;
  const page = await readPage(0, rows.value.length);
  if (!page || n !== reads) return; // a newer read answers
  pages++;
  rows.value = refreshedRows(rows.value, page, linked);
  next.value = page.next ?? 0;
}

async function showMore() {
  const n = pages;
  loadingMore.value = true;
  const page = await readPage(next.value, issueTasksPage);
  loadingMore.value = false;
  if (!page || n !== pages) return;
  rows.value = mergeRows(rows.value, page.tasks);
  next.value = page.next ?? 0;
}

// Link a task searches the open tasks the doer may link, leaving out those shown
const picking = shallowRef(false);
const query = shallowRef('');
const results = shallowRef<IssueTaskRow[]>([]);
const searching = shallowRef(false);
const active = shallowRef(-1);
const input = useTemplateRef<HTMLInputElement>('input');
let timer = 0;
let searches = 0;

async function search() {
  const n = ++searches;
  searching.value = true;
  let found: IssueTaskRow[] = [];
  try {
    const resp = await GET(`${props.linkableUrl}?q=${encodeURIComponent(query.value.trim())}`);
    if (resp.ok) {
      const shown = new Set(rows.value.map((r) => r.id));
      found = ((await resp.json()) as IssueTaskPage).tasks.filter((t) => !shown.has(t.id));
    }
  } catch {}
  if (n !== searches) return;
  results.value = found;
  searching.value = false;
  active.value = found.length ? 0 : -1;
}
function onInput() {
  clearTimeout(timer);
  searches++;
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
async function pick(task: IssueTaskRow) {
  closePicker();
  linking.value = true;
  const result = await runCommand(`${task.url}/issues`, {issue_id: props.issueId, closes: true});
  linking.value = false;
  if (!result.ok) {
    showErrorToast(linkErrorText(result.error, props.texts));
    return;
  }
  linked.add(task.id);
  rows.value = mergeRows(rows.value, [task]); // at once, wherever its age puts it
  refresh();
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

const onVisible = () => { if (!document.hidden) refresh() };
const onPageShow = (e: PageTransitionEvent) => { if (e.persisted) refresh() };
let stopEvents = () => {};
onMounted(() => {
  document.addEventListener('visibilitychange', onVisible);
  window.addEventListener('pageshow', onPageShow);
  if (props.signedIn) stopEvents = onUserEvent('agent-tasks', refresh); // the doer's own tasks, which a link or a create changes
});
onBeforeUnmount(() => {
  clearTimeout(timer);
  document.removeEventListener('visibilitychange', onVisible);
  window.removeEventListener('pageshow', onPageShow);
  stopEvents();
});
</script>

<template>
  <section class="issue-agent-tasks" :aria-label="texts.title">
    <span class="text"><strong>{{ texts.title }}</strong></span>
    <ul v-if="rows.length" class="issue-agent-tasks-list">
      <li v-for="task in rows" :key="task.id">
        <div class="flex-text-block">
          <a class="muted issue-agent-tasks-title gt-ellipsis" :href="task.url" :title="task.title">{{ task.title }}</a>
          <a :href="task.driver.url" :aria-label="format(texts.driver, task.driver.name)" :data-tooltip-content="format(texts.driver, task.driver.name)">
            <img class="ui avatar" :src="task.driver.avatar" width="20" height="20" alt="">
          </a>
        </div>
        <div class="flex-text-block issue-agent-tasks-meta">
          <span class="ui mini label" :class="task.status_color">{{ task.status_label }}</span>
          <span v-if="task.repo" class="gt-ellipsis" :title="task.repo">{{ task.repo }}</span>
        </div>
      </li>
    </ul>
    <p v-else class="issue-agent-tasks-none">{{ texts.none }}</p>
    <button v-if="next" type="button" class="ui mini basic button tw-mt-2" :class="{loading: loadingMore}" :disabled="loadingMore" @click="showMore">
      {{ texts.more }}
    </button>
    <div v-if="picking" class="issue-agent-tasks-picker">
      <input
        ref="input" v-model="query" type="search" class="issue-agent-tasks-search" role="combobox" autocomplete="off"
        aria-autocomplete="list" aria-controls="issue-agent-tasks-results" :aria-expanded="results.length > 0"
        :aria-activedescendant="active >= 0 ? `issue-agent-tasks-result-${results[active].id}` : undefined"
        :placeholder="texts.search" :aria-label="texts.search" @input="onInput" @keydown="onKey" @blur="closePicker"
      >
      <ul id="issue-agent-tasks-results" class="issue-agent-tasks-results" role="listbox" :aria-label="texts.search" :aria-busy="searching">
        <li
          v-for="(task, i) in results" :id="`issue-agent-tasks-result-${task.id}`" :key="task.id" role="option" :aria-selected="i === active"
          :class="{active: i === active}" @mousedown.prevent="pick(task)" @mousemove="active = i"
        >
          <div class="gt-ellipsis">{{ task.title }}</div>
          <div class="flex-text-block issue-agent-tasks-meta">
            <span class="ui mini label" :class="task.status_color">{{ task.status_label }}</span>
            <span v-if="task.repo" class="gt-ellipsis">{{ task.repo }}</span>
          </div>
        </li>
      </ul>
      <div v-if="!searching && !results.length" class="issue-agent-tasks-none">{{ texts.no_results }}</div>
    </div>
    <div v-if="canLink" class="flex-text-block tw-flex-wrap tw-mt-2">
      <a v-if="startUrl" class="ui mini basic button" :href="startUrl"><SvgIcon name="octicon-plus" :size="14"/> {{ texts.start }}</a>
      <button v-if="!picking" type="button" class="ui mini basic button" :class="{loading: linking}" :disabled="linking" @click="openPicker">
        <SvgIcon name="octicon-link" :size="14"/> {{ texts.link }}
      </button>
    </div>
  </section>
</template>

<style scoped>
.issue-agent-tasks-list,
.issue-agent-tasks-results {
  margin: 6px 0 0;
  padding: 0;
  list-style: none;
}

.issue-agent-tasks-list li + li {
  margin-top: 8px;
}

.issue-agent-tasks-title {
  flex: 1;
  min-width: 0;
}

.issue-agent-tasks-meta {
  margin-top: 2px;
  font-size: 12px;
  color: var(--color-text-light);
  min-width: 0;
}

.issue-agent-tasks-none {
  margin: 4px 0 0;
  color: var(--color-text-light);
}

.issue-agent-tasks-picker {
  margin-top: 8px;
}

.issue-agent-tasks-search {
  width: 100%;
  padding: 4px 8px;
  border: 1px solid var(--color-input-border);
  border-radius: var(--border-radius);
  background: var(--color-input-background);
  color: var(--color-input-text);
}

.issue-agent-tasks-results li {
  padding: 4px 6px;
  border-radius: var(--border-radius);
  cursor: pointer;
}

.issue-agent-tasks-results li.active {
  background: var(--color-hover);
}
</style>
