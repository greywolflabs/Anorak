<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTaskFile from './AgentTaskFile.vue';
import AgentTaskFileActs from './AgentTaskFileActs.vue';
import {addIconPool} from './ViewFileTreeStore.ts';
import {pathEscapeSegments} from '../utils/url.ts';
import {
  FilesReader, asOfLine, codeViewBase, fileLink, editsMode, fileEdit, filterRows, fileMarks, foundMode, foldersOf, missingFolders, statusIcon, treeRows,
  type FileNames, type FilesView, type FilterRow, type TreeRow,
} from '../features/agents/task-files.ts';
import type {DiffFile, GitBranch, GitFiles, TaskDiff} from '../features/agents/task-git.ts';

// The Files tab of the task's Changes card: every folder and file of the commit /git names, the task's changes marked
//.
const props = defineProps<{
  files: GitFiles, branch: GitBranch | null, diff: TaskDiff | null, working: boolean, active: boolean,
  taskUrl: string, texts: Record<string, string>, ask: boolean, sameFiles?: boolean,
  newTags?: boolean, // a project's: a file the chat added says "new"
}>();
const emit = defineEmits<{'show-change': [path: string], 'stale': [], 'file': [path: string | null], 'ask': [path: string]}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const repoLink = computed(() => props.taskUrl.slice(0, props.taskUrl.lastIndexOf('/agents/')));

const view = shallowRef<FilesView>({sha: '', cache: new Map(), failed: false});
const shownFiles = shallowRef(props.files); // the files the shown tree is of: the line and the links follow the tree, not a read on its way
const shownBranch = shallowRef(props.branch);
watch([view, () => props.files], () => {
  if (view.value.sha === props.files.sha || !view.value.sha) {
    shownFiles.value = props.files;
    shownBranch.value = props.branch;
  }
});
const reader = new FilesReader({url: props.taskUrl, onView: (v) => { view.value = v }, onStale: () => emit('stale'), addIcons: addIconPool});
const open = shallowRef(new Set<string>());
const seenChanged = new Set<string>(); // folders opened once for holding a change, so one folded stays folded
const marks = computed(() => fileMarks(props.diff, view.value.sha, props.sameFiles));

function openChanged(changed = marks.value.changedFolders) {
  const add = [...changed].filter((d) => !seenChanged.has(d));
  if (!add.length) return false;
  for (const d of add) seenChanged.add(d);
  open.value = new Set([...open.value, ...add]);
  return true;
}

let shownOnce = false;
async function read() {
  shownOnce = true;
  openChanged(fileMarks(props.diff, props.files.sha, props.sameFiles).changedFolders); // opened by the read itself
  await reader.show(props.files.sha, open.value);
}
// each git answer: a new commit, a read refused as stale or one that failed reads again; hidden, at the next show
watch(() => props.files, (files) => {
  if (!props.active) return;
  if (files.sha !== view.value.sha || reader.dirty || view.value.failed) read();
});
watch(() => props.active, (active) => {
  if (active && (!shownOnce || props.files.sha !== view.value.sha || reader.dirty)) read();
}, {immediate: true});

let loadingMissing = false;
async function loadMissing() { // the open folders the shown tree hasn't read, one at a time
  if (loadingMissing) return;
  loadingMissing = true;
  try {
    for (let missing = missingFolders(view.value.cache, open.value), tries = 0; missing.length && tries < 50; missing = missingFolders(view.value.cache, open.value), tries++) {
      const before = view.value;
      for (const p of missing) await reader.open(p);
      if (view.value === before) break; // a failed or stale read
    }
  } finally {
    loadingMissing = false;
  }
}
watch(marks, () => { if (openChanged()) loadMissing() });
watch(view, () => { if (!view.value.failed) loadMissing() });

function toggle(path: string) {
  const next = new Set(open.value);
  if (!next.delete(path)) next.add(path);
  open.value = next;
  loadMissing();
}
function collapseAll() {
  open.value = new Set();
}

const rows = computed(() => treeRows(view.value.cache, open.value, marks.value));

// the filter: every file name of the shown commit, read once on the first letter
const query = shallowRef('');
const names = shallowRef<FileNames | null>(null);
const namesSha = shallowRef('');
let loadingNames = false;
async function loadNames() {
  const started = view.value;
  const sha = started.sha;
  loadingNames = true;
  try {
    const list = await reader.fileNames();
    if (view.value.sha === sha) {
      names.value = list;
      namesSha.value = sha;
    }
  } catch {} // the tree's own line says it failed
  loadingNames = false;
  if (view.value !== started) syncNames(); // superseded by the view that came in meanwhile, which the watcher skipped
}
function syncNames() {
  if (!query.value || loadingNames || view.value.failed || (namesSha.value === view.value.sha && names.value)) return;
  if (namesSha.value !== view.value.sha) names.value = null;
  loadNames();
}
watch([query, view], syncNames);
const found = computed((): FilterRow[] | null => (query.value && names.value ? filterRows(names.value.files, marks.value, query.value.trim()) : null));
const filterInput = useTemplateRef<HTMLInputElement>('filterInput');
function onFilterKey(e: KeyboardEvent) {
  if (e.key === 'Escape' && query.value) {
    query.value = '';
    e.preventDefault();
    e.stopPropagation(); // not the full-screen dialog's Esc
  } else if (e.key === 'ArrowDown') {
    e.preventDefault();
    focusRow(0);
  }
}

const codeViewUrl = computed(() => codeViewBase(repoLink.value, shownFiles.value, shownBranch.value));
const fileUrl = (path: string) => (shownFiles.value.url ? fileLink(codeViewUrl.value, path) : `${repoLink.value}/src/commit/${view.value.sha}/${pathEscapeSegments(path)}`);

// the line under the filter, its time a live relative-time element in its sentence
const asOf = computed(() => asOfLine(shownFiles.value, shownBranch.value, props.working));
const asOfText = computed(() => {
  const a = asOf.value;
  if (a.kind === 'start') return props.sameFiles ? props.texts.project_same_files_files : props.texts.git_files_start;
  if (a.kind === 'state') return props.texts[`git_branch_${a.state}`] ?? a.state;
  return props.texts[`git_files_${a.kind}${a.at ? '' : '_unknown'}`];
});
const asOfParts = computed(() => {
  const at = asOfText.value.indexOf('%[1]s');
  return at < 0 ? [asOfText.value, ''] : [asOfText.value.slice(0, at), asOfText.value.slice(at + 5)];
});

const statusText = (f: DiffFile) => (f.old_path ? format(props.texts.git_status_renamed, f.old_path) : props.texts[`git_status_${f.status}`] ?? props.texts.git_status_modified);
const count = (n: number) => (n >= 1000 ? `${(n / 1000).toFixed(1).replace(/\.0$/, '')}k` : String(n));
const indent = (depth: number) => ({paddingInlineStart: `${4 + depth * 14}px`});

// the tree is one tab stop whose rows the arrow keys walk, as a tree does (WAI-ARIA tree view)
const treeEl = useTemplateRef<HTMLElement>('treeEl');
const focusKey = shallowRef('');
const rowKey = (r: TreeRow) => `${r.kind}:${r.path}`;
const keys = computed(() => (found.value ? found.value.map((r) => `found:${r.path}`) : rows.value.filter((r) => r.kind !== 'loading').map(rowKey)));
const tabKey = computed(() => (keys.value.includes(focusKey.value) ? focusKey.value : keys.value[0]));
function rowEls(): HTMLElement[] {
  return [...treeEl.value?.querySelectorAll<HTMLElement>('[data-key]') ?? []];
}
async function focusRow(i: number) {
  const key = keys.value[Math.min(Math.max(i, 0), keys.value.length - 1)];
  if (!key) return;
  focusKey.value = key;
  await nextTick();
  rowEls().find((el) => el.dataset.key === key)?.focus();
}
function onTreeKey(e: KeyboardEvent) {
  if (!(e.target as HTMLElement).matches('[data-key]')) return; // a row's buttons take their own keys
  const at = keys.value.indexOf(tabKey.value);
  const row = found.value ? null : rows.value.find((r) => rowKey(r) === tabKey.value);
  switch (e.key) {
    case 'ArrowDown': focusRow(at + 1); break;
    case 'ArrowUp': focusRow(at - 1); break;
    case 'Home': focusRow(0); break;
    case 'End': focusRow(keys.value.length - 1); break;
    case 'ArrowRight':
      if (row?.kind === 'dir' && !open.value.has(row.path)) toggle(row.path);
      else if (row?.kind === 'dir') focusRow(at + 1);
      break;
    case 'ArrowLeft':
      if (row?.kind === 'dir' && open.value.has(row.path)) toggle(row.path);
      else if (row && row.path.includes('/')) focusRow(keys.value.indexOf(`dir:${row.path.slice(0, row.path.lastIndexOf('/'))}`));
      break;
    case 'Enter': case ' ':
      if (row?.kind === 'dir') toggle(row.path);
      else if (row?.kind === 'more') reader.open(row.path, true);
      else if (e.key === 'Enter' && openable(tabKey.value)) openFile(tabKey.value.slice(tabKey.value.indexOf(':') + 1), tabKey.value);
      else if (e.key === ' ' || !(e.target instanceof HTMLAnchorElement)) (e.target as HTMLElement).click();
      else return; // a link follows itself
      break;
    default: return;
  }
  e.preventDefault();
}
function onRowFocus(key: string) {
  focusKey.value = key;
}

function showChange(path: string) {
  emit('show-change', path);
}

// an open file: it takes the tree's place, or with room
// (720px, as Changes) sits beside it; the page's address names it, so a reload or a link opens it again
const root = useTemplateRef<HTMLElement>('root');
const scroller = useTemplateRef<HTMLElement>('scroller');
const wide = shallowRef(false);
const resized = new ResizeObserver(([entry]) => { wide.value = entry.contentRect.width >= 720 });
const phoneQuery = window.matchMedia('(max-width: 767.98px)');
const phone = shallowRef(phoneQuery.matches);
const onPhone = (e: MediaQueryListEvent) => { phone.value = e.matches };
const linked = new URLSearchParams(window.location.search).get('file') ?? '';
const opened = shallowRef<string | null>(linked || null);
const linkMissing = shallowRef(false);
let fromLink = Boolean(linked);
let openedKey = ''; // the row it was opened from, which gets the focus back
let treeScroll = 0;
onMounted(() => {
  resized.observe(root.value!);
  phoneQuery.addEventListener('change', onPhone);
  if (opened.value) emit('file', opened.value);
});
onBeforeUnmount(() => {
  resized.disconnect();
  phoneQuery.removeEventListener('change', onPhone);
});
function setAddress(path: string | null) {
  const url = new URL(window.location.href);
  if (path) url.searchParams.set('file', path);
  else url.searchParams.delete('file');
  window.history.replaceState(window.history.state, '', url);
}
function openFile(path: string, key = `file:${path}`) {
  if (!opened.value) treeScroll = scroller.value?.scrollTop ?? 0;
  fromLink = false;
  linkMissing.value = false;
  openedKey = key;
  opened.value = path;
  setAddress(path);
  emit('file', path);
  nextTick(() => root.value?.querySelector<HTMLElement>('.agent-file-code')?.focus({preventScroll: true})); // Esc and the arrow keys work in it at once
}
async function closeFile(focus = true) {
  if (!opened.value) return;
  const path = opened.value;
  opened.value = null;
  setAddress(null);
  emit('file', null);
  await nextTick();
  if (scroller.value) scroller.value.scrollTop = treeScroll;
  if (!focus) return;
  const key = keys.value.includes(openedKey) ? openedKey : keys.value.includes(`file:${path}`) ? `file:${path}` : tabKey.value;
  if (key) focusRow(keys.value.indexOf(key));
}
function onMissing() { // a linked file that isn't on the branch: the tree, and a note why
  if (!fromLink) return;
  fromLink = false;
  linkMissing.value = true;
  closeFile(false);
}
async function showFolder(dir: string) { // a folder of the open file's path, in the tree
  if (!wide.value) await closeFile(false);
  open.value = new Set([...open.value, ...foldersOf(`${dir}/`)]);
  query.value = '';
  await loadMissing();
  await nextTick();
  const at = keys.value.indexOf(`dir:${dir}`);
  if (at < 0) return;
  await focusRow(at);
  rowEls().find((el) => el.dataset.key === `dir:${dir}`)?.scrollIntoView({block: 'nearest'});
}
function onFileClick(e: MouseEvent, path: string, key: string) {
  if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return; // a new tab still opens the code view
  e.preventDefault();
  openFile(path, key);
}
function onFileKey(e: KeyboardEvent) { // anywhere in Files while a file is open: the file, or the tree beside it
  if (e.key !== 'Escape' || !opened.value || e.defaultPrevented) return;
  e.preventDefault(); // not the full-screen dialog's Esc
  e.stopPropagation();
  closeFile();
}
const openMark = computed(() => (opened.value ? marks.value.byPath.get(opened.value) ?? null : null));
const fileCodeUrl = computed(() => (opened.value ? fileLink(codeViewBase(repoLink.value, props.files, props.branch), opened.value) : ''));
const opensFile = (r: {gone?: boolean, node?: {entryMode: string}}) => !r.gone && r.node?.entryMode !== 'commit';
function openable(key: string) { // a file's row that opens here: not a deleted file's, nor a submodule's
  if (found.value) return found.value.some((f) => `found:${f.path}` === key && !f.gone);
  const row = rows.value.find((r) => rowKey(r) === key);
  return row?.kind === 'file' && opensFile(row);
}
const editable = (r: TreeRow) => !r.gone && !r.mark?.binary && editsMode(r.node?.entryMode);
const foundEditable = (r: FilterRow) => !r.gone && !r.mark?.binary && editsMode(foundMode(view.value.cache, names.value!.links, r.path), true);
defineExpose({openFile, closeFile});

</script>

<template>
  <div ref="root" class="agent-files" :class="{split: opened && wide}" @keydown="onFileKey">
    <div v-show="!opened || wide" class="agent-files-treecol">
      <div class="agent-files-tools">
        <label class="agent-files-filter" :class="{typed: query}">
          <SvgIcon name="octicon-search" :size="12"/>
          <input ref="filterInput" v-model="query" type="search" :placeholder="texts.git_files_filter" :aria-label="texts.git_files_filter" @keydown="onFilterKey">
          <button v-if="query" type="button" class="agent-files-clear" :aria-label="texts.git_files_clear" :title="texts.git_files_clear" @click="query = ''; filterInput?.focus()">
            <SvgIcon name="octicon-x" :size="12"/>
          </button>
        </label>
        <button type="button" class="btn interact-bg tw-p-1" :aria-label="texts.git_files_collapse" :title="texts.git_files_collapse" @click="collapseAll">
          <SvgIcon name="octicon-fold" :size="14"/>
        </button>
        <a class="btn interact-bg tw-p-1" :href="codeViewUrl" :aria-label="texts.git_files_code_view" :title="texts.git_files_code_view">
          <SvgIcon name="octicon-link-external" :size="14"/>
        </a>
      </div>
      <div class="agent-files-asof" :class="{busy: asOf.kind === 'working'}">
        <span v-if="asOf.kind === 'working'" class="agent-files-busy-dot"/>
        <span>
          {{ asOfParts[0] }}<span v-if="asOf.kind === 'start'" class="agent-files-start tw-font-mono">{{ asOf.name }}</span><relative-time v-else-if="'at' in asOf && asOf.at" :datetime="asOf.at" prefix=""/>{{ asOfParts[1] }}
          <template v-if="marks.cut"><br>{{ format(texts.git_files_marks_cut, diff!.files.length) }}</template>
        </span>
      </div>

      <div v-if="linkMissing" class="agent-files-missing" role="status">{{ texts.git_file_missing }}</div>

      <div ref="scroller" class="agent-files-scroll">
        <div v-if="view.failed" class="tw-text-text-light">{{ texts.git_files_failed }}</div>
        <div v-else-if="!view.sha" class="tw-text-text-light">{{ texts.git_loading }}</div>
        <div v-else-if="query && !found" class="tw-text-text-light">{{ texts.git_loading }}</div>
        <div v-else-if="found && !found.length" class="tw-text-text-light">{{ texts.git_files_no_match }}</div>
        <div v-else ref="treeEl" class="agent-files-tree" role="tree" :aria-label="format(texts.git_files_tree, files.name)" @keydown="onTreeKey">
          <template v-if="found">
            <div v-for="r in found" :key="r.path" role="none" class="agent-files-item">
              <component
                :is="r.gone ? 'div' : 'a'" role="treeitem" aria-level="1" class="agent-files-row" :class="{gone: r.gone}"
                :data-key="`found:${r.path}`" :tabindex="tabKey === `found:${r.path}` ? 0 : -1" :href="r.gone ? undefined : fileUrl(r.path)"
                :title="r.gone ? texts.git_files_deleted : r.path" :aria-current="opened === r.path ? 'true' : undefined"
                @focus="onRowFocus(`found:${r.path}`)" @click="r.gone ? showChange(r.path) : onFileClick($event, r.path, `found:${r.path}`)"
              >
                <template v-if="r.mark"><SvgIcon :name="statusIcon(r.mark).icon" :class="statusIcon(r.mark).color" :size="14"/><span class="tw-sr-only">{{ statusText(r.mark) }}</span></template>
                <SvgIcon v-else name="octicon-file" :size="14" class="agent-files-icon"/>
                <span class="agent-files-name"><template v-for="(p, i) in r.parts" :key="i"><mark v-if="p.match" :class="{dir: p.dir}">{{ p.text }}</mark><span v-else-if="p.dir" class="dir">{{ p.text }}</span><template v-else>{{ p.text }}</template></template></span>
                <span v-if="newTags && r.mark?.status === 'added'" class="agent-files-new">{{ texts.project_file_new }}</span>
                <template v-if="r.mark">
                  <span v-if="r.mark.additions" class="agent-files-count tw-text-green">+{{ count(r.mark.additions) }}</span>
                  <span v-if="r.mark.deletions" class="agent-files-count tw-text-red">−{{ count(r.mark.deletions) }}</span>
                </template>
              </component>
              <AgentTaskFileActs class="agent-files-acts" look="row" :path="r.path" :texts="texts" :ask="ask" :edit="fileEdit(files.edit_url, r.path, working, foundEditable(r))" @ask="emit('ask', r.path)"/>
            </div>
          </template>
          <template v-else>
            <template v-for="r in rows" :key="rowKey(r)">
              <div v-if="r.kind === 'loading'" class="agent-files-row agent-files-note" :style="indent(r.depth)" role="none">{{ texts.git_loading }}</div>
              <div
                v-else-if="r.kind === 'more'" role="treeitem" :aria-level="r.depth + 1" class="agent-files-row agent-files-note agent-files-more" :style="indent(r.depth)"
                :data-key="rowKey(r)" :tabindex="tabKey === rowKey(r) ? 0 : -1" @focus="onRowFocus(rowKey(r))" @click="reader.open(r.path, true)"
              >
                {{ format(texts.git_files_more, r.more!) }}
              </div>
              <div
                v-else-if="r.kind === 'dir'" role="treeitem" :aria-level="r.depth + 1" :aria-expanded="open.has(r.path)" class="agent-files-row dir" :class="{gone: r.gone}"
                :style="indent(r.depth)" :data-key="rowKey(r)" :tabindex="tabKey === rowKey(r) ? 0 : -1" @focus="onRowFocus(rowKey(r))" @click="toggle(r.path)"
              >
                <SvgIcon :name="open.has(r.path) ? 'octicon-chevron-down' : 'octicon-chevron-right'" :size="12" class="agent-files-chev"/>
                <!-- eslint-disable-next-line vue/no-v-html -->
                <span v-if="r.node" class="agent-files-icon tw-contents" v-html="open.has(r.path) && r.node.entryIconOpen ? r.node.entryIconOpen : r.node.entryIcon"/>
                <SvgIcon v-else :name="open.has(r.path) ? 'octicon-file-directory-open-fill' : 'octicon-file-directory-fill'" :size="14" class="agent-files-icon"/>
                <span class="agent-files-name">{{ r.name }}</span>
                <span v-if="r.changed" class="agent-files-dot" :title="texts.git_files_changed_here"/>
              </div>
              <div v-else role="none" class="agent-files-item">
                <component
                  :is="r.gone ? 'div' : 'a'" role="treeitem" :aria-level="r.depth + 1" class="agent-files-row" :class="{gone: r.gone}" :style="indent(r.depth)"
                  :data-key="rowKey(r)" :tabindex="tabKey === rowKey(r) ? 0 : -1"
                  :href="r.gone ? undefined : r.node?.entryMode === 'commit' ? r.node.submoduleUrl || undefined : fileUrl(r.path)"
                  :title="r.gone ? texts.git_files_deleted : r.path" :aria-current="opened === r.path ? 'true' : undefined"
                  @focus="onRowFocus(rowKey(r))" @click="r.gone ? showChange(r.path) : opensFile(r) && onFileClick($event, r.path, rowKey(r))"
                >
                  <span class="agent-files-chev"/>
                  <template v-if="r.mark"><SvgIcon :name="statusIcon(r.mark).icon" :class="statusIcon(r.mark).color" :size="14"/><span class="tw-sr-only">{{ statusText(r.mark) }}</span></template>
                  <!-- eslint-disable-next-line vue/no-v-html -->
                  <span v-else-if="r.node" class="agent-files-icon tw-contents" v-html="r.node.entryIcon"/>
                  <span class="agent-files-name">{{ r.name }}</span>
                  <span v-if="newTags && r.mark?.status === 'added'" class="agent-files-new">{{ texts.project_file_new }}</span>
                  <template v-if="r.mark && !r.mark.binary">
                    <span v-if="r.mark.additions" class="agent-files-count tw-text-green">+{{ count(r.mark.additions) }}</span>
                    <span v-if="r.mark.deletions" class="agent-files-count tw-text-red">−{{ count(r.mark.deletions) }}</span>
                  </template>
                </component>
                <AgentTaskFileActs
                  class="agent-files-acts" look="row" :path="r.path" :texts="texts" :ask="ask" :edit="fileEdit(files.edit_url, r.path, working, editable(r))"
                  @ask="emit('ask', r.path)"
                />
              </div>
            </template>
          </template>
        </div>
      </div>
    </div>
    <AgentTaskFile
      v-if="opened" :sha="files.sha" :path="opened" :mark="openMark" :code-url="fileCodeUrl" :task-url="taskUrl" :texts="texts"
      :back="!wide" :phone="phone" :ask="ask" :edit-url="files.edit_url" :working="working"
      @back="closeFile()" @folder="showFolder" @stale="emit('stale')" @missing="onMissing" @ask="emit('ask', opened!)" @show-change="showChange(opened!)"
    />
  </div>
</template>

<style scoped>
/* the mockup's Files tab (docs/anorak/design/agents/task-files.html), its tokens as the theme's */
.agent-files {
  display: flex;
  flex-direction: column;
  min-height: 0;
}

.agent-files-treecol {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
}

.agent-files.split { /* the mockup's full screen: the tree on the left, the file on the right */
  display: grid;
  grid-template-columns: 214px minmax(0, 1fr);
  gap: 10px;
}

.agent-files.split .agent-files-treecol {
  padding-inline-end: 8px;
  border-right: 1px solid var(--color-secondary);
}

.agent-files-missing {
  padding: 0 2px 6px;
  color: var(--color-text-light-2);
  font-size: 11.5px;
}

.agent-files-row[aria-current="true"] {
  background: var(--color-active);
  box-shadow: inset 2px 0 0 var(--color-purple);
}

.agent-files-tools {
  display: flex;
  align-items: center;
  gap: 2px;
  margin-bottom: 6px;
}

.agent-files-filter {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  height: 26px;
  padding: 0 8px;
  margin-inline-end: 2px;
  border: 1px solid var(--color-input-border);
  border-radius: 6px;
  background: var(--color-body);
  color: var(--color-text-light-3);
  font-size: 12px;
}

.agent-files-filter.typed,
.agent-files-filter:focus-within {
  color: var(--color-text);
}

.agent-files-filter input {
  flex: 1;
  min-width: 0;
  padding: 0;
  border: 0;
  outline: 0;
  background: none;
  color: var(--color-text);
  font-size: 12px;
}

.agent-files-filter input::placeholder {
  color: var(--color-text-light-3);
}

.agent-files-filter input::-webkit-search-cancel-button {
  display: none; /* the filter's own ✕ */
}

.agent-files-clear {
  display: flex;
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-light-3);
  cursor: pointer;
}

.agent-files-asof {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  padding: 0 2px 6px;
  margin-bottom: 4px;
  border-bottom: 1px solid var(--color-secondary);
  color: var(--color-text-light-3);
  font-size: 11.5px;
  line-height: 1.4;
}

.agent-files-start {
  color: var(--color-text-light);
}

.agent-files-busy-dot {
  flex: none;
  width: 7px;
  height: 7px;
  margin-top: 4px;
  border-radius: 50%;
}

.agent-files-scroll { /* scrolls inside the card, as a long list of changes does */
  max-height: max(240px, calc(100dvh - 240px));
  overflow-y: auto;
}

.agent-files.full {
  flex: 1;
}

.agent-files.full .agent-files-scroll {
  flex: 1;
  max-height: none;
}

.agent-files.full .agent-files-treecol {
  flex: 1;
}

.agent-files.full.split {
  grid-template-rows: minmax(0, 1fr);
}

.agent-files-tree {
  font-size: 12px;
  line-height: 1.45;
}

.agent-files-row {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 3px 4px;
  border-radius: 5px;
  color: var(--color-text);
  white-space: nowrap;
  cursor: pointer;
}

.agent-files-row:hover,
.agent-files-row:focus-visible {
  background: var(--color-box-header);
  color: var(--color-text);
}

.agent-files-row:focus-visible {
  outline: 0;
}

/* a file's buttons (the mockup's .racts) over the end of its row, while it's pointed at or the focus is on it or them;
   a touch screen has them in the open file only */
.agent-files-item {
  position: relative;
}

.agent-files-item > .agent-files-acts {
  position: absolute;
  top: 50%;
  right: 2px;
  visibility: hidden;
  border-radius: 5px;
  background: var(--color-box-header);
  transform: translateY(-50%);
}

.agent-files-item:hover > .agent-files-acts,
.agent-files-item:focus-within > .agent-files-acts {
  visibility: visible;
}

.agent-files-item:focus-within > .agent-files-row {
  background: var(--color-box-header);
}

@media (hover: none) {
  .agent-files-item > .agent-files-acts {
    display: none;
  }
}

.agent-files-row.dir {
  color: var(--color-text-light-2);
  user-select: none;
}

.agent-files-chev {
  flex: none;
  width: 12px;
  color: var(--color-text-light-3);
}

.agent-files-icon {
  color: var(--color-text-light-3);
}

.agent-files-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  font-family: var(--fonts-monospace);
}

.agent-files-row.dir .agent-files-name {
  flex: 0 1 auto;
}

.agent-files-row.gone .agent-files-name {
  color: var(--color-text-light-3);
  text-decoration: line-through;
}

.agent-files-name .dir {
  color: var(--color-text-light-3);
}

.agent-files-name mark {
  border-radius: 2px;
  color: inherit;
}

.agent-files-dot {
  flex: none;
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--color-blue);
}

.agent-files-count {
  font-family: var(--fonts-monospace);
}

.agent-files-new { /* the mockup's tag: a file this chat added to the project */
  margin-left: auto;
  padding: 0 5px;
  border-radius: 99px;
  font-size: 10px;
  background: var(--color-green-badge-bg);
  color: var(--color-green);
}

.agent-files-note {
  color: var(--color-text-light-3);
  cursor: default;
}

.agent-files-more {
  color: var(--color-primary);
  cursor: pointer;
}
</style>
