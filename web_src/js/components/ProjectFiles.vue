<script lang="ts" setup>
import {computed, onBeforeUnmount, onMounted, shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {GET} from '../modules/fetch.ts';
import {FileReader, FilesReader, fileLink, foldersOf, noMarks, treeRows, type FilesView, type TaskFile, type TreeRow} from '../features/agents/task-files.ts';

// A project's Files page (docs/anorak/agents.md, "The project's page"): the folders of one state of the project, opened
// in place, and a file opened to read, following a live state by itself.
type Change = {commit: string, parent?: string, time: string, chat?: {index: number, title: string}, author?: {name: string}};
type Head = {sha: string, live: boolean, at?: string, chat?: {index: number, title: string, url: string, work: string, compare_url: string}, last?: Change};
type ProjectFile = TaskFile & {last?: Change, html?: string};
const props = defineProps<{data: {repoLink: string, name: string, query: string, head: Head, path: string, kind: 'folder' | 'file', texts: Record<string, string>}}>();
const t = props.data.texts;
const q = props.data.query ? `?${props.data.query}` : '';
const filesBase = `${props.data.repoLink}/files${q}`;
const reads = `${props.data.repoLink}/files/-`;

const head = shallowRef<Head>(props.data.head);
const view = shallowRef<FilesView>({sha: '', cache: new Map(), failed: false});
const open = shallowRef<ReadonlySet<string>>(new Set(props.data.kind === 'folder' && props.data.path ? [...foldersOf(props.data.path), props.data.path] : foldersOf(props.data.path)));
const opened = shallowRef<string | null>(props.data.kind === 'file' ? props.data.path : null);
const file = shallowRef<ProjectFile | null>(null);
const fileState = shallowRef<'loading' | 'shown' | 'gone' | 'failed'>('loading');
const source = shallowRef(false);
const updated = shallowRef(false);

const reader = new FilesReader({url: '', folderUrl: `${reads}/folder${q}`, listUrl: `${reads}/names${q}`, onView: (v) => { view.value = v }, onStale: readHead});
const fileReader = new FileReader('', GET, `${reads}/file${q}`);
const rows = computed<TreeRow[]>(() => treeRows(view.value.cache, open.value, noMarks));

// parts splits a text around its %[1]s, the time an element shows, with %[2]s (who) filled in
function parts(text: string, who = ''): [string, string] {
  const [before, after = ''] = text.replace('%[2]s', who).split('%[1]s');
  return [before, after];
}
const iso = (time: string | number) => new Date(typeof time === 'number' ? time * 1000 : time).toISOString();
const who = (c: Change) => (c.chat ? `"${c.chat.title}"` : c.author?.name ?? '');

type Line = {kind: 'now' | 'was', parts: [string, string], time: string} | {kind: 'chat', text: string};
const line = computed<Line | null>(() => {
  const h = head.value, last = h.last;
  if (h.chat) return {kind: 'chat', text: (h.chat.work === 'not_added' ? t.chat_files : t.chat_files_added).replace('%[1]s', `"${h.chat.title}"`)};
  if (!last) return null;
  if (!h.live) return {kind: 'was', parts: parts(t.as_it_was_after, who(last)), time: last.time};
  return {kind: 'now', parts: parts(last.parent ? t.last_saved_by : t.made, who(last)), time: last.time};
});
const backToNow = computed(() => (head.value.chat ? `${props.data.repoLink}/files?chat=${head.value.chat.index}` : `${props.data.repoLink}/files`));

async function readFile() {
  const path = opened.value;
  if (!path) return;
  if (file.value?.path !== path) {
    file.value = null;
    fileState.value = 'loading';
  }
  const answer = await fileReader.read(head.value.sha, path);
  if (!answer || opened.value !== path) return;
  if ('file' in answer) {
    file.value = answer.file as ProjectFile;
    fileState.value = 'shown';
  } else if (answer.refused === 'stale') {
    await readHead();
  } else if (answer.refused === 'not_found') {
    file.value = null;
    fileState.value = 'gone';
  } else if (!file.value) {
    fileState.value = 'failed';
  }
}

// readHead asks where the state stands now, and reads the folders and the open file again when it moved on
let asking = false;
async function readHead() {
  if (asking || !head.value.live) return;
  asking = true;
  try {
    const resp = await GET(`${reads}/head${q}`);
    if (!resp.ok) return;
    const next: Head = await resp.json();
    if (next.sha === head.value.sha && !reader.dirty) return;
    updated.value = Boolean(head.value.sha) && next.sha !== head.value.sha;
    head.value = next;
    await reader.show(next.sha, open.value);
    await readFile();
  } catch {} finally { // the next ask tries again
    asking = false;
  }
}

function toggle(path: string) {
  const next = new Set(open.value);
  if (next.has(path)) next.delete(path);
  else next.add(path);
  open.value = next;
  reader.open(path);
}

let focusing = 0; // focusRow's wait
function show(path: string | null, push = true) {
  window.clearTimeout(focusing);
  opened.value = path;
  source.value = false;
  if (path) {
    open.value = new Set([...open.value, ...foldersOf(path)]);
    readFile();
  } else {
    fileReader.drop();
  }
  if (push) window.history.pushState({path}, '', path ? fileLink(filesBase, path) : filesBase);
  if (path) requestAnimationFrame(() => document.querySelector<HTMLElement>('.project-file-name')?.focus());
}
// focusRow moves focus to a row once it shows: a file opened first shows its folder's rows only after their read; the
// next navigation, or focus moved meanwhile, ends the wait
function focusRow(path: string, tries = 30, from = document.activeElement) {
  const row = document.querySelector<HTMLElement>(`[data-path="${CSS.escape(path)}"]`);
  if (row) row.focus();
  else if (tries > 0) focusing = window.setTimeout(() => document.activeElement === from && focusRow(path, tries - 1, from), 100);
}
function openFolder(path: string) {
  open.value = new Set([...open.value, ...foldersOf(path), path]);
  reader.open(path);
}
function back() {
  const was = opened.value;
  show(null);
  if (was) focusRow(was);
}
function showFolder(path: string) { // a folder of the open file's path: the list, that folder open, at its address
  const was = opened.value;
  show(null, false);
  if (path) openFolder(path);
  window.history.pushState({path: null, folder: path}, '', path ? fileLink(filesBase, path) : filesBase);
  const row = path || was;
  if (row) focusRow(row);
}
function onPop(e: PopStateEvent) {
  const state = e.state as {path?: string | null, folder?: string} | null;
  show(state?.path ?? null, false);
  if (state?.folder) openFolder(state.folder);
}

const crumbs = computed(() => {
  const p = opened.value ?? '';
  const names = p.split('/');
  return [{name: props.data.name, path: ''}, ...names.slice(0, -1).map((name, i) => ({name, path: names.slice(0, i + 1).join('/')}))];
});
const fileName = computed(() => opened.value?.slice(opened.value.lastIndexOf('/') + 1) ?? '');
const rawUrl = computed(() => file.value?.raw_url ?? '');
const historyUrl = `${props.data.repoLink}/history${q}`;
const fileHistoryUrl = computed(() => {
  const query = new URLSearchParams(props.data.query);
  query.set('path', opened.value ?? '');
  return `${props.data.repoLink}/history?${query}`;
});
const kindText = computed(() => (file.value && file.value.kind !== 'text' && file.value.kind !== 'image' ? t[`file_${file.value.kind}`] ?? '' : ''));

let timer = 0;
const onVisible = () => { if (document.visibilityState === 'visible') readHead() };
onMounted(() => {
  window.history.replaceState({path: opened.value, folder: props.data.kind === 'folder' ? props.data.path : ''}, '');
  window.addEventListener('popstate', onPop);
  document.addEventListener('visibilitychange', onVisible);
  timer = window.setInterval(readHead, 60000);
  reader.show(head.value.sha, open.value);
  readFile();
});
onBeforeUnmount(() => {
  window.removeEventListener('popstate', onPop);
  document.removeEventListener('visibilitychange', onVisible);
  window.clearInterval(timer);
  window.clearTimeout(focusing);
  fileReader.drop();
});
</script>

<template>
  <div class="project-files" :aria-label="t.label">
    <div v-if="updated" class="tw-sr-only" role="status">{{ t.updated }}</div>
    <div v-if="opened" class="project-fview">
      <div class="project-fbar">
        <button type="button" class="project-link" :aria-label="t.back" :title="t.back" @click="back"><SvgIcon name="octicon-arrow-left" :size="14"/></button>
        <span class="project-crumb">
          <template v-for="c in crumbs" :key="c.path">
            <a :href="c.path ? fileLink(filesBase, c.path) : filesBase" @click.prevent="showFolder(c.path)">{{ c.name }}</a> /
          </template>
          <b class="project-file-name" tabindex="-1">{{ fileName }}</b>
        </span>
        <span class="tw-flex-1"/>
        <span v-if="file?.last" class="project-dim">{{ parts(t.file_last, who(file.last))[0] }}<relative-time :datetime="iso(file.last.time)" prefix=""/>{{ parts(t.file_last, who(file.last))[1] }}</span>
        <span v-if="file?.html" class="ui small compact buttons">
          <button type="button" class="ui button" :class="{active: !source}" :aria-pressed="!source" @click="source = false">{{ t.formatted }}</button>
          <button type="button" class="ui button" :class="{active: source}" :aria-pressed="source" @click="source = true">{{ t.source }}</button>
        </span>
        <a class="project-link" :href="fileHistoryUrl">{{ t.history }}</a>
        <a v-if="file" class="ui small compact basic button" :href="rawUrl">{{ t.raw }}</a>
      </div>
      <div v-if="fileState === 'loading'" class="project-note">{{ t.loading }}</div>
      <div v-else-if="fileState === 'failed'" class="project-note">{{ t.read_failed }} <button type="button" class="project-link" @click="readFile">{{ t.retry }}</button></div>
      <div v-else-if="fileState === 'gone'" class="project-note" role="status">{{ t.file_gone }} <button type="button" class="project-link" @click="back">{{ t.back }}</button></div>
      <!-- eslint-disable-next-line vue/no-v-html -- rendered and sanitized by the server, as the code view's file page -->
      <div v-else-if="file?.html && !source" class="markup project-md" v-html="file.html"/>
      <div v-else-if="file?.kind === 'text'" class="project-code chroma" tabindex="0">
        <div v-for="(row, i) in file.rows" :key="i" class="project-code-line">
          <span class="project-code-num">{{ i + 1 }}</span>
          <!-- eslint-disable-next-line vue/no-v-html -- escaped and coloured by the server -->
          <span class="project-code-text" v-html="row"/>
        </div>
        <div v-if="file.truncated" class="project-note"><a :href="rawUrl">{{ t.raw }}</a></div>
      </div>
      <div v-else-if="file?.kind === 'image'" class="project-image"><img :src="file.raw_url" :alt="opened"></div>
      <div v-else-if="file" class="project-note">{{ kindText }}<template v-if="file.kind === 'link'"> <span class="tw-font-mono">{{ file.target }}</span></template></div>
    </div>
    <div v-else class="project-list" role="tree" :aria-label="t.label">
      <div v-if="line?.kind === 'now'" class="project-line">
        <SvgIcon name="octicon-clock" :size="14"/><span>{{ line.parts[0] }}<relative-time :datetime="iso(line.time)" prefix=""/>{{ line.parts[1] }}</span>
        <a class="project-end" :href="historyUrl">{{ t.history }}</a>
      </div>
      <div v-else-if="line?.kind === 'was'" class="project-line was" role="status">
        <SvgIcon name="octicon-clock" :size="14"/><span>{{ line.parts[0] }}<relative-time :datetime="iso(line.time)" prefix=""/>{{ line.parts[1] }}</span>
        <a class="project-end" :href="backToNow">{{ t.back_to_now }}</a>
      </div>
      <div v-else-if="line?.kind === 'chat'" class="project-line chat" role="status">
        <SvgIcon name="octicon-git-branch" :size="14"/><span>{{ line.text }}<template v-if="head.chat"> · <a class="project-link" :href="head.chat.compare_url">{{ t.compare }}</a></template></span>
        <a class="project-end" :href="`${data.repoLink}/files`">{{ t.back_to_project }}</a>
      </div>
      <div v-if="view.failed" class="project-note">{{ t.read_failed }} <button type="button" class="project-link" @click="reader.show(head.sha, open)">{{ t.retry }}</button></div>
      <div v-else-if="!view.sha" class="project-note">{{ t.loading }}</div>
      <div v-else-if="!rows.length" class="project-note">{{ t.folder_empty }}</div>
      <template v-for="r in rows" :key="`${r.kind}:${r.path}`">
        <button
          v-if="r.kind === 'dir'" type="button" class="project-row" role="treeitem" :aria-expanded="open.has(r.path)" :data-path="r.path"
          :style="{paddingLeft: `${10 + r.depth * 20}px`}" @click="toggle(r.path)"
        >
          <span class="project-caret" aria-hidden="true">{{ open.has(r.path) ? '▾' : '▸' }}</span>
          <SvgIcon :name="open.has(r.path) ? 'octicon-file-directory-open-fill' : 'octicon-file-directory-fill'" :size="14" class="project-icon"/>
          <span class="project-name">{{ r.name }}</span>
          <relative-time v-if="r.node?.changed" class="project-end" :datetime="iso(r.node.changed)" prefix=""/>
        </button>
        <a
          v-else-if="r.kind === 'file'" class="project-row" role="treeitem" :href="fileLink(filesBase, r.path)" :data-path="r.path"
          :style="{paddingLeft: `${10 + r.depth * 20}px`}" @click.prevent="show(r.path)"
        >
          <span class="project-caret" aria-hidden="true"/>
          <SvgIcon name="octicon-file" :size="14" class="project-icon"/>
          <span class="project-name">{{ r.name }}</span>
          <relative-time v-if="r.node?.changed" class="project-end" :datetime="iso(r.node.changed)" prefix=""/>
        </a>
        <button v-else-if="r.kind === 'more'" type="button" class="project-row project-more" :style="{paddingLeft: `${30 + r.depth * 20}px`}" @click="reader.open(r.path, true)">
          {{ t.more_files.replace('%[1]d', String(r.more)) }}
        </button>
        <div v-else class="project-note" :style="{paddingLeft: `${30 + r.depth * 20}px`}">{{ t.loading }}</div>
      </template>
    </div>
  </div>
</template>

<style scoped>
.project-files { margin-top: 12px; }
.project-list, .project-fview { border: 1px solid var(--color-secondary); border-radius: var(--border-radius); }
.project-line, .project-row, .project-note { display: flex; align-items: center; gap: 8px; padding: 6px 10px; border-top: 1px solid var(--color-secondary); color: var(--color-text-light); }
.project-list > :first-child { border-top: 0; }
.project-line { background: var(--color-box-header); color: var(--color-text-light-2); border-radius: var(--border-radius) var(--border-radius) 0 0; }
.project-line.was { background: var(--color-warning-bg); color: var(--color-warning-text); }
.project-line.chat { background: color-mix(in srgb, var(--color-purple) 10%, transparent); color: var(--color-text); }
.project-row { width: 100%; background: none; border-left: 0; border-right: 0; border-bottom: 0; text-align: start; font: inherit; color: var(--color-text-light); cursor: pointer; }
.project-row:hover { background: var(--color-hover); color: var(--color-text); }
.project-icon { color: var(--color-text-light-3); }
.project-caret { width: 8px; font-size: 8px; color: var(--color-text-light-3); }
.project-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.project-end { margin-left: auto; font-size: 11px; color: var(--color-text-light-3); }
.project-line .project-end { color: inherit; }
.project-more { color: var(--color-primary); }
.project-fbar { display: flex; align-items: center; gap: 8px; padding: 7px 10px; background: var(--color-box-header); border-bottom: 1px solid var(--color-secondary); border-radius: var(--border-radius) var(--border-radius) 0 0; color: var(--color-text-light-2); }
.project-crumb { color: var(--color-text-light); }
.project-crumb b { color: var(--color-text); font-weight: var(--font-weight-semibold); }
.project-dim { color: var(--color-text-light-3); font-size: 12px; }
.project-link { background: none; border: 0; padding: 0; color: var(--color-primary); cursor: pointer; font: inherit; }
.project-md { padding: 12px 18px 14px; }
.project-code { overflow-x: auto; font-family: var(--fonts-monospace); font-size: 12px; padding: 6px 0; }
.project-code-line { display: flex; white-space: pre; }
.project-code-num { flex: 0 0 4ch; padding: 0 10px; text-align: end; color: var(--color-text-light-3); user-select: none; }
.project-image { padding: 12px; }
.project-image img { max-width: 100%; }
@media (max-width: 640px) { /* a phone: the bar and the lines wrap rather than run off the screen */
  .project-fbar { flex-wrap: wrap; row-gap: 6px; }
  .project-fbar > .tw-flex-1 { display: none; }
  .project-crumb { flex: 1 1 0; min-width: 0; overflow-wrap: anywhere; }
  .project-fbar > .project-dim { flex-basis: 100%; } /* the crumb keeps the first row to itself */
  .project-line.was, .project-line.chat { flex-wrap: wrap; row-gap: 2px; }
  .project-line.was > span, .project-line.chat > span { flex: 1 1 calc(100% - 22px); }
  .project-md { padding: 12px 12px 14px; }
}
</style>
