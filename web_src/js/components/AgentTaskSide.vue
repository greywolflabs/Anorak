<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, reactive, shallowRef, useTemplateRef, watch} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import {confirmModal} from '../features/comp/ConfirmModal.ts';
import {startSideDrag} from '../features/agents/side-drag.ts';
import {scrollerOf} from '../features/agents/scroller.ts';
import {
  cardTitles, completeOrder, layoutText, moveShown, ownOrder, placeAt, saveQueue, sideCards, sideRows,
  type LayoutChange, type SideCard, type TaskLayout,
} from '../features/agents/side-layout.ts';

// The cards beside a task's chat in the person's own order:
// each card is a slot named by its id. A mouse drags a card by its title; a finger and the keyboard move it by its
// dots while Customize is open, where the eye puts a card away or brings it back. Look and sizes from
// docs/anorak/design/agents/side-panels.html.
const props = defineProps<{
  layout: TaskLayout | null, url: string, // no url: a signed-out reader, who gets Anorak's order and nothing to move
  has: Partial<Record<SideCard, boolean>>, note: boolean, wide: boolean, active: boolean,
  viewIn: SideCard | null, // the card a view is open in, which shows until the view closes, also when it is hidden
  foldText: (ids: SideCard[], only: boolean) => string, texts: Record<string, string>,
}>();
const emit = defineEmits<{'hide': [id: SideCard]}>();

const title = (id: SideCard) => props.texts[cardTitles[id]];
const when = (id: SideCard) => props.texts[id === 'repos' ? 'side_when_repos' : id === 'project' ? 'project_side_when' : id === 'branch' ? 'side_when_one_repo' : props.wide ? 'side_when_any' : 'side_if_any'];

const canMove = computed(() => Boolean(props.url));
const read = (layout: TaskLayout | null) => ({order: completeOrder(layout?.order ?? []), hidden: (layout?.hidden ?? []) as SideCard[]});
let saved = read(props.layout);
const order = shallowRef(saved.order);
const hidden = shallowRef(saved.hidden);
const away = computed(() => hidden.value.filter((id) => id !== props.viewIn));
const missing = computed(() => away.value.filter((id) => props.has[id]).length); // the cards this task would show
const editing = shallowRef(false);
const unfolded = reactive(new Set<SideCard>());
const said = shallowRef('');
const notice = shallowRef('');
const say = (text: string) => { said.value = said.value === text ? `${text} ` : text }; // the same line twice is read twice

const dragging = shallowRef<SideCard | null>(null);
const dragListed = shallowRef<SideCard[]>([]);
const rowsOf = (cards: SideCard[]) => sideRows(cards, props.has, {all: editing.value, folds: !props.wide && !editing.value, note: props.note && (props.wide || !editing.value), away: away.value});
const listedOf = (cards: SideCard[]) => rowsOf(cards).flatMap((r) => (r.kind === 'card' ? [r.id] : []));
const rows = computed(() => rowsOf(dragging.value ? moveShown(order.value, dragListed.value) : order.value));
const onlyFold = computed(() => rows.value.filter((r) => r.kind === 'fold').length === 1);
const asRows = computed(() => editing.value && !props.wide); // stacked with the chat, Customize lists every card as one row

let held: {layout: TaskLayout | null, failed: boolean} | null = null; // an answer that came during a drag waits for its end
function take(server: TaskLayout | null) {
  if (server) saved = read(server);
  order.value = saved.order;
  hidden.value = saved.hidden;
}
const answered = async (resp: Response) => (resp.ok && !resp.redirected ? (await resp.json()).task as TaskLayout : null);
const queue = saveQueue<LayoutChange, TaskLayout>(async (change) => answered(await POST(props.url, {data: change})), async () => answered(await GET(props.url)), (server, failed) => {
  if (failed) {
    notice.value = props.texts.side_not_saved;
    say(notice.value);
  }
  if (drag) held = {layout: server, failed};
  else take(server);
});
function send(change: LayoutChange) {
  notice.value = '';
  queue.send(change);
}
function move(listed: SideCard[]) {
  const now = listedOf(order.value);
  if (listed.every((id, i) => id === now[i])) return false;
  order.value = moveShown(order.value, listed);
  send({kind: 'move', list: 'cards', names: listed});
  return true;
}

const root = useTemplateRef<HTMLElement>('root');
const list = useTemplateRef<HTMLElement>('list');
const customize = useTemplateRef<HTMLButtonElement>('customize');
const gripOf = (id: SideCard) => [...list.value!.children].find((el) => el.getAttribute('data-card') === id)?.querySelector<HTMLElement>(':scope > .agent-side-grip');

async function onGripKey(id: SideCard, e: KeyboardEvent) {
  if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return;
  e.preventDefault();
  const listed = listedOf(order.value);
  const at = listed.indexOf(id);
  const to = at + (e.key === 'ArrowUp' ? -1 : 1);
  if (to < 0 || to >= listed.length) {
    say(layoutText(props.texts[to < 0 ? 'side_first' : 'side_last'], title(id)));
    return;
  }
  move(placeAt(listed, id, to));
  say(layoutText(props.texts.side_place, title(id), to + 1, listed.length));
  await nextTick();
  gripOf(id)?.focus(); // a moved node loses the focus
}

const eyeLabel = (id: SideCard) => layoutText(props.texts[hidden.value.includes(id) ? 'side_show' : 'side_hide'], title(id));
function toggle(id: SideCard) {
  const hide = !hidden.value.includes(id);
  if (hide) emit('hide', id);
  hidden.value = hide ? [...hidden.value, id] : hidden.value.filter((x) => x !== id);
  send({kind: hide ? 'hide' : 'show', card: id});
  say(layoutText(props.texts[hide ? 'side_is_hidden' : 'side_is_shown'], title(id)));
}

async function reset() {
  if ((ownOrder(order.value) || hidden.value.length) && !await confirmModal({header: props.texts.side_reset_header, content: props.texts.side_reset_body})) return;
  order.value = [...sideCards];
  hidden.value = [];
  send({kind: 'reset', side: 'task'});
  say(props.texts.side_reset_done);
}

function close(focus = false) {
  if (!editing.value) return;
  editing.value = false;
  if (focus) customize.value?.focus();
}
watch(() => props.active, (on) => { if (!on) close() }); // Preview or a file opened
watch(() => props.viewIn, async (_, was) => { // a hidden card goes with its view, and the focus in it to the way back to the card
  if (!was || editing.value || !hidden.value.includes(was) || !gripOf(was)?.parentElement!.contains(document.activeElement)) return;
  await nextTick();
  customize.value!.focus();
});
defineExpose({close});

// Esc closes Customize from anywhere in the column, unless something inside (a menu, full screen) took it
let column: HTMLElement | null = null;
function onColumnKey(e: KeyboardEvent) {
  if (e.key !== 'Escape' || !editing.value || e.defaultPrevented || (e.target as Element).closest('dialog, [role="menu"], [role="listbox"]')) return;
  e.preventDefault();
  close(true);
}
onMounted(() => {
  column = root.value!.closest<HTMLElement>('.agent-task-side') ?? root.value!;
  column.addEventListener('keydown', onColumnKey);
});
onBeforeUnmount(() => {
  column?.removeEventListener('keydown', onColumnKey);
  drag?.stop();
});

// the drag: a press that moves less than a few pixels stays a click
const controls = 'a, button, input, select, textarea, label, [role="tab"], [role="button"], [contenteditable]';
let drag: {id: SideCard, listed: SideCard[], stop: () => void} | null = null;
function onPointerDown(e: PointerEvent) {
  if (!canMove.value || e.button) return;
  if (drag) return; // a second finger, which ends it
  const target = e.target as Element;
  const card = target.closest<HTMLElement>('.agent-side-card');
  if (!card || card.parentElement !== list.value) return;
  if (!target.closest('.agent-side-grip')) {
    if (e.pointerType === 'touch' || !(props.wide || editing.value)) return; // a finger drags by the dots, in Customize
    const handle = asRows.value ? card : target.closest('.agent-side-handle, .agent-side-title');
    const control = target.closest(controls);
    if (!handle || (control && handle.contains(control))) return;
  } else if (!editing.value) {
    return;
  }
  drag = {id: card.getAttribute('data-card') as SideCard, listed: listedOf(order.value), stop: startSideDrag(e, {
    start() {
      dragListed.value = drag!.listed;
      dragging.value = drag!.id;
    },
    place,
    end: endDrag,
    scroller: () => (column && column.scrollHeight > column.clientHeight ? column : scrollerOf(list.value!)), // the column scrolls by itself beside the chat; stacked, with it
  })};
}
function place(y: number) {
  const {id, listed} = drag!;
  let to = 0;
  for (const el of list.value!.querySelectorAll<HTMLElement>(':scope > .agent-side-card')) {
    if (el.getAttribute('data-card') === id) continue;
    const r = el.getBoundingClientRect();
    if (r.height && r.top + r.height / 2 < y) to++;
  }
  const next = placeAt(listed, id, to);
  if (next.some((x, i) => x !== dragListed.value[i])) dragListed.value = next;
}
function endDrag(put: boolean, dragged: boolean) {
  drag = null;
  const answer = held;
  held = null;
  if (answer) take(answer.layout);
  if (!dragged) return;
  const listed = dragListed.value;
  dragging.value = null;
  if (put && !answer?.failed) move(listed); // after a failed save the server's layout stands
}

const onFold = (id: SideCard, e: Event) => { if ((e.target as HTMLDetailsElement).open) unfolded.add(id); else unfolded.delete(id) };
</script>

<template>
  <div ref="root" class="agent-side" :class="{editing, 'can-move': canMove, rows: asRows}">
    <div ref="list" class="agent-side-list" @pointerdown="onPointerDown">
      <template v-for="row in rows" :key="row.key">
        <details v-if="row.kind === 'fold'" class="agent-side-fold" :open="unfolded.has(row.id)" @toggle="onFold(row.id, $event)">
          <summary class="agent-side-fold-line">{{ foldText(row.ids, onlyFold) }}</summary>
        </details>
        <div v-else-if="row.kind === 'note'" v-show="!row.fold || unfolded.has(row.fold)" class="agent-side-note"><slot name="note"/></div>
        <div
          v-else v-show="!row.fold || unfolded.has(row.fold)" class="agent-side-card" :class="{ghost: row.ghost, off: row.off, drag: dragging === row.id}" :data-card="row.id"
        >
          <button
            v-if="editing" type="button" class="agent-side-grip" :aria-label="layoutText(texts.side_move, title(row.id))" :title="layoutText(texts.side_move, title(row.id))"
            @keydown="onGripKey(row.id, $event)"
          />
          <span v-else-if="canMove" class="agent-side-grip" aria-hidden="true"/>
          <div v-if="row.ghost || row.off || asRows" class="agent-side-title">
            {{ title(row.id) }}<span v-if="row.ghost" class="agent-side-when">· {{ when(row.id) }}</span>
          </div>
          <button
            v-if="editing" type="button" class="agent-side-eye" :aria-label="eyeLabel(row.id)" :title="eyeLabel(row.id)" @click="toggle(row.id)"
          >
            <svg width="15" height="15" viewBox="0 0 16 16" aria-hidden="true">
              <path d="M1.5 8s2.5-4.5 6.5-4.5S14.5 8 14.5 8s-2.5 4.5-6.5 4.5S1.5 8 1.5 8Z" fill="none" stroke="currentColor" stroke-width="1.4"/>
              <path v-if="hidden.includes(row.id)" d="M2.5 13.5l11-11" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"/>
              <circle v-else cx="8" cy="8" r="2" fill="currentColor"/>
            </svg>
          </button>
          <slot v-if="!row.off" :name="row.id"/>
        </div>
      </template>
    </div>
    <div v-if="canMove" class="agent-side-cz">
      <button ref="customize" type="button" class="agent-side-cz-btn" :class="{on: editing}" @click="editing = !editing">
        <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true">
          <path d="M2 4.5h6M12 4.5h2M2 11.5h2M8 11.5h6" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"/>
          <circle cx="10" cy="4.5" r="1.8" fill="none" stroke="currentColor" stroke-width="1.4"/><circle cx="6" cy="11.5" r="1.8" fill="none" stroke="currentColor" stroke-width="1.4"/>
        </svg>{{ editing ? texts.side_done : texts.side_customize }}
      </button>
      <button v-if="editing" type="button" class="agent-side-cz-btn" @click="reset">{{ texts.side_reset }}</button>
      <span v-if="missing" class="agent-side-cz-note count">{{ layoutText(texts.side_hidden, missing) }}</span>
      <span v-if="notice" class="agent-side-cz-note">{{ notice }}</span>
    </div>
    <p class="tw-sr-only" aria-live="polite">{{ said }}</p>
  </div>
</template>
