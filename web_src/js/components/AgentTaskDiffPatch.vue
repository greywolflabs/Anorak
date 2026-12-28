<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, shallowRef, useTemplateRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {gapLines, splitRows, type DiffGap, type DiffRow} from '../features/agents/diff-view.ts';
import {noteRows, noteWhere, pickLines, type NoteSpot, type Picked} from '../features/agents/line-notes.ts';

// One changed file's rows in the task's Changes card, one column or side by side; the HTML is the server's, escaped
// and coloured as Gitea's own diff page renders it. With notes on, a line or a run of them can be picked for a note
//, and each note shows under its last line.
export type PatchNote = {key: string, spot: NoteSpot, box?: 'new' | 'edit'};
const props = defineProps<{
  rows: DiffRow[], split: boolean, wrap: boolean, texts: Record<string, string>,
  noting?: boolean, notes?: PatchNote[],
}>();
const emit = defineEmits<{
  'expand': [index: number, direction: 'up' | 'down' | 'single'],
  'pick': [picked: Picked, more: boolean], // more: the open box takes these lines instead
}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const hidden = (g: DiffGap) => {
  const n = gapLines(g);
  return n === 1 ? props.texts.git_hidden_line : format(props.texts.git_hidden_lines, n);
};
type Half = 'left' | 'right' | undefined;
type Cell = {row: DiffRow, index: number, half: Half, num?: number};
type Line = {hunk: DiffRow, index: number} | {cell: Cell} | {sides: [Cell | null, Cell | null]};
const lines = computed((): Line[] => {
  if (!props.split) return props.rows.map((row, index) => (row.kind === 'hunk' ? {hunk: row, index} : {cell: {row, index, half: undefined}}));
  const at = new Map(props.rows.map((row, i) => [row, i]));
  return splitRows(props.rows).map((p) => (p.hunk ? {hunk: p.hunk, index: at.get(p.hunk)!} : {
    sides: [
      p.left ? {row: p.left, index: at.get(p.left)!, half: 'left', num: p.left.old} : null,
      p.right ? {row: p.right, index: at.get(p.right)!, half: 'right', num: p.right.new} : null,
    ],
  }));
});
const sign = (kind: string) => (kind === 'add' ? '+' : kind === 'del' ? '−' : '');

// the + sits on the line pointed at, one tab stop whose arrow keys walk the lines; dragging it or a line number takes a run
const root = useTemplateRef<HTMLElement>('root');
type At = {index: number, half: Half};
const at = shallowRef<At | null>(null);
const pointing = shallowRef(false);
const drag = shallowRef<{from: number, to: number, half: Half} | null>(null);
let origin: At | null = null; // where the open box's lines were picked from
watch(() => props.rows, () => {
  at.value = drag.value = origin = null;
  pointing.value = false;
});
const plusAt = computed((): At => at.value ?? {index: props.rows.findIndex((r) => r.kind !== 'hunk' && (!props.split || r.kind !== 'del')), half: props.split ? 'right' : undefined});
const hasPlus = (c: Cell) => props.noting && c.index === plusAt.value.index && c.half === plusAt.value.half;
const plusLabel = computed(() => {
  const picked = pickLines(props.rows, drag.value?.from ?? plusAt.value.index, drag.value?.to ?? plusAt.value.index, plusAt.value.half);
  return picked ? format(props.texts.line_note_write, noteWhere({...picked, path: '', sha: ''}, props.texts)) : '';
});

const picking = computed(() => new Set(drag.value ? pickLines(props.rows, drag.value.from, drag.value.to, drag.value.half)?.rows : []));
const onLines = computed(() => (props.notes ?? []).map((n) => ({...n, rows: noteRows(props.rows, n.spot)})));
const marked = (c: Cell, box: boolean) => onLines.value.some((n) => Boolean(n.box) === box && n.rows.has(c.index) && (!c.half || c.half === (n.spot.side === 'old' ? 'left' : 'right')));
const marks = (c: Cell) => [`agent-patch-${c.row.kind}`, {
  'agent-patch-picked': (picking.value.has(c.index) && c.half === drag.value?.half) || marked(c, true), 'agent-patch-noted': marked(c, false),
}];
const under = (c: Cell | null, half?: Half) => (c ? onLines.value.filter((n) => c.row[n.spot.side] === n.spot.end && (!half || half === (n.spot.side === 'old' ? 'left' : 'right'))) : []);

function cellAt(e: Event): At | null {
  const el = (e.target as Element).closest<HTMLElement>('[data-row]');
  return el ? {index: Number(el.dataset.row), half: el.dataset.half as Half} : null;
}
function onOver(e: MouseEvent) {
  if (!props.noting) return;
  const over = cellAt(e);
  pointing.value = Boolean(over);
  if (!over) return;
  if (!drag.value) at.value = over;
  else if (over.half === drag.value.half) drag.value = {...drag.value, to: over.index};
}
function onDown(e: MouseEvent) {
  const from = cellAt(e);
  const number = (e.target as Element).closest('.agent-patch-num');
  if (!props.noting || e.button !== 0 || !from || (!number && !(e.target as Element).closest('.agent-note-add'))) return;
  e.preventDefault(); // no text selection
  drag.value = {from: from.index, to: from.index, half: from.half};
  window.addEventListener('mouseup', (up) => pickDragged(Boolean(number) || up.shiftKey), {once: true, signal: gone.signal});
}
const gone = new AbortController();
onBeforeUnmount(() => gone.abort());
function pickDragged(more: boolean) {
  const run = drag.value;
  drag.value = null;
  if (!run) return; // the rows changed meanwhile
  const longer = more && run.from === run.to && origin?.half === run.half && props.notes?.some((n) => n.box === 'new');
  if (!longer) origin = {index: run.from, half: run.half};
  const picked = pickLines(props.rows, origin!.index, run.to, run.half);
  if (picked) emit('pick', picked, Boolean(longer));
}
function onPlusClick(e: MouseEvent) {
  if (e.detail) return; // the mouse's came by its mouseup
  drag.value ??= {from: plusAt.value.index, to: plusAt.value.index, half: plusAt.value.half};
  pickDragged(false);
}
async function onPlusKey(e: KeyboardEvent) {
  const here = plusAt.value;
  const cells = lines.value.flatMap((l) => ('hunk' in l ? [] : 'cell' in l ? [l.cell] : l.sides.filter((s) => s !== null)));
  let to: Cell | undefined;
  if (e.key === 'ArrowDown') to = cells.find((c) => c.half === here.half && c.index > here.index);
  else if (e.key === 'ArrowUp') to = cells.findLast((c) => c.half === here.half && c.index < here.index);
  else if (props.split && (e.key === 'ArrowLeft' || e.key === 'ArrowRight')) to = cells.find((c) => c.half === (e.key === 'ArrowLeft' ? 'left' : 'right') && c.index >= here.index);
  else return;
  e.preventDefault();
  if (!to) return;
  drag.value = e.shiftKey && to.half === here.half ? {from: drag.value?.from ?? here.index, to: to.index, half: here.half} : null;
  at.value = {index: to.index, half: to.half};
  await nextTick();
  root.value!.querySelector<HTMLElement>('.agent-note-add')?.focus();
}
</script>

<template>
  <div
    ref="root" class="agent-patch tw-font-mono" :class="{wrap, split, noting, pointing, picking: drag}"
    @mouseover="onOver" @mouseleave="pointing = false" @mousedown="onDown"
  >
    <template v-for="(line, i) in lines" :key="i">
      <div v-if="'hunk' in line" class="agent-patch-hunk">
        <template v-if="line.hunk.gap">
          <button v-if="line.hunk.gap.expand === 'up' || line.hunk.gap.expand === 'updown'" type="button" class="agent-patch-more" :aria-label="texts.git_show_above" :title="texts.git_show_above" @click="emit('expand', line.index, 'up')">
            <SvgIcon name="octicon-fold-up" :size="14"/>
          </button>
          <button v-if="line.hunk.gap.expand === 'down' || line.hunk.gap.expand === 'updown'" type="button" class="agent-patch-more" :aria-label="texts.git_show_below" :title="texts.git_show_below" @click="emit('expand', line.index, 'down')">
            <SvgIcon name="octicon-fold-down" :size="14"/>
          </button>
          <button v-if="line.hunk.gap.expand === 'single'" type="button" class="agent-patch-more" :aria-label="texts.git_show_hidden" :title="texts.git_show_hidden" @click="emit('expand', line.index, 'single')">
            <SvgIcon name="octicon-unfold" :size="14"/>
          </button>
          <span class="agent-patch-hidden">{{ hidden(line.hunk.gap) }}</span>
        </template>
        <!-- eslint-disable-next-line vue/no-v-html -- escaped by the server, as every row's html is -->
        <span class="tw-truncate" v-html="line.hunk.html"/>
      </div>
      <template v-else-if="'cell' in line">
        <span class="agent-patch-num first" :class="marks(line.cell)" :data-row="line.cell.index">{{ line.cell.row.old }}</span>
        <span class="agent-patch-num" :class="marks(line.cell)" :data-row="line.cell.index">{{ line.cell.row.new }}</span>
        <span class="agent-patch-sign" :class="marks(line.cell)" :data-row="line.cell.index">{{ sign(line.cell.row.kind) }}<button v-if="hasPlus(line.cell)" type="button" class="agent-note-add" :aria-label="plusLabel" :title="plusLabel" @click="onPlusClick" @keydown="onPlusKey"><SvgIcon name="octicon-plus" :size="14"/></button></span>
        <!-- eslint-disable-next-line vue/no-v-html -- escaped and coloured by the server's diff renderer -->
        <span class="agent-patch-code" :class="marks(line.cell)" :data-row="line.cell.index" v-html="line.cell.row.html"/>
        <div v-for="n in under(line.cell)" :key="n.key" class="agent-note-row"><div class="agent-note-in"><slot :note="n"/></div></div>
      </template>
      <template v-else>
        <template v-for="(side, s) in line.sides" :key="s">
          <template v-if="side">
            <span class="agent-patch-num first" :class="marks(side)" :data-row="side.index" :data-half="side.half">{{ side.num }}</span>
            <span class="agent-patch-sign" :class="marks(side)" :data-row="side.index" :data-half="side.half">{{ sign(side.row.kind) }}<button v-if="hasPlus(side)" type="button" class="agent-note-add" :aria-label="plusLabel" :title="plusLabel" @click="onPlusClick" @keydown="onPlusKey"><SvgIcon name="octicon-plus" :size="14"/></button></span>
            <!-- eslint-disable-next-line vue/no-v-html -- escaped and coloured by the server's diff renderer -->
            <span class="agent-patch-code" :class="[marks(side), {'agent-patch-left': !s}]" :data-row="side.index" :data-half="side.half" v-html="side.row.html"/>
          </template>
          <span v-else class="agent-patch-empty" :class="{'agent-patch-left': !s}"/>
        </template>
        <template v-if="under(line.sides[0], 'left').length || under(line.sides[1], 'right').length">
          <div v-for="(side, s) in line.sides" :key="`under-${s}`" class="agent-note-row half" :class="{'agent-patch-left': !s, 'none': !under(side, s ? 'right' : 'left').length}">
            <div v-for="n in under(side, s ? 'right' : 'left')" :key="n.key" class="agent-note-in"><slot :note="n"/></div>
          </div>
        </template>
      </template>
    </template>
  </div>
</template>

<style scoped>
.agent-patch { /* one grid for the whole file, so every row's columns line up */
  display: grid;
  grid-template-columns: max-content max-content max-content minmax(max-content, 1fr);
  width: max-content;
  min-width: 100%;
  font-size: 12px;
  line-height: 1.55;
}

.agent-patch.wrap,
.agent-patch.split {
  width: 100%;
}

.agent-patch.wrap {
  grid-template-columns: max-content max-content max-content minmax(0, 1fr);
}

.agent-patch.split { /* side by side always wraps, so both halves stay in view */
  grid-template-columns: max-content max-content minmax(0, 1fr) max-content max-content minmax(0, 1fr);
}

.agent-patch > span {
  padding: 0 4px;
  white-space: pre;
}

.agent-patch.wrap > .agent-patch-code,
.agent-patch.split > .agent-patch-code {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.agent-patch-num,
.agent-patch-sign {
  color: var(--color-text-light-2);
  text-align: right;
  user-select: none;
}

.agent-patch-num {
  min-width: 4ch;
}

.agent-patch-left,
.agent-patch.split > .agent-patch-empty.agent-patch-left {
  border-right: 1px solid var(--color-secondary);
}

.agent-patch.split > .agent-patch-empty {
  grid-column: span 3;
  background: var(--color-secondary-alpha-20);
}

.agent-patch-hunk {
  grid-column: 1 / -1;
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  padding: 0 4px;
  background: var(--color-secondary-alpha-30);
  color: var(--color-text-light);
}

.agent-patch-hidden {
  flex: none;
  color: var(--color-primary);
}

.agent-patch-more {
  display: inline-flex;
  padding: 0 2px;
  border: 0;
  border-radius: var(--border-radius);
  background: none;
  color: var(--color-primary);
  cursor: pointer;
}

.agent-patch-more:hover {
  background: var(--color-hover);
}

/* the notes, as their approved mockup draws them */
.agent-patch.noting > .agent-patch-num {
  cursor: pointer;
}

.agent-patch.picking {
  user-select: none;
}

.agent-patch-sign {
  position: relative;
}

.agent-note-add {
  position: absolute;
  z-index: 1;
  inset: 0 auto auto 50%;
  display: grid;
  place-items: center;
  width: 18px;
  height: 18px;
  margin-inline-start: -9px;
  padding: 0;
  border: 0;
  border-radius: 4px;
  color: var(--color-anorak-accent-contrast);
  opacity: 0;
  pointer-events: none;
  cursor: pointer;
}

.agent-patch.pointing .agent-note-add,
.agent-note-add:focus-visible {
  opacity: 1;
  pointer-events: auto;
}

@media (hover: none) { /* a tap on a line number opens the box */
  .agent-patch.pointing .agent-note-add:not(:focus-visible) {
    opacity: 0;
    pointer-events: none;
  }
}

.agent-note-row {
  grid-column: 1 / -1;
  min-width: 0;
  padding: 6px 0;
  border-block: 1px solid var(--color-secondary);
  background: var(--color-box-body);
  font-family: var(--fonts-regular);
  font-size: 13px;
  line-height: 1.5;
}

.agent-note-in { /* the patch may scroll sideways, the note stays in view */
  position: sticky;
  inset-inline-start: 8px;
  width: calc(100cqi - 16px);
  margin-inline: 8px;
}

.agent-note-in + .agent-note-in {
  margin-top: 6px;
}

.agent-note-row.half {
  grid-column: span 3;
}

.agent-note-row.half > .agent-note-in {
  position: static;
  width: auto;
}

.agent-note-row.half.none {
  background: var(--color-secondary-alpha-20);
}

.agent-patch-add {
  background: var(--color-diff-added-row-bg);
}

.agent-patch-del {
  background: var(--color-diff-removed-row-bg);
}

.agent-patch-sign.agent-patch-add {
  color: var(--color-green);
}

.agent-patch-sign.agent-patch-del {
  color: var(--color-red);
}
</style>
