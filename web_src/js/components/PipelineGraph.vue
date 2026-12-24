<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, ref, watch} from 'vue';
import {
  clampSpot, columnWidth, dropSpot, edge, fitScale, focusFirstItem, gridStep, layoutPipeline, maxScale, menuKeydown, minScale, pipelineZoom, wireFocusMoves, wireTargets, nodeHeight, nodeWidth,
  pipelineNodeEngine, pipelineNodeSummary, pipelineIcons, snapWithin, traceGlyphs, traceSubtitle, type MenuItem, type NodeRun, type PipelineGraphData, type PipelineLayout, type PipelineNode, type Point,
} from './PipelineGraph.utils.ts';
import {format} from './PipelineNodeEditor.utils.ts';
import {engineName} from '../features/agents/agent-profiles.ts';
import {findingHint, fleetTemplateFor, runsOnLabels, type PipelineFleet, type PipelineFleetTemplate} from './pipelineFleet.ts';

type Finding = {field: string; message: string; code?: string; label?: string};
type StartsOn = {summary: string; link?: string; action?: string}; // a workflow file's on:, and its page; a run's event alone

const props = defineProps<{
  data: {
    graph: PipelineGraphData | null; errors?: Finding[] | null; warnings?: Finding[] | null; calledBy?: string[] | null; startedBy?: number; startedByName?: string; startsOn?: StartsOn; fleet?: PipelineFleet | null;
    marks?: {nodes: Record<string, 'changed' | 'new'>; removed: string[]} | null; // a draft saver's: how the file differs from production
  };
  texts: Record<string, string>;
  nodeLink: string;
  statuses?: Record<string, NodeRun> | null; // a run's trace: each node's status, linking to its job's log
  ran?: ReadonlySet<string>; // with statuses on the graph being edited: the nodes the run had, the only ones with a status
  since?: Record<string, string> | null; // and the nodes edited ('changed') or added ('new') since the run
  hrefFor?: (id: string) => string; // where a node's card goes, over nodeLink
  jobLink?: string;
  menu?: MenuItem[]; // each node's ⋯ menu, for a page that edits the file
  menuLabel?: string;
  minHeight?: number; // room for a list the page opens over the canvas
  wiring?: boolean; // ports to drag a wire from, and wires to select and remove
  building?: boolean; // the editing canvas: no Started by arrows, cards with no needs marked instead
  placing?: boolean; // cards can be dragged to a new spot
  snapOn?: boolean; // dragged cards snap to the dot grid
  moved?: ReadonlyMap<string, Point>; // spots whose edits are still saving
  dropType?: string; // a drag carrying this data type drops a new card, its data given back with the card's spot
  fitted?: boolean; // sized to its cards, never zoomed up, instead of filling the screen
}>();
const emit = defineEmits<{
  pick: [key: string, node: string]; wire: [from: string, to: string]; unwire: [from: string, to: string]; move: [spots: Record<string, Point>]; place: [data: string, spot: Point];
}>();

const openMenu = ref(''); // the node whose ⋯ menu is open
const nodeMenu = ref<HTMLElement | null>(null);
const closeMenu = () => openMenu.value = '';
async function toggleMenu(id: string) {
  openMenu.value = openMenu.value === id ? '' : id;
  await nextTick();
  focusFirstItem(nodeMenu.value);
}
function leaveMenu(refocus: boolean) {
  const id = openMenu.value;
  openMenu.value = '';
  if (refocus) canvas.value!.querySelector<HTMLElement>(`[data-more="${CSS.escape(id)}"]`)?.focus();
}
function pick(key: string, node: string) {
  openMenu.value = '';
  emit('pick', key, node);
}

const nodeRun = (id: string): NodeRun => props.statuses?.[id] ?? props.statuses?.[''] ?? {st: 'pend', job: 0}; // '' stands for every node of a file Actions hasn't expanded yet
const hasRun = (id: string) => Boolean(props.statuses) && (!props.ran || props.ran.has(id));
const nodeSmall = (n: PipelineNode) => (props.statuses && !props.building && traceSubtitle(nodeRun(n.id), props.texts)) || pipelineNodeSummary(n); // a trace says how long each node ran
const nodeHref = (id: string) => {
  if (props.hrefFor) return props.hrefFor(id);
  if (props.statuses && props.jobLink) { // a run page: the node's job log
    const {job} = nodeRun(id);
    return job ? `${props.jobLink}${job}` : '';
  }
  return props.nodeLink ? props.nodeLink.replace('{node}', encodeURIComponent(id)) : '';
};

const kinds = ['job', 'workflow', 'agent', 'prompt', 'approval', 'tool'];
const icons = pipelineIcons;
const iconFor = (kind: string) => icons[kind] ?? icons.workflow;

const canvas = ref<HTMLElement | null>(null);
const canvasWidth = ref(600);
const room = ref(0); // the height below the canvas's top that the canvas fills: its pane's where that scrolls by itself, else the screen's
let pane: HTMLElement | null = null; // pipelines-builder.css makes it scroll by itself where the page fills the window
const paned = ref(false);
function measureRoom() {
  if (props.fitted) return;
  const own = pane && getComputedStyle(pane).overflowY === 'auto' ? pane : null;
  paned.value = Boolean(own);
  const [bottom, scrolled] = own ? [own.getBoundingClientRect().bottom, own.scrollTop] : [window.innerHeight - 16, window.scrollY];
  const top = canvas.value!.getBoundingClientRect().top + scrolled; // where the canvas starts with nothing scrolled, so scrolling resizes nothing
  const px = Math.floor(bottom - top);
  if (px < room.value || px - room.value >= 2) room.value = px; // a sub-pixel more leaves the canvas be, and it never outgrows its room
}
let observer: ResizeObserver | null = null;
let headObserver: ResizeObserver | null = null;
let paneObserver: ResizeObserver | null = null;
let workspace: HTMLElement | null = null;
onMounted(() => {
  observer = new ResizeObserver(([entry]) => canvasWidth.value = entry.contentRect.width - 10);
  observer.observe(canvas.value!);
  document.addEventListener('click', closeMenu);
  document.addEventListener('click', clearSelection);
  if (props.fitted) return;
  pane = canvas.value!.closest<HTMLElement>('.pb-canvas');
  measureRoom();
  if (pane) { // its box follows the window, the title and the save bar; the graph's parent what's drawn above the canvas
    paneObserver = new ResizeObserver(() => requestAnimationFrame(measureRoom)); // a frame later: the canvas it resizes is inside both
    paneObserver.observe(pane);
    paneObserver.observe(canvas.value!.parentElement!.parentElement!);
  }
  window.addEventListener('resize', measureRoom);
  workspace = canvas.value!.closest<HTMLElement>('.pb-ws'); // its sides moving rewrap the header above the canvas
  workspace?.addEventListener('pb-resized', measureRoom);
  const head = canvas.value!.closest('.pb-main')?.querySelector('.pb-head'); // the Files title, chips and buttons: never sized by the canvas, so measuring can't feed itself
  let headHeight = -1;
  headObserver = new ResizeObserver(([entry]) => {
    if (entry.contentRect.height === headHeight) return; // only its height moves the canvas
    headHeight = entry.contentRect.height;
    measureRoom();
  });
  if (head) headObserver.observe(head);
});
onBeforeUnmount(() => {
  observer?.disconnect();
  workspace?.removeEventListener('pb-resized', measureRoom);
  headObserver?.disconnect();
  paneObserver?.disconnect();
  window.removeEventListener('resize', measureRoom);
  document.removeEventListener('click', closeMenu);
  document.removeEventListener('click', clearSelection);
});

const nodes = computed(() => props.data.graph?.nodes ?? []);
const calledBy = computed(() => props.data.calledBy ?? []);
const marks = computed(() => props.data.marks?.nodes ?? {});
const removed = computed(() => props.data.marks?.removed ?? []);
const startedBy = computed(() => props.data.startedBy ?? 0);
const hasStart = computed(() => Boolean(props.data.startsOn) || calledBy.value.length > 0 || startedBy.value > 0 || Boolean(props.data.startedByName)); // as the mockups: a workflow's Starts on, Called by when other files call it, else Started by its triggers
const minArea = computed(() => (props.fitted ? 0 : Math.max(paned.value ? 300 : props.minHeight ?? 300, room.value))); // a pane is as tall as it is, and the page's list opens over it
const topScale = computed(() => (props.fitted ? 1 : maxScale));
const natural = computed(() => layoutPipeline(nodes.value, hasStart.value, columnWidth, props.moved)); // the least room the cards need
const zoom = computed(() => pipelineZoom(natural.value, canvasWidth.value, minArea.value - 34, topScale.value, paned.value ? fitScale : 1));
const base = computed(() => layoutPipeline(nodes.value, hasStart.value, Math.max(canvasWidth.value / zoom.value, columnWidth), props.moved));
// a card being moved is drawn over the layout its move started from, so nothing else shifts while it moves
type Moving = {id: string; from: PipelineLayout; at: Point; dragged: boolean; floor: number}; // floor: the lowest a card may go
const moving = ref<Moving | null>(null);
const layout = computed<PipelineLayout>(() => {
  const m = moving.value;
  if (!m) return base.value;
  return {...m.from, pos: new Map(m.from.pos).set(m.id, m.at)};
});
const fit = computed(() => canvasWidth.value / layout.value.width);
const scale = computed(() => Math.max(minScale, Math.min(topScale.value, fit.value)));
const dots = computed(() => { // the background's dots sit on the grid saved spots snap to
  const step = gridStep * scale.value, o = layout.value.origin;
  return {backgroundSize: `${step}px ${step}px`, backgroundPosition: `${(o.x * scale.value) % step}px ${(o.y * scale.value) % step}px`};
});
const unavailable = computed(() => new Set((props.data.errors ?? []).filter((f) => f.code === 'unavailable').map((f) => f.field.split('.')[1])));
const errors = computed(() => (props.data.errors ?? []).filter((f) => f.code !== 'unavailable'));
const findings = computed(() => [...errors.value, ...(props.data.warnings ?? [])]);
const byID = computed(() => new Map((props.data.graph?.nodes ?? []).map((n) => [n.id, n])));
const cardTemplate = (n: PipelineNode) => n.kind === 'job' ? fleetTemplateFor(props.data.fleet, runsOnLabels(n.runs_on)) : null;
const templateTitle = (t: PipelineFleetTemplate, label: string) => format(props.texts.fleet_template ?? '', label, t.name) + (t.restricted ? props.texts.fleet_restricted ?? '' : '');
const hintFor = (f: Finding) => findingHint(props.data.fleet, f, runsOnLabels(byID.value.get(f.field.split('.')[1])?.runs_on), props.texts);
const calledByText = computed(() => (calledBy.value.length === 1 ? props.texts.calledByOne : props.texts.calledByMany.replace('%d', String(calledBy.value.length))));
const startedByText = computed(() => (startedBy.value === 1 ? props.texts.startedByOne : props.texts.startedByMany.replace('%d', String(startedBy.value))));

type Edge = {d: string; dashed: boolean; label: string; lx: number; ly: number; from: string; to: string};
const edges = computed<Edge[]>(() => {
  const {pos} = layout.value;
  const edge = (from: string, to: string, label: string, dashed: boolean): Edge | null => {
    const a = pos.get(from), b = pos.get(to);
    if (!a || !b) return null;
    const x1 = a.x + nodeWidth / 2, y1 = a.y + nodeHeight, x2 = b.x + nodeWidth / 2, y2 = b.y;
    const k = y2 > y1 ? (y2 - y1) / 2 : Math.max(40, (y1 - y2) / 2); // a wire to a card above curves around it
    return {d: `M${x1} ${y1}C${x1} ${y1 + k} ${x2} ${y2 - k} ${x2} ${y2}`, dashed, label, lx: (x1 + x2) / 2, ly: (y1 + y2) / 2, from, to};
  };
  const wires = props.data.graph?.wires ?? [];
  const out = wires.map((w) => edge(w.from, w.to, w.label ?? '', Boolean(w.dashed)));
  if (hasStart.value && !props.building) {
    for (const n of nodes.value) if (!n.needs?.length) out.push(edge('', n.id, '', false));
  }
  return out.filter((e): e is Edge => e !== null);
});

// wires: drag from a card's port onto another card to make it run after this one; select a wire to remove it
const stage = ref<HTMLElement | null>(null);
const selected = ref(''); // "<from>><to>"
const drag = ref<{from: string; x: number; y: number; over: string; targets: Set<string>} | null>(null);
const wireKey = (e: Edge) => `${e.from}>${e.to}`;
function stagePoint(e: MouseEvent) {
  const r = stage.value!.getBoundingClientRect(); // the scaled stage's box, so scrolling and offsets are in it
  return {x: (e.clientX - r.left) / scale.value, y: (e.clientY - r.top) / scale.value};
}
function nodeAt(x: number, y: number): string {
  for (const n of nodes.value) {
    const p = layout.value.pos.get(n.id)!;
    if (x >= p.x && x <= p.x + nodeWidth && y >= p.y && y <= p.y + nodeHeight) return n.id;
  }
  return '';
}
function startDrag(e: PointerEvent, from: string) {
  const port = e.currentTarget as HTMLElement;
  port.setPointerCapture(e.pointerId);
  selected.value = '';
  drag.value = {from, ...stagePoint(e), over: '', targets: wireTargets(nodes.value, from)};
  const move = (ev: PointerEvent) => {
    const p = stagePoint(ev);
    drag.value = {...drag.value!, ...p, over: nodeAt(p.x, p.y)};
  };
  const end = (ev: Event) => {
    const d = drag.value;
    drag.value = null;
    port.removeEventListener('pointermove', move);
    port.removeEventListener('pointerup', end);
    port.removeEventListener('pointercancel', end);
    document.removeEventListener('keydown', esc);
    if (ev.type === 'pointerup' && d && d.targets.has(d.over)) emit('wire', d.from, d.over);
  };
  const esc = (ev: KeyboardEvent) => {
    if (ev.key === 'Escape') end(ev);
  };
  port.addEventListener('pointermove', move);
  port.addEventListener('pointerup', end);
  port.addEventListener('pointercancel', end);
  document.addEventListener('keydown', esc);
}
const dragPath = computed(() => {
  const d = drag.value;
  if (!d) return '';
  const a = layout.value.pos.get(d.from)!, x1 = a.x + nodeWidth / 2, y1 = a.y + nodeHeight, my = (y1 + d.y) / 2;
  return `M${x1} ${y1}C${x1} ${my} ${d.x} ${my} ${d.x} ${d.y}`;
});
let pendingFocus: {key: string; at: number} | null = null; // a removed wire's place, for focus once that removal answers
function unwire(e: Edge) {
  const hits = Array.from(canvas.value!.querySelectorAll<SVGElement>('.pb-wire-hit'));
  const at = hits.findIndex((h) => h.dataset.wire === wireKey(e));
  pendingFocus = null;
  if (canvas.value!.contains(document.activeElement)) {
    pendingFocus = {key: wireKey(e), at};
    hits[at]?.focus(); // the × goes away with the selection; its wire stays until the graph answers
  }
  selected.value = '';
  emit('unwire', e.from, e.to);
}
watch(() => props.data, async (data) => { // runs before the new graph renders, while the old wire still has focus
  const p = pendingFocus;
  const keys = (data.graph?.wires ?? []).map((w) => `${w.from}>${w.to}`);
  if (!p || keys.includes(p.key)) return; // an edit queued before the removal answered first
  pendingFocus = null;
  if (!wireFocusMoves(p.key, (document.activeElement as HTMLElement | null)?.dataset?.wire, keys)) return;
  await nextTick();
  const hits = canvas.value!.querySelectorAll<SVGElement>('.pb-wire-hit');
  (hits[Math.min(p.at, hits.length - 1)] ?? canvas.value!.querySelector<HTMLElement>('a.pb-node, .pb-fab'))?.focus();
});
function onWireKey(ev: KeyboardEvent, e: Edge) {
  if (ev.key === 'Enter' || ev.key === ' ') {
    ev.preventDefault();
    selected.value = wireKey(e);
  } else if (ev.key === 'Delete' || ev.key === 'Backspace') {
    ev.preventDefault();
    unwire(e);
  } else if (ev.key === 'Escape') {
    selected.value = '';
  }
}
const clearSelection = () => selected.value = '';

// moving cards: drag a card's body, or Shift+arrow keys on a focused card; Alt drops the snap for that move
const announce = ref('');
function spotOf(m: Moving, free: boolean): Point {
  const o = m.from.origin, rel = {x: m.at.x - o.x, y: m.at.y - o.y};
  if (free || !props.snapOn) return clampSpot(rel);
  const right = m.from.width - nodeWidth - edge - o.x, low = m.floor - o.y; // a grid point inside the bounds the move keeps to
  return clampSpot({x: snapWithin(rel.x, edge - o.x, right), y: snapWithin(rel.y, 0, low)});
}
const areaHeight = computed(() => Math.max(minArea.value, layout.value.height * scale.value + 34));
const floorNow = () => Math.max(layout.value.height, areaHeight.value / scale.value - 34) - nodeHeight - 20;
function within(m: Moving, p: Point): Point { // inside the canvas the move started on, below the start card
  return {x: Math.max(edge, Math.min(m.from.width - nodeWidth - edge, p.x)), y: Math.max(m.from.origin.y, Math.min(m.floor, p.y))};
}
function drop(m: Moving, free: boolean) {
  const spot = spotOf(m, free);
  emit('move', {[m.id]: spot}); // the page shows the spot until its edit saves
  announce.value = format(props.texts.moved ?? '', m.id);
  moving.value = null;
}
function swallowClick() { // the click that ends a drag doesn't open the card
  const stop = (ev: Event) => {
    ev.preventDefault();
    ev.stopPropagation();
  };
  window.addEventListener('click', stop, {capture: true, once: true});
  setTimeout(() => window.removeEventListener('click', stop, {capture: true}), 0);
}
function startMove(e: PointerEvent, id: string) {
  if (!props.placing || e.button !== 0 || drag.value) return;
  const card = e.currentTarget as HTMLElement;
  const from = layout.value, start = stagePoint(e), p0 = from.pos.get(id)!;
  let m: Moving = {id, from, at: p0, dragged: false, floor: floorNow()};
  card.setPointerCapture(e.pointerId); // a fast pointer may leave the card before the move counts as a drag
  const move = (ev: PointerEvent) => {
    const p = stagePoint(ev), dx = p.x - start.x, dy = p.y - start.y;
    if (!m.dragged && Math.hypot(dx, dy) * scale.value < 4) return;
    m = {...m, dragged: true, at: within(m, {x: p0.x + dx, y: p0.y + dy})};
    const free = ev.altKey || !props.snapOn;
    moving.value = free ? m : {...m, at: {x: from.origin.x + spotOf(m, false).x, y: from.origin.y + spotOf(m, false).y}};
  };
  const end = (ev: Event) => {
    card.removeEventListener('pointermove', move);
    card.removeEventListener('pointerup', end);
    card.removeEventListener('pointercancel', end);
    document.removeEventListener('keydown', esc);
    if (!m.dragged) return;
    if (ev.type === 'pointerup') {
      swallowClick();
      drop(m, (ev as PointerEvent).altKey);
      return;
    }
    moving.value = null; // Escape or a cancelled pointer puts the card back
    if (ev.type === 'keydown') card.addEventListener('pointerup', swallowClick, {once: true});
  };
  const esc = (ev: KeyboardEvent) => {
    if (ev.key === 'Escape') end(ev);
  };
  card.addEventListener('pointermove', move);
  card.addEventListener('pointerup', end);
  card.addEventListener('pointercancel', end);
  document.addEventListener('keydown', esc);
}
// a new card dragged in from outside: centred on the pointer, snapped and kept inside as a moved card, outlined until dropped
const ghost = ref<Point | null>(null);
function dropAt(e: DragEvent): Point | null {
  if (!props.dropType || !e.dataTransfer?.types.includes(props.dropType)) return null;
  e.preventDefault();
  return dropSpot(stagePoint(e), layout.value, floorNow(), Boolean(props.snapOn) && !e.altKey);
}
function onDragOver(e: DragEvent) {
  const spot = dropAt(e);
  if (!spot) return;
  e.dataTransfer!.dropEffect = 'copy';
  const o = layout.value.origin;
  ghost.value = {x: o.x + spot.x, y: o.y + spot.y};
}
function onDragLeave(e: DragEvent) {
  if (!canvas.value!.contains(e.relatedTarget as Node | null)) ghost.value = null;
}
function onDrop(e: DragEvent) {
  ghost.value = null;
  const spot = dropAt(e);
  if (spot) emit('place', e.dataTransfer!.getData(props.dropType!), spot);
}

let keyTimer: ReturnType<typeof setTimeout> | undefined;
function onCardKey(ev: KeyboardEvent, id: string) {
  const dirs: Record<string, [number, number]> = {ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1]};
  const dir = dirs[ev.key];
  if (!props.placing || !dir || !ev.shiftKey || ev.ctrlKey || ev.metaKey) return;
  ev.preventDefault();
  if (moving.value && moving.value.id !== id) { // another card's key move saves first
    clearTimeout(keyTimer);
    drop(moving.value, true);
  }
  const step = ev.altKey ? 1 : gridStep;
  const m = moving.value?.id === id ? moving.value : {id, from: layout.value, at: layout.value.pos.get(id)!, dragged: false, floor: floorNow()};
  moving.value = {...m, at: within(m, {x: m.at.x + dir[0] * step, y: m.at.y + dir[1] * step})};
  clearTimeout(keyTimer);
  keyTimer = setTimeout(() => moving.value && drop(moving.value, true), 600); // keys move from where the card is, snap or not
}
onBeforeUnmount(() => clearTimeout(keyTimer));
</script>

<template>
  <div class="pb-graph">
    <div v-if="removed.length" class="pb-removed" :title="removed.join(', ')" data-testid="nodes-removed">
      {{ removed.length === 1 ? texts.removed_one : (texts.removed_many ?? '').replace('%d', String(removed.length)) }}: <span class="tw-font-mono">{{ removed.join(', ') }}</span>
    </div>
    <details v-if="findings.length" class="pb-findings" :open="errors.length > 0" @toggle="measureRoom">
      <summary>{{ findings.length === 1 && texts.findingsOne ? texts.findingsOne : texts.findings.replace('%d', String(findings.length)) }}</summary>
      <ul>
        <li v-for="(f, i) in findings" :key="i">
          <span class="tw-font-mono">{{ f.field }}</span> {{ f.message }}
          <template v-if="hintFor(f)">· <a v-if="hintFor(f)!.href" :href="hintFor(f)!.href">{{ hintFor(f)!.text }}</a><span v-else>{{ hintFor(f)!.text }}</span></template>
        </li>
      </ul>
    </details>
    <div
      ref="canvas" :class="['pb-canvas-area', {'pb-scroll': fit < minScale}]" :style="{height: `${areaHeight}px`, ...dots}"
      @dragover="onDragOver" @dragleave="onDragLeave" @drop="onDrop"
    >
      <div ref="stage" class="pb-stage" :style="{transform: `scale(${scale})`, width: `${layout.width}px`, height: `${layout.height}px`}">
        <svg :width="layout.width" :height="layout.height">
          <defs>
            <marker id="pb-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="7" markerHeight="7" orient="auto"><path d="M0 0L8 4 0 8z" class="pb-arrow"/></marker>
          </defs>
          <path v-for="(e, i) in edges" :key="i" :d="e.d" :class="['pb-wire', {dashed: e.dashed, sel: selected === wireKey(e)}]" marker-end="url(#pb-arrow)"/>
          <template v-if="wiring">
            <path
              v-for="e in edges.filter((x) => x.from)" :key="`h${wireKey(e)}`" :d="e.d" class="pb-wire-hit" tabindex="0" role="button" :data-wire="wireKey(e)"
              :aria-label="format(texts.wire ?? '', e.from, e.to)" :aria-pressed="selected === wireKey(e)"
              @click.stop="selected = wireKey(e)" @keydown="onWireKey($event, e)"
            />
            <path v-if="drag" :d="dragPath" class="pb-wire pb-wire-drag"/>
          </template>
        </svg>
        <component
          :is="data.startsOn.link ? 'a' : 'div'" v-if="data.startsOn" class="pb-node pb-start k-start" :href="data.startsOn.link || undefined"
          :style="{left: `${layout.pos.get('')!.x}px`, top: `${layout.pos.get('')!.y}px`}"
        >
          <span class="pb-ic"><svg viewBox="0 0 16 16"><component :is="p.tag" v-for="(p, i) in icons.start" :key="i" v-bind="p.attrs"/></svg></span>
          <span class="pb-t"><b>{{ texts.startsOn }}</b><small :title="data.startsOn.summary">{{ data.startsOn.summary }}</small></span>
          <span v-if="data.startsOn.action" class="pb-start-ed">{{ data.startsOn.action }}</span>
        </component>
        <div v-else-if="hasStart" class="pb-node pb-start k-start" :style="{left: `${layout.pos.get('')!.x}px`, top: `${layout.pos.get('')!.y}px`}">
          <span class="pb-ic"><svg viewBox="0 0 16 16"><component :is="p.tag" v-for="(p, i) in icons.start" :key="i" v-bind="p.attrs"/></svg></span>
          <span v-if="calledBy.length" class="pb-t"><b>{{ texts.calledBy }}</b><small :title="calledBy.join(', ')">{{ calledByText }}</small></span>
          <span v-else class="pb-t"><b>{{ texts.startedBy }}</b><small :title="data.startedByName">{{ data.startedByName || startedByText }}</small></span>
        </div>
        <template v-for="n in nodes" :key="n.id">
          <component
            :is="nodeHref(n.id) ? 'a' : 'div'" :href="nodeHref(n.id) || undefined"
            :class="['pb-node', `k-${n.base || n.kind}`, marks[n.id] && !hasRun(n.id) ? `pb-mark-${marks[n.id]}` : '', hasRun(n.id) ? `s-${nodeRun(n.id).st}` : '', drag && n.id !== drag.from ? (drag.targets.has(n.id) ? 'pb-drop' : 'pb-no-drop') : '', {'pb-over': drag?.over === n.id && drag.targets.has(n.id), 'pb-movable': placing, 'pb-moving': moving?.id === n.id}]"
            :style="{left: `${layout.pos.get(n.id)!.x}px`, top: `${layout.pos.get(n.id)!.y}px`}"
            :draggable="placing ? 'false' : undefined" :aria-keyshortcuts="placing ? 'Shift+ArrowUp Shift+ArrowDown Shift+ArrowLeft Shift+ArrowRight' : undefined"
            @pointerdown="startMove($event, n.id)" @keydown="onCardKey($event, n.id)"
          >
            <span class="pb-ic"><svg viewBox="0 0 16 16"><component :is="p.tag" v-for="(p, i) in iconFor(n.base || n.kind)" :key="i" v-bind="p.attrs"/></svg></span>
            <span class="pb-t"><b class="tw-font-mono">{{ n.id }}</b><small>{{ nodeSmall(n) }}</small></span>
            <span v-if="pipelineNodeEngine(n)" :class="['pb-eng', pipelineNodeEngine(n)]">{{ engineName(pipelineNodeEngine(n)) }}</span>
            <span v-else-if="cardTemplate(n)" class="pb-tpl" :title="templateTitle(cardTemplate(n)!, runsOnLabels(n.runs_on)[0])">{{ cardTemplate(n)!.name }}</span>
            <span v-if="unavailable.has(n.id) || building && !n.needs?.length || since?.[n.id] === 'changed'" class="pb-tags">
              <span v-if="building && !n.needs?.length" class="pb-first" :title="texts.first_title">{{ texts.first }}</span>
              <span v-if="unavailable.has(n.id)" class="pb-coming">{{ texts.coming }}</span>
              <span v-if="since?.[n.id] === 'changed'" class="pb-since" :title="texts.since_run_title">{{ texts.since_run }}</span>
            </span>
            <span v-if="hasRun(n.id)" :class="['pb-st', `st-${nodeRun(n.id).st}`]" :title="texts[`st-${nodeRun(n.id).st}`]" role="img" :aria-label="texts[`st-${nodeRun(n.id).st}`]">{{ traceGlyphs[nodeRun(n.id).st] }}</span>
            <span v-else-if="marks[n.id]" :class="['pb-mark', `pb-mark-${marks[n.id]}`]">{{ texts[`mark_${marks[n.id]}`] }}</span>
          </component>
          <button
            v-if="menu" type="button" :class="['pb-node-more', {on: openMenu === n.id}]"
            :style="{left: `${layout.pos.get(n.id)!.x + nodeWidth - 22}px`, top: `${layout.pos.get(n.id)!.y + 3}px`}"
            :aria-label="(menuLabel ?? '').replace('%s', n.id)" aria-haspopup="menu" :aria-expanded="openMenu === n.id"
            :data-more="n.id" @click.stop="toggleMenu(n.id)"
          >
            ⋯
          </button>
          <span
            v-if="wiring" class="pb-port" :title="format(texts.port ?? '', n.id)" aria-hidden="true"
            :style="{left: `${layout.pos.get(n.id)!.x + nodeWidth / 2 - 4.5}px`, top: `${layout.pos.get(n.id)!.y + nodeHeight - 4.5}px`}"
            @pointerdown.stop.prevent="startDrag($event, n.id)" @click.stop.prevent
          />
        </template>
        <div v-if="ghost" class="pb-node pb-drop-ghost" :style="{left: `${ghost.x}px`, top: `${ghost.y}px`}"/>
        <template v-for="(e, i) in edges" :key="`l${i}`">
          <button
            v-if="selected === wireKey(e)" type="button" class="pb-wire-x" :style="{left: `${e.lx}px`, top: `${e.ly}px`}"
            :aria-label="format(texts.remove_wire ?? '', e.from, e.to)" @click.stop="unwire(e)"
          >
            ×
          </button>
          <span v-else-if="e.label" class="pb-elabel" :style="{left: `${e.lx}px`, top: `${e.ly}px`}">{{ e.label }}</span>
        </template>
      </div>
      <div
        v-if="menu && openMenu && layout.pos.get(openMenu)" ref="nodeMenu" class="pb-dd pb-node-dd" role="menu" @keydown="menuKeydown($event, leaveMenu)"
        :style="{left: `${(layout.pos.get(openMenu)!.x + nodeWidth - 22) * scale}px`, top: `${(layout.pos.get(openMenu)!.y + 22) * scale}px`}" @click.stop
      >
        <button v-for="item in menu" :key="item.key" type="button" role="menuitem" :class="{'pb-del': item.danger}" @click="pick(item.key, openMenu)">{{ item.label }}</button>
      </div>
      <slot name="overlay"/>
      <span v-if="placing" class="tw-sr-only" aria-live="polite">{{ announce }}</span>
      <div v-if="!fitted" class="pb-canvas-foot">
        <slot name="foot"/>
        <div class="pb-legend">
          <span v-for="k in kinds" :key="k"><i :class="`pb-legend-${k}`"/>{{ texts[k] }}</span>
        </div>
      </div>
    </div>
  </div>
</template>
