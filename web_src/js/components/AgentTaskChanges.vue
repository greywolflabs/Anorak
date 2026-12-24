<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentTaskDiffPatch, {type PatchNote} from './AgentTaskDiffPatch.vue';
import AgentTaskNote, {type BoxFocus} from './AgentTaskNote.vue';
import AgentTaskNotes from './AgentTaskNotes.vue';
import AgentTaskFileActs from './AgentTaskFileActs.vue';
import {GET} from '../modules/fetch.ts';
import {localUserSettings} from '../modules/user-settings.ts';
import {LoadQueue, treeRows, type DiffGap, type DiffRow, type DiffRows, type TreeRow} from '../features/agents/diff-view.ts';
import {htmlText, noteWhere, placeNote, sortNotes, type LineNote, type LineNotes, type NoteBox, type NoteSpot, type Picked, type SideLines} from '../features/agents/line-notes.ts';
import {changeEdits, diffIgnoreSpace, fileEdit, FileReader} from '../features/agents/task-files.ts';
import {changesHead, type DiffFile, type TaskDiff, type TaskGit} from '../features/agents/task-git.ts';
import type {SvgName} from '../svg.ts';

// The task's changes: every file folded until clicked, any number open, read one column or side by side, and with
// room to spare the list beside them.
const props = defineProps<{git: TaskGit, taskUrl: string, texts: Record<string, string>, ask: boolean, working: boolean, notes?: LineNotes | null, comparePage?: boolean}>(); // comparePage: the full diff is this page
const emit = defineEmits<{
  'diff': [diff: TaskDiff | null], // the Files tab marks its tree with the same list
  'open-file': [path: string], 'ask': [path: string], 'send-notes': [paths: string[]],
}>();
const head = computed(() => changesHead(props.git));

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

// the reader's view, kept for every task like the wrap toggle always was
function setting(key: string, def = false) {
  const value = shallowRef(localUserSettings.getBoolean(key, def));
  watch(value, (v) => localUserSettings.setBoolean(key, v));
  return value;
}
const phoneProject = (props.comparePage || Boolean(props.git.project || props.git.same_files)) && window.matchMedia('(max-width: 640px)').matches;
const wrap = setting('agents-diff-wrap', phoneProject); // a project's files are mostly prose, which a phone can't scroll sideways to read
const split = setting('agents-diff-split');
const ignoreSpace = diffIgnoreSpace; // shared with an open file's bars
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
let going: {note: NoteSpot, steps: number} | null = null; // the note on its way into view
const queue = new LoadQueue(4, loadPatch);

function setPatch(path: string, p: FilePatch) {
  patches.value = new Map(patches.value).set(path, p);
}

async function readDiff() {
  const key = `${head.value}:${ignoreSpace.value}`;
  readKey = key;
  reading = true;
  going = null;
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
    emit('diff', body);
    const paths = new Set(body.files.map((f) => f.path));
    open.value = new Set([...open.value].filter((p) => paths.has(p))); // what's still changed stays open
    if (props.comparePage && !headSeen) open.value = paths; // the page is for reading them
    else if (headSeen !== head.value && body.files.length === 1) open.value = new Set([body.files[0].path]);
    headSeen = head.value;
    reading = false; // a moved head stays reading until the git answer naming the new one
    await nextTick();
    observeOpen();
    if (pendingReveal) revealChange(pendingReveal);
    placeNotes();
  } catch {
    if (key === readKey) failed.value = true;
  }
}
watch([head, ignoreSpace], () => { if (head.value) readDiff() }, {immediate: true});
watch(() => props.git, () => { // each git answer tries a failed read again
  if (failed.value && head.value) readDiff();
  else if (!reading) placeNotes();
});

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
// revealChange opens a file for the Files tab, its old lines too when deleted, and gives it the focus; asked before
// the list for the head is in, it waits for it
let pendingReveal = '';
async function revealChange(path: string) {
  pendingReveal = path;
  if (reading || !fileOf(path)) return;
  pendingReveal = '';
  folded.value = new Set([...folded.value].filter((d) => !path.startsWith(`${d}/`)));
  if (fileOf(path)!.status === 'deleted') deletedShown.value = new Set(deletedShown.value).add(path);
  await reveal(path);
  blocks.get(path)?.querySelector<HTMLElement>('.agent-changes-head > .agent-changes-row')?.focus();
}
defineExpose({revealChange});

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

// notes on lines: one box at a time is being written, kept here
// while its rows are read again, and in the browser with the notes
type OpenBox = NoteBox & {inBar: boolean, focus: BoxFocus};
const keptBox = props.notes?.box();
const box = shallowRef<OpenBox | null>(keptBox ? {...keptBox, ...props.notes!.list.find((n) => n.id === keptBox.id), text: keptBox.text, inBar: false, focus: ''} : null);
watch(box, (b) => {
  if (!b) props.notes?.keepBox(null);
  else {
    const {inBar: _, focus: __, ...kept} = b;
    props.notes?.keepBox(kept);
  }
});
watch([box, () => props.notes?.list], ([b, list]) => { // its note removed or sent meanwhile, also in another tab: a new one
  if (b?.id && !list?.some((n) => n.id === b.id)) box.value = {...b, id: ''};
}, {immediate: true, flush: 'sync'});
const paths = computed(() => diff.value?.files.map((f) => f.path) ?? []);
const noteList = computed(() => sortNotes(props.notes?.list ?? [], paths.value));
const listed = computed(() => new Set(paths.value));
const shownIn = (rows: DiffRow[], n: NoteSpot) => rows.some((r) => r.kind !== 'hunk' && r[n.side] === n.end);
const boxInBar = computed(() => {
  const b = box.value;
  if (!b) return false;
  const rows = patches.value.get(b.path)?.rows;
  return b.inBar || Boolean(b.stale) || !listed.value.has(b.path) || !open.value.has(b.path) || Boolean(rows && !shownIn(rows, b));
});
function patchNotes(path: string): PatchNote[] {
  if (!props.notes) return [];
  const b = box.value;
  const out: PatchNote[] = props.notes.list.filter((n) => n.path === path && n.sha === head.value && !n.stale && n.id !== b?.id).map((n) => ({key: n.id, spot: n}));
  if (b?.path === path && b.sha === head.value && !boxInBar.value) out.push({key: 'box', spot: b, box: b.id ? 'edit' : 'new'});
  return out;
}
function saveBox() {
  const b = box.value;
  if (!b?.text.trim() || !props.notes) return;
  box.value = null;
  const {id, text, inBar: _, focus: __, ...spot} = b;
  if (id) props.notes.edit(id, text.trim());
  else props.notes.add({...spot, ref: undefined, id: `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}`, text: text.trim()});
}
function pickedLines(path: string, {rows: _, ...picked}: Picked, more: boolean) {
  const spot = {...picked, path, sha: head.value};
  if (more && box.value) {
    box.value = {...box.value, ...spot};
    return;
  }
  saveBox(); // one being written is kept
  box.value = {...spot, id: '', text: '', inBar: false, focus: 'now'};
}
function editNote(id: string, inBar: boolean) {
  saveBox();
  const note = props.notes!.list.find((n) => n.id === id);
  if (note) box.value = {...note, inBar, focus: 'now'};
}
const setBox = (more: Partial<OpenBox>) => { if (box.value) box.value = {...box.value, ...more} };

// the agent pushed: find each note's lines in the new head's files, one file at a time
const files = new FileReader(props.taskUrl);
const undecided = new Set<string>(); // notes a head's files couldn't say anything about
let placing = '';
async function sideLines(note: NoteSpot, sha: string): Promise<{path: string, at: SideLines, whole: boolean} | 'gone' | 'stale' | null> {
  const f = fileOf(note.path) ?? diff.value!.files.find((c) => c.old_path === note.path);
  const at: SideLines = new Map();
  if (note.side === 'old') {
    if (!f) return diff.value!.more ? null : 'gone';
    const resp = await GET(`${props.taskUrl}/git/diff/rows?sha=${encodeURIComponent(sha)}&path=${encodeURIComponent(f.path)}`); // never without the whitespace changes
    if (!resp.ok) return 'stale'; // asked again with the next git answer
    const body: DiffRows = await resp.json();
    for (const r of body.rows) if (r.old && r.kind !== 'hunk') at.set(r.old, {text: htmlText(r.html), del: r.kind === 'del'});
    return {path: f.path, at, whole: !body.truncated};
  }
  let answer = await files.read(sha, note.path);
  let path = note.path;
  if (answer && 'refused' in answer && answer.refused === 'not_found') {
    if (!f || f.path === note.path) return 'gone';
    path = f.path;
    answer = await files.read(sha, path);
  }
  if (!answer || 'refused' in answer) return answer && answer.refused === 'not_found' ? 'gone' : 'stale';
  if (answer.file.kind !== 'text') return answer.file.kind === 'too_large' ? null : 'gone';
  for (const [i, html] of (answer.file.rows ?? []).entries()) at.set(i + 1, {text: htmlText(html)});
  return {path, at, whole: !answer.file.truncated};
}
async function placeNotes() {
  const sha = head.value;
  if (!props.notes || placing === sha) return;
  const was = box.value;
  const wanting = [...props.notes.list, ...(was ? [{...was, id: 'box'}] : [])]
    .filter((n) => n.sha !== sha && !undecided.has(`${n.id}:${sha}`));
  if (!wanting.length) return;
  placing = sha;
  const read = new Map<string, Awaited<ReturnType<typeof sideLines>>>();
  const placed = new Map<string, Partial<NoteSpot>>();
  try {
    for (const n of wanting) {
      const key = `${n.side}:${n.path}`;
      if (!read.has(key)) read.set(key, await sideLines(n, sha));
      if (sha !== head.value) return; // the newer head's diff places them
      const lines = read.get(key)!;
      if (lines === 'stale') continue;
      const found = lines === 'gone' ? 'stale' : lines && placeNote(n, lines.at, lines.whole);
      if (found === 'stale') placed.set(n.id, {sha, stale: true});
      else if (found && typeof lines === 'object') placed.set(n.id, {sha, stale: false, path: lines!.path, start: found.start, end: found.start + n.lines.length - 1});
      else undecided.add(`${n.id}:${sha}`);
    }
  } catch { // no answer: again with the next git answer
  } finally {
    if (placing === sha) placing = '';
  }
  if (sha !== head.value) return;
  const b = box.value;
  if (b && b.sha !== sha) { // else opened on this head's lines meanwhile
    const same = was?.path === b.path && was.side === b.side && was.start === b.start && was.end === b.end;
    setBox(placed.get(same ? 'box' : b.id) ?? {inBar: true}); // not placed, it stays in sight
  }
  if (placed.size) props.notes?.placed(placed);
}

// going to a note's lines opens its file, unfolds the hidden lines down to them once its rows are in, and scrolls there
async function showNote(note: NoteSpot) {
  if (fileOf(note.path)!.status === 'deleted') deletedShown.value = new Set(deletedShown.value).add(note.path);
  going = {note, steps: 50};
  await reveal(note.path);
  goOn();
}
async function goOn() {
  const p = going && patches.value.get(going.note.path);
  if (!going || !p) return;
  const {note} = going;
  const row = p.rows?.findIndex((r) => r.kind !== 'hunk' && r[note.side] === note.end) ?? -1;
  if (row >= 0) {
    going = null;
    await nextTick();
    blocks.get(note.path)?.querySelector(`[data-row="${row}"]`)?.scrollIntoView({block: 'center'});
    return;
  }
  const ends = (g: DiffGap) => (note.side === 'new' ? [g.last_right, g.right] : [g.last_left, g.left]);
  const at = p.rows?.findIndex((r) => r.gap && note.end > ends(r.gap)[0] && note.end <= ends(r.gap)[1]) ?? -1;
  if (at < 0 || !going.steps--) {
    going = null;
    return;
  }
  const gap = p.rows![at].gap!;
  const [last, next] = ends(gap);
  await expand(note.path, at, gap.expand === 'updown' ? (note.end - last < next - note.end ? 'down' : 'up') : gap.expand);
  if (patches.value.get(note.path) === p) going = null; // no answer; else the watch below goes on
}
watch(patches, goOn);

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

// a changed file in Files and the editor: not once deleted, nor a submodule; a renamed one at its new path
const opens = (f: DiffFile) => Boolean(props.git.files) && f.status !== 'deleted' && !f.submodule;
const edit = (f: DiffFile) => fileEdit(props.git.files?.edit_url, f.path, props.working, changeEdits(f));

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
        <a v-if="!comparePage" class="agent-changes-full flex-text-inline" :href="diff.compare_url" :aria-label="texts.git_full_diff" :title="texts.git_full_diff">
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
                <AgentTaskFileActs
                  class="agent-changes-acts" look="row" :path="row.file.path" :texts="texts" :open="opens(row.file)" :ask="ask" :edit="edit(row.file)"
                  @open="emit('open-file', row.file.path)" @ask="emit('ask', row.file.path)"
                />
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
                      :noting="Boolean(notes)" :notes="patchNotes(row.file.path)"
                      @expand="(i, d) => expand(row.file.path, i, d)" @pick="(picked, more) => pickedLines(row.file.path, picked, more)"
                    >
                      <template #default="{note}">
                        <AgentTaskNote
                          v-if="note.box && box" :where="noteWhere(box, texts)" :text="box.text" :texts="texts" :writing="note.box" :focus="box.focus"
                          @text="setBox({text: $event})" @focus="setBox({focus: $event})" @save="saveBox" @cancel="box = null"
                        />
                        <AgentTaskNote
                          v-else :where="noteWhere(note.spot, texts)" :text="(note.spot as LineNote).text" :texts="texts"
                          @edit="editNote(note.key, false)" @remove="notes!.remove(note.key)"
                        />
                      </template>
                    </AgentTaskDiffPatch>
                  </div>
                  <div v-if="patches.get(row.file.path)!.truncated" class="agent-changes-note tw-text-text-light">
                    {{ texts.git_patch_truncated }} <a v-if="!comparePage" :href="diff.compare_url">{{ texts.git_full_diff }}</a>
                  </div>
                </template>
              </div>
            </div>
          </li>
          <li v-if="diff.more && !wide" class="tw-text-text-light">{{ diff.more === 1 ? texts.git_changes_more_one : format(texts.git_changes_more, diff.more) }}</li>
        </ul>
      </div>
    </template>
    <AgentTaskNotes
      v-if="notes && (noteList.length || boxInBar)" :notes="noteList" :in-box="notes.inBox" :listed="listed" :texts="texts" :writing="boxInBar ? box!.id : null"
      @send="emit('send-notes', paths)" @edit="editNote($event, true)" @remove="notes.remove($event)" @show="showNote"
    >
      <AgentTaskNote
        v-if="box" :where="noteWhere(box, texts)" :text="box.text" :texts="texts" :writing="box.id ? 'edit' : 'new'" :focus="box.focus"
        @text="setBox({text: $event})" @focus="setBox({focus: $event})" @save="saveBox" @cancel="box = null"
      />
    </AgentTaskNotes>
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

.agent-changes-head > .agent-changes-acts {
  margin-inline-start: 2px;
  opacity: 0;
}

.agent-changes-head:hover > .agent-changes-acts,
.agent-changes-head:focus-within > .agent-changes-acts {
  opacity: 1;
}

@media (hover: none) { /* nothing to point at: Open file shows, or Ask where there's none; the rest are in the open file */
  .agent-changes-head > .agent-changes-acts {
    opacity: 1;
  }
}

.agent-changes-body {
  margin-bottom: 6px;
  border: 1px solid var(--color-secondary);
  border-top: 0;
  border-radius: 0 0 var(--border-radius) var(--border-radius);
}

.agent-changes-patch {
  container-type: inline-size; /* what a note under a line is as wide as */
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
