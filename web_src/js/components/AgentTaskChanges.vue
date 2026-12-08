<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTaskDiffPatch from './AgentTaskDiffPatch.vue';
import {GET} from '../modules/fetch.ts';
import {copyToClipboardWithFeedback} from '../modules/clipboard.ts';
import {localUserSettings} from '../modules/user-settings.ts';
import {LoadQueue, treeRows, type DiffRow, type DiffRows, type TreeRow} from '../features/agents/diff-view.ts';
import type {DiffFile, TaskDiff, TaskGit} from '../features/agents/task-git.ts';
import type {SvgName} from '../svg.ts';

// The task's changes: every file folded until clicked, any number open, read one column or side by side, and with
// room to spare the list beside them.
const props = defineProps<{git: TaskGit, taskUrl: string, texts: Record<string, string>}>();
const head = computed(() => props.git.branch?.head_sha ?? '');

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

// the reader's view, kept for every task like the wrap toggle always was
function setting(key: string) {
  const value = shallowRef(localUserSettings.getBoolean(key));
  watch(value, (v) => localUserSettings.setBoolean(key, v));
  return value;
}
const wrap = setting('agents-diff-wrap');
const split = setting('agents-diff-split');
const ignoreSpace = setting('agents-diff-whitespace');
const folders = setting('agents-diff-tree');

// side by side and the list beside the files want room, which the panel's own width says
const root = useTemplateRef<HTMLElement>('root');
const wide = shallowRef(false);
const resized = new ResizeObserver(([entry]) => { wide.value = entry.contentRect.width >= 720 });
onMounted(() => resized.observe(root.value!));
onBeforeUnmount(() => resized.disconnect());
const sideBySide = computed(() => split.value && wide.value);

const diff = shallowRef<TaskDiff | null>(null);
const failed = shallowRef(false);
const open = shallowRef(new Set<string>());
const folded = shallowRef(new Set<string>()); // folders in the folders view
type FilePatch = {rows?: DiffRow[], truncated?: boolean, binary?: boolean, failed?: boolean};
const patches = shallowRef(new Map<string, FilePatch>());
const deletedShown = shallowRef(new Set<string>()); // a deleted file's lines load on request

let readKey = ''; // the head and view the shown diff is for
let reading = false; // the shown list is the last head's until the new one answers, so nothing loads from it
let headSeen = '';
const queue = new LoadQueue(4, loadPatch);

function setPatch(path: string, p: FilePatch) {
  patches.value = new Map(patches.value).set(path, p);
}

async function readDiff() {
  const key = `${head.value}:${ignoreSpace.value}`;
  readKey = key;
  reading = true;
  failed.value = false;
  queue.clear();
  patches.value = new Map();
  try {
    const resp = await GET(`${props.taskUrl}/git/diff?sha=${encodeURIComponent(head.value)}${ignoreSpace.value ? '&whitespace=ignore' : ''}`);
    if (resp.status === 409) { // a moved head, which the git answer that follows names, or a branch git can't compare
      const refusal: {error?: string} = await resp.json().catch(() => ({}));
      if (key === readKey) failed.value = refusal.error !== 'stale';
      return;
    }
    if (!resp.ok) throw new Error(`diff: ${resp.status}`);
    const body: TaskDiff = await resp.json();
    if (key !== readKey) return;
    diff.value = body;
    const paths = new Set(body.files.map((f) => f.path));
    open.value = new Set([...open.value].filter((p) => paths.has(p))); // what's still changed stays open
    if (headSeen !== head.value && body.files.length === 1) open.value = new Set([body.files[0].path]);
    headSeen = head.value;
    reading = false; // a moved head stays reading until the git answer naming the new one
    await nextTick();
    observeOpen();
  } catch {
    if (key === readKey) failed.value = true;
  }
}
watch([head, ignoreSpace], () => { if (head.value) readDiff() }, {immediate: true});
watch(() => props.git, () => { if (failed.value && head.value) readDiff() }); // each git answer tries a failed read again

async function loadPatch(path: string) {
  const key = readKey;
  try {
    const resp = await GET(`${props.taskUrl}/git/diff/rows?sha=${encodeURIComponent(head.value)}&path=${encodeURIComponent(path)}${ignoreSpace.value ? '&whitespace=ignore' : ''}`);
    if (!resp.ok) throw new Error(`rows: ${resp.status}`);
    const body: DiffRows = await resp.json();
    if (key === readKey) setPatch(path, {rows: body.rows, truncated: body.truncated, binary: body.binary});
  } catch {
    if (key === readKey) setPatch(path, {failed: true});
  }
}

// an open file's rows load once it comes near the view, so opening every file doesn't ask for all of them at once
const blocks = new Map<string, Element>();
const seen = new IntersectionObserver((entries) => {
  for (const e of entries) {
    const path = (e.target as HTMLElement).dataset.path!;
    if (e.isIntersecting && wantsRows(path)) queue.add(path);
  }
}, {rootMargin: '400px 0px'});
onBeforeUnmount(() => seen.disconnect());
const fileOf = (path: string) => diff.value?.files.find((f) => f.path === path);
const wantsRows = (path: string) => !reading && open.value.has(path) && !patches.value.has(path) && (fileOf(path)?.status !== 'deleted' || deletedShown.value.has(path));
function setBlock(path: string, el: Element | null) {
  const old = blocks.get(path);
  if (old === el) return;
  if (old) seen.unobserve(old);
  if (el) {
    blocks.set(path, el);
    seen.observe(el);
  } else {
    blocks.delete(path);
  }
}
function observeOpen() { // a block already in view stays in view, so ask again after a change of what it wants
  for (const el of blocks.values()) {
    seen.unobserve(el);
    seen.observe(el);
  }
}

async function toggle(path: string) {
  const next = new Set(open.value);
  if (!next.delete(path)) next.add(path);
  open.value = next;
  await nextTick();
  observeOpen();
}
async function reveal(path: string) { // the list beside the files: open it and go there
  if (!open.value.has(path)) await toggle(path);
  blocks.get(path)?.scrollIntoView({block: 'start'});
}
const allOpen = computed(() => diff.value!.files.every((f) => open.value.has(f.path)));
async function toggleAll() {
  open.value = allOpen.value ? new Set() : new Set(diff.value!.files.map((f) => f.path));
  await nextTick();
  observeOpen();
}
async function showDeleted(path: string) {
  deletedShown.value = new Set(deletedShown.value).add(path);
  await nextTick();
  observeOpen();
}
function toggleFolder(path: string) {
  const next = new Set(folded.value);
  if (!next.delete(path)) next.add(path);
  folded.value = next;
}

async function expand(path: string, index: number, direction: string) {
  const p = patches.value.get(path)!;
  const gap = p.rows![index].gap!;
  const key = readKey;
  const q = new URLSearchParams({
    sha: head.value, path, direction, last_left: String(gap.last_left), last_right: String(gap.last_right), left: String(gap.left),
    right: String(gap.right), left_size: String(gap.left_size), right_size: String(gap.right_size),
  });
  try {
    const resp = await GET(`${props.taskUrl}/git/diff/lines?${q}`);
    if (!resp.ok) throw new Error(`lines: ${resp.status}`);
    const lines: DiffRow[] = await resp.json();
    if (key !== readKey || patches.value.get(path) !== p) return;
    const rows = [...p.rows!];
    rows.splice(index, 1, ...lines); // the gap gives way to its lines, and to what's still hidden
    setPatch(path, {...p, rows});
  } catch {} // the gap stays, to try again
}

const tree = computed((): TreeRow[] => {
  const files = diff.value?.files ?? [];
  return folders.value ? treeRows(files, folded.value) : files.map((file) => ({kind: 'file', file, name: file.path, depth: 0}));
});
const dirOf = (path: string) => path.slice(0, path.lastIndexOf('/') + 1);
const baseOf = (path: string) => path.slice(path.lastIndexOf('/') + 1);

const statusIcons: Record<string, {icon: SvgName, color: string}> = {
  added: {icon: 'octicon-diff-added', color: 'tw-text-green'},
  deleted: {icon: 'octicon-diff-removed', color: 'tw-text-red'},
  renamed: {icon: 'octicon-diff-renamed', color: 'tw-text-yellow'},
  copied: {icon: 'octicon-diff-renamed', color: 'tw-text-yellow'},
};
const statusIcon = (f: DiffFile) => statusIcons[f.status] ?? {icon: 'octicon-diff-modified' as SvgName, color: 'tw-text-blue'};
const statusText = (f: DiffFile) => (f.old_path ? format(props.texts.git_status_renamed, f.old_path) : props.texts[`git_status_${f.status}`] ?? props.texts.git_status_modified);
const count = (n: number) => (n >= 1000 ? `${(n / 1000).toFixed(1).replace(/\.0$/, '')}k` : String(n));

function copyPath(e: MouseEvent, path: string) {
  copyToClipboardWithFeedback(e.currentTarget as HTMLElement, path);
}

// the toolbar is one tab stop, its buttons a row the arrow keys walk
function onToolbarKey(e: KeyboardEvent) {
  if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
  const items = [...(e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>('button, a')];
  const at = items.indexOf(document.activeElement as HTMLElement);
  items[(at + (e.key === 'ArrowRight' ? 1 : items.length - 1)) % items.length]?.focus();
  e.preventDefault();
}
</script>

<template>
  <div ref="root" class="agent-changes" :class="{wide}">
    <div v-if="failed" class="tw-text-text-light">{{ texts.git_changes_failed }}</div>
    <div v-else-if="!diff" class="tw-text-text-light">{{ texts.git_loading }}</div>
    <template v-else>
      <div class="agent-changes-tools" role="toolbar" :aria-label="texts.git_view" @keydown="onToolbarKey">
        <span class="agent-changes-sum tw-font-mono"><span class="tw-text-green">+{{ diff.additions.toLocaleString() }}</span> <span class="tw-text-red">−{{ diff.deletions.toLocaleString() }}</span></span>
        <span class="tw-text-text-light tw-truncate">{{ diff.files.length + diff.more === 1 ? texts.git_files_one : format(texts.git_files, diff.files.length + diff.more) }}</span>
        <span class="tw-flex-1"/>
        <template v-if="diff.files.length">
          <button type="button" class="btn interact-bg agent-changes-tool" :aria-label="allOpen ? texts.git_fold_all : texts.git_open_all" :title="allOpen ? texts.git_fold_all : texts.git_open_all" @click="toggleAll">
            <SvgIcon :name="allOpen ? 'octicon-fold' : 'octicon-unfold'" :size="14"/>
          </button>
          <span class="agent-changes-seg">
            <button type="button" class="btn interact-bg agent-changes-tool" :aria-pressed="!sideBySide" :aria-label="texts.git_unified" :title="texts.git_unified" @click="split = false">
              <SvgIcon name="octicon-rows" :size="14"/>
            </button>
            <button
              type="button" class="btn interact-bg agent-changes-tool" :class="{disabled: !wide}" :aria-pressed="sideBySide" :aria-disabled="!wide"
              :aria-label="texts.git_split" :aria-describedby="wide ? undefined : 'agent-changes-split-hint'" :title="wide ? texts.git_split : texts.git_split_narrow"
              @click="wide && (split = true)"
            >
              <SvgIcon name="octicon-columns" :size="14"/>
            </button>
            <span v-if="!wide" id="agent-changes-split-hint" class="tw-sr-only">{{ texts.git_split_narrow }}</span>
          </span>
          <button type="button" class="btn interact-bg agent-changes-tool" :aria-pressed="wrap" :aria-label="texts.git_wrap" :title="texts.git_wrap" @click="wrap = !wrap">
            <SvgIcon name="octicon-wrap" :size="14"/>
          </button>
          <button type="button" class="btn interact-bg agent-changes-tool" :aria-pressed="ignoreSpace" :aria-label="texts.git_hide_whitespace" :title="texts.git_hide_whitespace" @click="ignoreSpace = !ignoreSpace">
            <span class="agent-changes-pilcrow" aria-hidden="true">¶</span>
          </button>
          <button type="button" class="btn interact-bg agent-changes-tool" :aria-pressed="folders" :aria-label="texts.git_folders" :title="texts.git_folders" @click="folders = !folders">
            <SvgIcon :name="folders ? 'octicon-list-unordered' : 'octicon-file-directory'" :size="14"/>
          </button>
        </template>
        <a class="agent-changes-full flex-text-inline" :href="diff.compare_url" :aria-label="texts.git_full_diff" :title="texts.git_full_diff">
          <SvgIcon name="octicon-link-external" :size="14"/><span v-if="wide">{{ texts.git_full_diff }}</span>
        </a>
      </div>

      <div v-if="!diff.files.length" class="tw-text-text-light">{{ texts.git_no_changes }}</div>
      <div v-else class="agent-changes-panes">
        <ul v-if="wide" class="agent-changes-list">
          <li v-for="row in tree" :key="row.kind === 'dir' ? `d:${row.path}` : row.file.path">
            <button v-if="row.kind === 'dir'" type="button" class="agent-changes-row agent-changes-dir" :style="{paddingInlineStart: `${4 + row.depth * 14}px`}" :aria-expanded="!folded.has(row.path)" @click="toggleFolder(row.path)">
              <SvgIcon :name="folded.has(row.path) ? 'octicon-chevron-right' : 'octicon-chevron-down'" :size="12"/>
              <span class="tw-truncate tw-flex-1">{{ row.name }}</span>
              <span v-if="folded.has(row.path)" class="tw-text-text-light">{{ row.files }}</span>
            </button>
            <button
              v-else type="button" class="agent-changes-row" :class="{active: open.has(row.file.path)}" :style="{paddingInlineStart: `${4 + row.depth * 14}px`}"
              :title="row.file.old_path ? `${row.file.old_path} → ${row.file.path}` : row.file.path" @click="reveal(row.file.path)"
            >
              <SvgIcon :name="statusIcon(row.file).icon" :class="statusIcon(row.file).color" :size="14"/><span class="tw-sr-only">{{ statusText(row.file) }}</span>
              <span class="agent-changes-path tw-font-mono"><span v-if="!folders" class="tw-text-text-light">{{ dirOf(row.name) }}</span>{{ folders ? row.name : baseOf(row.name) }}</span>
              <span v-if="row.file.additions" class="tw-text-green tw-font-mono">+{{ count(row.file.additions) }}</span>
              <span v-if="row.file.deletions" class="tw-text-red tw-font-mono">−{{ count(row.file.deletions) }}</span>
            </button>
          </li>
          <li v-if="diff.more" class="tw-text-text-light">{{ diff.more === 1 ? texts.git_changes_more_one : format(texts.git_changes_more, diff.more) }}</li>
        </ul>

        <ul class="agent-changes-files">
          <li v-for="row in wide ? diff.files.map((file) => ({kind: 'file', file, name: file.path, depth: 0}) as TreeRow) : tree" :key="row.kind === 'dir' ? `d:${row.path}` : row.file.path">
            <button v-if="row.kind === 'dir'" type="button" class="agent-changes-row agent-changes-dir" :style="{paddingInlineStart: `${4 + row.depth * 14}px`}" :aria-expanded="!folded.has(row.path)" @click="toggleFolder(row.path)">
              <SvgIcon :name="folded.has(row.path) ? 'octicon-chevron-right' : 'octicon-chevron-down'" :size="12"/>
              <span class="tw-truncate tw-flex-1">{{ row.name }}</span>
              <span v-if="folded.has(row.path)" class="tw-text-text-light">{{ row.files }}</span>
            </button>
            <div v-else :ref="(el) => setBlock(row.file.path, open.has(row.file.path) ? el as Element : null)" :data-path="row.file.path" class="agent-changes-file" :class="{open: open.has(row.file.path)}">
              <div class="agent-changes-head">
                <button
                  type="button" class="agent-changes-row" :style="{paddingInlineStart: `${4 + row.depth * 14}px`}" :aria-expanded="open.has(row.file.path)"
                  :title="row.file.old_path ? `${row.file.old_path} → ${row.file.path}` : row.file.path" @click="toggle(row.file.path)"
                >
                  <SvgIcon :name="open.has(row.file.path) ? 'octicon-chevron-down' : 'octicon-chevron-right'" :size="12" class="tw-text-text-light"/>
                  <SvgIcon :name="statusIcon(row.file).icon" :class="statusIcon(row.file).color" :size="14"/><span class="tw-sr-only">{{ statusText(row.file) }}</span>
                  <span class="agent-changes-path tw-font-mono"><span v-if="!folders || wide" class="tw-text-text-light">{{ dirOf(row.name) }}</span>{{ folders && !wide ? row.name : baseOf(row.name) }}</span>
                  <span v-if="row.file.binary" class="tw-text-text-light">{{ texts.git_binary }}</span>
                  <template v-else>
                    <span v-if="row.file.additions" class="tw-text-green tw-font-mono">+{{ count(row.file.additions) }}</span>
                    <span v-if="row.file.deletions" class="tw-text-red tw-font-mono">−{{ count(row.file.deletions) }}</span>
                    <span v-if="!row.file.additions && !row.file.deletions && ignoreSpace" class="tw-text-text-light">{{ texts.git_only_whitespace }}</span>
                  </template>
                </button>
                <button type="button" class="btn interact-bg agent-changes-copy" :aria-label="texts.git_copy_path" :title="texts.git_copy_path" @click="copyPath($event, row.file.path)">
                  <SvgIcon name="octicon-copy" :size="12"/>
                </button>
              </div>
              <div v-if="open.has(row.file.path)" class="agent-changes-body">
                <div v-if="row.file.status === 'deleted' && !deletedShown.has(row.file.path)" class="agent-changes-note">
                  {{ format(texts.git_deleted_file, row.file.deletions) }}
                  <button type="button" class="agent-changes-link" @click="showDeleted(row.file.path)">{{ texts.git_show_deleted }}</button>
                </div>
                <div v-else-if="!patches.get(row.file.path)" class="agent-changes-note tw-text-text-light">{{ texts.git_loading }}</div>
                <div v-else-if="patches.get(row.file.path)!.failed" class="agent-changes-note tw-text-text-light">{{ texts.git_file_failed }}</div>
                <div v-else-if="patches.get(row.file.path)!.binary" class="agent-changes-note tw-text-text-light">{{ texts.git_binary }}</div>
                <div v-else-if="!patches.get(row.file.path)!.rows!.length" class="agent-changes-note tw-text-text-light">{{ texts.git_only_whitespace }}</div>
                <template v-else>
                  <div class="agent-changes-patch">
                    <AgentTaskDiffPatch
                      :rows="patches.get(row.file.path)!.rows!" :split="sideBySide" :wrap="wrap" :texts="texts"
                      @expand="(i, d) => expand(row.file.path, i, d)"
                    />
                  </div>
                  <div v-if="patches.get(row.file.path)!.truncated" class="agent-changes-note tw-text-text-light">
                    {{ texts.git_patch_truncated }} <a :href="diff.compare_url">{{ texts.git_full_diff }}</a>
                  </div>
                </template>
              </div>
            </div>
          </li>
          <li v-if="diff.more && !wide" class="tw-text-text-light">{{ diff.more === 1 ? texts.git_changes_more_one : format(texts.git_changes_more, diff.more) }}</li>
        </ul>
      </div>
    </template>
  </div>
</template>

<style scoped>
.agent-changes.full .agent-changes-panes { /* full screen, the files take what's left of it */
  flex: 1;
  min-height: 0;
  max-height: none;
}

.agent-changes.full.wide .agent-changes-list,
.agent-changes.full.wide .agent-changes-files {
  max-height: none;
}

.agent-changes.full.wide .agent-changes-panes {
  grid-template-rows: minmax(0, 1fr);
  overflow: hidden;
}

.agent-changes-tools {
  display: flex;
  align-items: center;
  gap: 2px;
  margin-bottom: 6px;
  padding-bottom: 6px;
  border-bottom: 1px solid var(--color-secondary);
  font-size: 12px;
}

.agent-changes-sum {
  margin-inline-end: 6px;
  white-space: nowrap;
}

.agent-changes-tool {
  padding: 4px;
  border: 1px solid transparent;
}

.agent-changes-tool[aria-pressed="true"] {
  border-color: var(--color-secondary);
  background: var(--color-active);
}

.agent-changes-tool.disabled {
  opacity: 0.4;
  cursor: default;
}

.agent-changes-seg {
  display: inline-flex;
  margin-inline: 2px;
}

.agent-changes-pilcrow {
  display: inline-block;
  width: 14px;
  font-size: 14px;
  font-weight: var(--font-weight-semibold);
  line-height: 14px;
  text-align: center;
}

.agent-changes-full {
  margin-inline-start: 4px;
  white-space: nowrap;
}

.agent-changes-panes { /* the files scroll on their own, so their open headers can stick */
  max-height: max(240px, calc(100dvh - 240px));
  overflow-y: auto;
}

.agent-changes.wide .agent-changes-panes {
  display: grid;
  grid-template-columns: 260px minmax(0, 1fr);
  gap: 10px;
  overflow: visible;
}

.agent-changes.wide .agent-changes-list,
.agent-changes.wide .agent-changes-files {
  max-height: max(240px, calc(100dvh - 240px));
  overflow-y: auto;
}

.agent-changes-list {
  padding-inline-end: 8px;
  border-inline-end: 1px solid var(--color-secondary);
}

.agent-changes-list,
.agent-changes-files {
  margin: 0;
  padding-inline-start: 0;
  list-style: none;
}

.agent-changes-row {
  display: flex;
  flex: 1;
  align-items: center;
  gap: 6px;
  min-width: 0;
  width: 100%;
  padding: 3px 4px;
  border: 0;
  border-radius: var(--border-radius);
  background: none;
  color: var(--color-text);
  font-size: 12px;
  text-align: start;
  cursor: pointer;
}

.agent-changes-row:hover,
.agent-changes-row.active {
  background: var(--color-hover);
}

.agent-changes-dir {
  color: var(--color-text-light);
}

.agent-changes-path {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.agent-changes-head {
  display: flex;
  align-items: center;
  border-radius: var(--border-radius);
}

.agent-changes-file.open > .agent-changes-head { /* stays in view while its rows scroll, so folding is one click away */
  position: sticky;
  top: 0;
  z-index: 1;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius) var(--border-radius) 0 0;
  background: var(--color-box-header);
}

.agent-changes.wide .agent-changes-file:not(.open) > .agent-changes-head {
  margin-bottom: 4px;
  border: 1px solid var(--color-secondary);
}

.agent-changes-copy {
  padding: 3px;
  opacity: 0;
}

.agent-changes-head:hover > .agent-changes-copy,
.agent-changes-copy:focus-visible {
  opacity: 1;
}

.agent-changes-body {
  margin-bottom: 6px;
  border: 1px solid var(--color-secondary);
  border-top: 0;
  border-radius: 0 0 var(--border-radius) var(--border-radius);
}

.agent-changes-patch {
  overflow-x: auto;
}

.agent-changes-note {
  padding: 6px 8px;
}

.agent-changes-link {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-primary);
  cursor: pointer;
}
</style>
