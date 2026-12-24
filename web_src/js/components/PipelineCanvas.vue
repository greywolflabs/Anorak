<script setup lang="ts">
import {computed, nextTick, onBeforeUnmount, onMounted, ref, watch, type Ref} from 'vue';
import {POST} from '../modules/fetch.ts';
import {localUserSettings} from '../modules/user-settings.ts';
import SvgIcon from './SvgIcon.vue';
import PipelineFileMenu from './PipelineFileMenu.vue';
import PipelineGraph from './PipelineGraph.vue';
import PipelineProposeBar from './PipelineProposeBar.vue';
import {leavePage, usePipelineDraft} from './pipelineDraft.ts';
import {format, paletteNodes, type PaletteEntry} from './PipelineNodeEditor.utils.ts';
import {
  focusFirstItem, freeSpot, joinNames, layoutPipeline, menuKeydown, newNodeSpot, pipelineIcons, removalEffect, rowHeight, runNodeHref, snap, spotsOf,
  type MenuItem, type NodeRun, type PipelineGraphData, type Point,
} from './PipelineGraph.utils.ts';
import type {PipelineFleet} from './pipelineFleet.ts';

type Finding = {field: string; message: string; code?: string; label?: string};
type GraphData = {
  graph: PipelineGraphData | null; errors: Finding[] | null; warnings: Finding[] | null; calledBy?: string[] | null; startedBy?: number;
  startsOn?: {summary: string; link: string; action: string}; fleet?: PipelineFleet | null;
  since?: Record<string, string> | null; // an edit's answer: the nodes edited or added since the drawn run
};
type Kind = PaletteEntry;
type CanvasEditorData = {
  content: string; blob: string; repo: string; branch?: string; file: string; edit_link?: string; propose_link?: string;
  propose_off?: string; node_link?: string; files_link?: string; files_post?: string; kinds?: Kind[]; nodes_section?: string; callable?: string[]; draft_only?: boolean;
  triggers?: string[]; kinds_note?: string; move_link?: string; texts: Record<string, string>;
};
type FileOp = Record<string, unknown>;

type Trace = {data: GraphData; nodeLink: string; statuses: Record<string, NodeRun>; commit: string; since: Record<string, string> | null; runNodeLink: string};
const props = defineProps<{
  data: GraphData; texts: Record<string, string>; nodeLink: string; editor: CanvasEditorData; page: HTMLElement;
  trace: Trace | null; traceOn: Ref<boolean>; // Show run results draws the run's results on the graph being edited
}>();
const t = props.editor.texts;
const graph = ref<GraphData>(props.data);
const error = ref('');
// moved cards keep their new spot while their edit saves; each edit's spots go when that edit answers
const pending = ref(new Map<number, Record<string, Point>>());
const d = usePipelineDraft(props.editor, true, () => {
  graph.value = props.data;
  error.value = '';
  pending.value = new Map();
  if (props.editor.draft_only) showMissing(); // a discarded or proposed new file is gone from the branch's changes
});
const {draft, stale, busy, frozen, locked} = d;
const nodes = computed(() => graph.value.graph?.nodes ?? []);
const changed = computed(() => d.cs.files.value[props.editor.file] !== undefined);
const missing = ref(false); // a file only a changeset had, gone from this tab's changes
function showMissing() {
  missing.value = true;
  props.page.querySelector('#pb-missing')?.classList.remove('tw-hidden');
  for (const el of props.page.querySelectorAll('#pb-new-file-note, .pb-bar [role="tablist"], #pb-pane-yaml')) el.classList.add('tw-hidden');
}

// edit queues canvas edits, built when they reach the front from the graph the edits before them left
function edit(build: () => FileOp[] | null, done?: (json: Record<string, any>) => void, fail?: (msg: string) => void, settled?: () => void) {
  error.value = ''; // not on success, so a later edit that saves doesn't hide an earlier one's failure
  return d.queue(async (live, markFailed) => {
    const failed = (msg: string) => {
      markFailed(); // counted apart from error, which the next edit clears
      (fail ?? ((m: string) => error.value = m))(msg);
    };
    const ops = build();
    try {
      if (!ops) return; // nothing left to do, as when a move's nodes are gone
      const resp = await POST(props.editor.edit_link!, {data: {branch: props.editor.branch, file: props.editor.file, content: draft.value.content, file_ops: ops, overlay: d.overlay(), run_commit: props.trace?.commit}});
      const json = await resp.json();
      if (!live()) return;
      if (!resp.ok) {
        failed(json.errorMessage ?? resp.statusText);
        return;
      }
      graph.value = {...props.data, ...json.graph};
      d.commit(json.content, ops.length);
      done?.(json);
    } catch (err) {
      failed(String(err));
    } finally {
      settled?.();
    }
  });
}

let moves = 0;
const moved = computed(() => {
  const out = new Map<string, Point>();
  for (const spots of pending.value.values()) for (const [id, p] of Object.entries(spots)) out.set(id, p);
  return out;
});
// spotsNow is every card's spot as the graph the queued edits left draws it, and whether the file saves spots yet
function spotsNow() {
  const l = layoutPipeline(nodes.value, false, 0);
  return {spots: spotsOf(l, nodes.value.map((n) => n.id)), placed: l.placed};
}
function moveNodes(spots: Record<string, Point>) {
  const id = ++moves, shown = spotsNow();
  const all = shown.placed || moved.value.size ? spots : {...shown.spots, ...spots}; // the layout as shown, so the others hold still
  pending.value = new Map(pending.value).set(id, all);
  const unpend = () => {
    const next = new Map(pending.value);
    next.delete(id);
    pending.value = next;
  };
  edit(() => {
    const now = spotsNow(); // by the time it runs: nodes added meanwhile keep their drawn spot, removed ones are left out
    const ids = new Set(nodes.value.map((n) => n.id));
    const positions = Object.fromEntries(Object.entries(now.placed ? spots : {...now.spots, ...all}).filter(([n]) => ids.has(n)));
    return Object.keys(positions).length ? [{op: 'move_nodes', positions}] : null;
  }, undefined, undefined, unpend);
}
const tidyUp = () => edit(() => [{op: 'clear_positions'}]);
const hasSpots = computed(() => nodes.value.some((n) => n.at));
const snapKey = 'pipeline-canvas-snap';
const snapOn = ref(localUserSettings.getBoolean(snapKey, true));
function toggleSnap() {
  snapOn.value = !snapOn.value;
  localUserSettings.setBoolean(snapKey, snapOn.value);
}

// the built-in kinds, then the node files of nodes/ as the branch's changes have them
const kinds = computed(() => {
  const all = props.editor.kinds ?? [];
  if (!all.length) return all;
  const describe = (p: string, base: string) => format(t.your_node, p, t[`your_${base}`]);
  return [...all.filter((k) => k.kind !== 'custom'), ...paletteNodes(all.filter((k) => k.kind === 'custom'), d.cs.files.value, describe)];
});
const kindKey = (k: Kind) => k.uses ?? k.kind;
function addNode(k: Kind, after: string[], at?: Point) {
  const uses = k.kind === 'workflow' ? props.editor.callable![0] : k.uses;
  edit(() => {
    const {spots, placed} = spotsNow();
    const taken = Object.values(spots), below = after.length ? spots[after[0]] : undefined;
    const spot = at ?? (below ? freeSpot({x: below.x, y: snap(below.y + rowHeight)}, taken) : newNodeSpot(taken)); // under the picked card, else under the lowest
    return [{op: 'add_node', kind: k.kind, after, uses, at: spot, positions: placed ? undefined : spots}]; // one change, saving the layout as shown
  });
}

// Add nodes on the right side: click a kind to add it under the lowest card, or drag it onto the graph
const sidePane = props.page.querySelector<HTMLElement>('#pb-add-nodes');
const side = sidePane?.closest<HTMLElement>('#pb-side');
const st: Record<string, string> = sidePane ? JSON.parse(sidePane.getAttribute('data-texts')!) : {};
const dropType = 'application/x-anorak-node'; // a drag only Add nodes starts
const blankNode = Boolean(props.page.querySelector('#pb-files-app')); // the file list's dialog makes node files
const nodeFilter = ref('');
const groups = computed(() => {
  const q = nodeFilter.value.trim().toLowerCase();
  const shown = kinds.value.filter((k) => `${k.name} ${k.description}`.toLowerCase().includes(q));
  return [
    {key: 'built_in', title: st.built_in, items: shown.filter((k) => !k.base).sort((a, b) => Number(a.kind === 'workflow') - Number(b.kind === 'workflow'))}, // the mockup's order
    {key: 'yours', title: st.yours, items: shown.filter((k) => k.base)},
  ].filter((g) => g.items.length);
});
const blankShown = computed(() => blankNode && `${st.blank_agent} ${st.blank_agent_desc}`.toLowerCase().includes(nodeFilter.value.trim().toLowerCase()));
// the run's results on the graph being edited: a node the run had shows its status and opens with the run, on this
// branch when unchanged since, else at the version that ran; one added since opens as usual
const runShown = computed(() => Boolean(props.trace && props.traceOn.value));
const ran = computed(() => new Set((props.trace?.data.graph?.nodes ?? []).map((n) => n.id)));
const since = computed(() => (graph.value.since !== undefined ? graph.value.since : props.trace?.since ?? null));
const ranShown = computed(() => runShown.value && since.value === null); // nothing tells what changed since: the version that ran instead
const showDraft = () => ranShown.value && props.page.querySelector<HTMLButtonElement>('#pb-trace-toggle')!.click(); // the shared toggle, so its buttons follow
function addFromSide(k: Kind) {
  if (k.off || frozen.value) return;
  showDraft(); // the new card shows on the draft
  addNode(k, []);
  side!.dispatchEvent(new Event('pb-close-drawer')); // a drawer would hide it
}
function dragKind(e: DragEvent, k: Kind) { // the entries are role=button divs: Firefox drags no button
  if (k.off || frozen.value) {
    e.preventDefault();
    return;
  }
  e.dataTransfer!.setData(dropType, kindKey(k));
  e.dataTransfer!.effectAllowed = 'copy';
  setTimeout(showDraft); // only the draft's graph takes the drop; after dragstart, as Chrome ends a drag the page changes under
}
function placeNode(key: string, at: Point) {
  const k = kinds.value.find((x) => kindKey(x) === key);
  if (k && !k.off && !frozen.value) addNode(k, [], at);
}
function newNodeFile() {
  side!.dispatchEvent(new Event('pb-close-drawer'));
  props.page.dispatchEvent(new CustomEvent('pb-new-file', {detail: 'agent'}));
}

// a card's Add node after, and + Add node where the page has no Add nodes side (a workflow file): a list over the canvas
const palette = ref(false);
const addAfter = ref<string[]>([]); // the card the new node is wired after; + Add node adds an unwired node
const paletteMenu = ref<HTMLElement | null>(null);
const fab = ref<HTMLButtonElement | null>(null);
let opener: HTMLElement | null = null; // the control the list opened from, which places it and gets focus back
// the list opens above its opener, as tall as its rows up to the room above it in the window, so a short graph doesn't
// clip it; below when there's more room there
const palStyle = ref<Record<string, string>>({});
function placePalette() {
  const r = (opener ?? fab.value)?.getBoundingClientRect();
  if (!r || !palette.value) return;
  const above = r.top - 16, below = window.innerHeight - r.bottom - 16;
  const at = above >= below ? {top: 'auto', bottom: `${window.innerHeight - r.top + 8}px`} : {top: `${r.bottom + 8}px`, bottom: 'auto'};
  palStyle.value = {position: 'fixed', right: `${Math.max(8, window.innerWidth - r.right)}px`, ...at, maxHeight: `${Math.max(above, below)}px`};
}
async function openPalette(after: string[], from: HTMLElement | null) {
  addAfter.value = after;
  opener = from;
  palette.value = true;
  placePalette();
  await nextTick();
  focusFirstItem(paletteMenu.value);
}
function leavePalette(refocus: boolean) {
  palette.value = false;
  if (refocus) (opener ?? fab.value)?.focus();
}
function pickFromPalette(k: Kind) {
  if (k.off) return;
  leavePalette(true);
  addNode(k, addAfter.value);
}
const closePalette = () => palette.value = false;

// a node's ⋯ menu, with the dialogs it opens
const menu = computed<MenuItem[]>(() => [
  {key: 'open', label: t.open},
  {key: 'after', label: t.add_after},
  {key: 'rename', label: t.rename},
  {key: 'delete', label: t.delete, danger: true},
]);
type Ask = {kind: 'rename' | 'delete'; node: string; to: string; text: string; error: string; sending: boolean};
const ask = ref<Ask | null>(null);
const dialog = ref<HTMLDialogElement | null>(null);
// a page opens once the queued edits have saved, so leaving never trips the busy check of beforeunload; a failed
// edit keeps the canvas, where its error shows
async function openWhenSaved(href: string) {
  const before = d.cs.failed(); // also an edit that threw
  await d.drain();
  if (d.cs.failed() === before) leavePage(href);
}
function openCard(e: MouseEvent) {
  const card = (e.target as Element).closest<HTMLAnchorElement>('a.pb-node');
  if (!card || !busy.value || e.button || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
  e.preventDefault();
  openWhenSaved(card.href);
}
async function onPick(key: string, node: string) {
  if (key === 'open') {
    openWhenSaved(props.nodeLink.replace('{node}', encodeURIComponent(node)));
  } else if (key === 'after') {
    openPalette([node], props.page.querySelector<HTMLElement>(`[data-more="${CSS.escape(node)}"]`));
  } else if (!frozen.value && !busy.value) {
    ask.value = {kind: key as Ask['kind'], node, to: node, text: key === 'delete' ? deleteText(node) : '', error: '', sending: false};
    await nextTick();
    dialog.value!.showModal();
  }
}
function deleteText(node: string): string {
  const {after, needs} = removalEffect(nodes.value, node);
  if (!after.length) return t.delete_nothing;
  if (!needs.length) return format(t.delete_first, joinNames(after, t.and));
  return format(t.delete_then, joinNames(after, t.and), joinNames(needs, t.and));
}
function closeAsk() {
  if (ask.value?.sending) return;
  dialog.value?.close();
  ask.value = null;
}
function confirmAsk() {
  const a = ask.value!;
  a.sending = true;
  a.error = '';
  const op = a.kind === 'delete' ? {op: 'remove_node', node: a.node} : {op: 'rename_node', node: a.node, to: a.to.trim()};
  edit(() => [op], () => {
    a.sending = false;
    closeAsk();
  }, (msg) => {
    a.sending = false;
    a.error = msg;
  });
}

// the file bar's ⋯ menu: Make a copy opens the file list's dialog on this file, Rename opens the file at its new path
const calledBy = computed(() => graph.value.calledBy ?? []);

const runHref = (id: string) => runNodeHref(id, ran.value, since.value, {node: props.nodeLink, run: props.trace!.runNodeLink, ranAt: props.trace!.nodeLink});
const makeCopy = () => d.cs.copyOf.value = props.editor.file;
const fileRenamed = (to: string) => leavePage(props.editor.files_link! + encodeURIComponent(to));
const fileDeleted = (created: boolean) => created && leavePage(props.editor.files_link!);

// a wire is a need: the node it goes to runs after the one it comes from
const addWire = (from: string, to: string) => edit(() => [{op: 'add_need', node: to, need: from}]);
const removeWire = (from: string, to: string) => edit(() => [{op: 'remove_need', node: to, need: from}]);

// the YAML tab shows the draft once there is one
const yamlPane = props.page.querySelector<HTMLElement>('#pb-pane-yaml');
const committedYAML = yamlPane?.innerHTML ?? '';
watch(() => changed.value ? draft.value.content : null, (content) => {
  if (!yamlPane) return;
  if (content === null) yamlPane.innerHTML = committedYAML;
  else yamlPane.textContent = content;
});

const blocked = computed(() => props.editor.propose_off || (stale.value ? t.stale : ''));
const editsOff = computed(() => frozen.value || locked.value); // the page's own file takes no edits
watch(() => locked.value || missing.value, (off) => side?.dispatchEvent(new CustomEvent('pb-add-nodes', {detail: !off})), {immediate: true});
const showBar = computed(() => d.cs.live !== null || d.cs.total.value > 0 || d.opened.value !== null || d.bar !== null);
const onBeforeUnload = (e: BeforeUnloadEvent) => {
  if (busy.value > 0 || !d.storable.value && d.cs.total.value > 0) e.preventDefault();
};
const closeMenus = () => palette.value = false;
onMounted(async () => {
  window.addEventListener('beforeunload', onBeforeUnload);
  window.addEventListener('scroll', placePalette, true);
  window.addEventListener('resize', placePalette);
  document.addEventListener('click', closeMenus);
  const stored = d.restore();
  if (props.editor.draft_only && !stored) {
    showMissing();
    return;
  }
  if (stored?.op === 'rename') props.page.querySelector('#pb-new-file-note')?.classList.add('tw-hidden');
  if (stored && stored.content !== props.editor.content) await edit(() => []);
});
onBeforeUnmount(() => {
  window.removeEventListener('beforeunload', onBeforeUnload);
  window.removeEventListener('scroll', placePalette, true);
  window.removeEventListener('resize', placePalette);
  document.removeEventListener('click', closeMenus);
});
</script>

<template>
  <div @click.capture="openCard">
    <template v-if="!missing">
      <div v-if="stale" class="pb-warn">{{ d.staleText.value ? format(t.stale_file, d.staleFile.value, d.staleText.value) : t.stale }} <button type="button" class="pb-addl" @click="d.reload">{{ t.stale_reload }}</button></div>
      <div v-if="error" class="pb-warn" role="alert">{{ error }}</div>
      <div v-if="draft.op === 'delete'" class="pb-warn">{{ t.file_deleted }}</div>
      <div v-else-if="d.renamedTo.value" class="pb-warn">
        <a :href="editor.files_link + encodeURIComponent(d.renamedTo.value)">{{ format(t.file_renamed, d.renamedTo.value) }}</a>
      </div>
      <PipelineGraph v-if="ranShown" :data="trace!.data" :texts="texts" :node-link="trace!.nodeLink" :statuses="trace!.statuses"/>
      <PipelineGraph
        v-else :data="graph" :texts="texts" :node-link="nodeLink" :menu="editsOff ? undefined : menu"
        :statuses="runShown ? trace!.statuses : undefined" :ran="runShown ? ran : undefined" :since="runShown ? since : undefined" :href-for="runShown ? runHref : undefined" :menu-label="t.node_menu" :min-height="kinds.length ? 380 : undefined"
        building :wiring="!editsOff" :placing="!editsOff" :snap-on="snapOn" :moved="moved" :inert="editsOff || undefined" :drop-type="sidePane && !editsOff ? dropType : undefined"
        @pick="onPick" @wire="addWire" @unwire="removeWire" @move="moveNodes" @place="placeNode"
      >
        <template #overlay>
          <div v-if="graph.graph && !nodes.length" class="pb-no-nodes">{{ sidePane ? st.no_nodes : t.no_nodes }}</div>
          <div v-if="palette" ref="paletteMenu" class="pb-pal" :style="palStyle" role="menu" @click.stop @keydown="menuKeydown($event, leavePalette)">
            <template v-for="(k, i) in kinds" :key="k.uses ?? k.kind">
              <div v-if="k.base && !kinds[i - 1]?.base" class="pb-sh pb-pal-sh" role="presentation">{{ editor.nodes_section }}</div>
              <button
                type="button" role="menuitem" :class="['pb-pi', `k-${k.base ?? k.kind}`]" :disabled="Boolean(k.off)" :title="k.off || k.title"
                @click="pickFromPalette(k)"
              >
                <span class="pb-ic"><svg viewBox="0 0 16 16"><component :is="p.tag" v-for="(p, j) in pipelineIcons[k.base ?? k.kind]" :key="j" v-bind="p.attrs"/></svg></span>
                <span><b :class="{'tw-font-mono': k.base}">{{ k.name }}</b><small>{{ k.off || k.description }}</small></span>
              </button>
            </template>
            <div v-if="editor.kinds_note" class="pb-pal-note" role="presentation">{{ editor.kinds_note }}</div>
            <a v-if="editor.move_link" class="pb-pal-move" role="menuitem" :href="editor.move_link">{{ t.move_workflows }} →</a>
          </div>
        </template>
        <template #foot>
          <div v-if="!locked && (!editsOff || kinds.length && !sidePane)" class="pb-canvas-tools">
            <template v-if="!editsOff">
              <button type="button" class="pb-btn pb-toggle" :aria-pressed="snapOn" :title="t.snap_title" @click.stop="toggleSnap">{{ t.snap }}</button>
              <button v-if="hasSpots" type="button" class="pb-btn" :title="t.tidy_title" @click.stop="tidyUp">{{ t.tidy }}</button>
            </template>
            <button v-if="kinds.length && !sidePane" ref="fab" type="button" class="pb-btn pb-fab" :disabled="frozen" aria-haspopup="menu" :aria-expanded="palette" @click.stop="palette ? closePalette() : openPalette([], null)">+ {{ t.add_node }}</button>
          </div>
        </template>
      </PipelineGraph>

      <dialog v-if="ask" ref="dialog" class="pb-mbox" aria-labelledby="pb-ask-h" @cancel.prevent="closeAsk">
        <form @submit.prevent="confirmAsk">
          <div id="pb-ask-h" class="pb-mbox-h">{{ format(ask.kind === 'delete' ? t.delete_title : t.rename_title, ask.node) }}</div>
          <div class="pb-mbox-b">
            <div v-if="ask.kind === 'delete'">{{ ask.text }}</div>
            <div v-else>
              <label class="pb-lbl" for="pb-rename-to">{{ t.rename_label }}</label>
              <input id="pb-rename-to" v-model="ask.to" class="pb-in tw-font-mono" :disabled="ask.sending" required>
            </div>
            <div v-if="ask.error" class="pb-err">{{ ask.error }}</div>
            <div class="pb-row">
              <span class="tw-flex-1"/>
              <button type="button" class="pb-btn" :disabled="ask.sending" @click="closeAsk">{{ t.cancel }}</button>
              <button type="submit" :class="['pb-btn', ask.kind === 'delete' ? 'pb-btn-danger' : 'on']" :disabled="ask.sending">{{ ask.kind === 'delete' ? t.delete : t.rename }}</button>
            </div>
          </div>
        </form>
      </dialog>
    </template>
    <Teleport v-if="sidePane && !missing" to="#pb-add-nodes">
      <label class="pb-search-box"><SvgIcon name="octicon-search" :size="16"/><input v-model="nodeFilter" class="pb-search" type="search" :placeholder="st.filter" :aria-label="st.filter" autocomplete="off"></label>
      <div class="pb-add-hint">{{ frozen ? st.frozen : st.hint }}</div>
      <template v-for="g in groups" :key="g.key">
        <div class="pb-sh">{{ g.title }}</div>
        <div
          v-for="k in g.items" :key="kindKey(k)" role="button" tabindex="0" :class="['pb-ai', `k-${k.base ?? k.kind}`]" :aria-disabled="Boolean(k.off) || frozen" :title="k.title"
          :draggable="!k.off && !frozen" @click="addFromSide(k)" @keydown.enter.prevent="addFromSide(k)" @keydown.space.prevent="addFromSide(k)" @dragstart="dragKind($event, k)"
        >
          <span class="pb-ic"><svg viewBox="0 0 16 16"><component :is="p.tag" v-for="(p, j) in pipelineIcons[k.base ?? k.kind]" :key="j" v-bind="p.attrs"/></svg></span>
          <span class="pb-ai-t"><b :class="{'tw-font-mono': k.base}">{{ k.name }}</b><small>{{ k.off || k.description }}</small></span>
          <span v-if="!k.off" class="pb-ai-drag" aria-hidden="true">⋮⋮</span>
        </div>
      </template>
      <template v-if="blankShown">
        <div class="pb-sh">{{ st.blank }}</div>
        <button type="button" class="pb-ai k-agent" :aria-disabled="frozen" @click="frozen || newNodeFile()">
          <span class="pb-ic"><svg viewBox="0 0 16 16"><component :is="p.tag" v-for="(p, j) in pipelineIcons.agent" :key="j" v-bind="p.attrs"/></svg></span>
          <span class="pb-ai-t"><b>{{ st.blank_agent }}</b><small>{{ st.blank_agent_desc }}</small></span>
        </button>
      </template>
      <div v-if="!groups.length && !blankShown" class="pb-add-hint">{{ st.no_match }}</div>
    </Teleport>
    <Teleport v-if="showBar" to="#pb-save-slot">
      <PipelineProposeBar :d="d" :file="editor.file" :texts="t" :blocked="blocked" :node-link="editor.node_link" :files-link="editor.files_link" @discard="d.reset"/>
    </Teleport>
    <Teleport v-if="!missing && editor.files_post" to=".pb-bar">
      <PipelineFileMenu
        :d="d" :file="editor.file" :branch="editor.branch" :files-post="editor.files_post!" :texts="t" :callers="calledBy" :triggers="editor.triggers" copy
        @copy="makeCopy" @renamed="fileRenamed" @deleted="fileDeleted"
      />
    </Teleport>
  </div>
</template>
