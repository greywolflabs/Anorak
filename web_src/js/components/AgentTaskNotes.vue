<script lang="ts" setup>
import {computed, shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {noteWhere, type LineNote} from '../features/agents/line-notes.ts';

// The bar the notes on a task's changes collect in, at the bottom of the Changes card
//. A note whose box can't open under its lines opens here.
const props = defineProps<{notes: LineNote[], inBox: ReadonlySet<string>, listed: ReadonlySet<string>, texts: Record<string, string>, writing: string | null}>();
const emit = defineEmits<{'send': [], 'edit': [id: string], 'remove': [id: string], 'show': [note: LineNote]}>();

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const opened = shallowRef(false);
const open = computed(() => opened.value || props.writing !== null);
const old = computed(() => props.notes.filter((n) => n.stale).length);
const waiting = computed(() => props.notes.filter((n) => !props.inBox.has(n.id)).length);
const quote = (n: LineNote) => { // without the indent its lines share
  const indent = Math.min(...n.quote.filter((l) => l.trim()).map((l) => l.search(/\S/)));
  return n.quote.map((l) => (n.mixed ? l : l.slice(indent))).join('\n');
};
const place = (n: LineNote) => {
  const name = n.path.slice(n.path.lastIndexOf('/') + 1);
  return n.side === 'old' ? `${name}, ${noteWhere(n, props.texts)}` : `${name}:${n.start}${n.end === n.start ? '' : `-${n.end}`}`;
};
</script>

<template>
  <section class="agent-notes" :aria-label="`${texts.line_note}: ${notes.length}`">
    <template v-if="open">
      <ul class="agent-notes-list">
        <li v-if="writing === ''"><slot/></li>
        <li v-for="n in notes" :key="n.id">
          <slot v-if="writing === n.id"/>
          <template v-else>
            <div class="agent-notes-where">
              <button v-if="!n.stale && listed.has(n.path)" type="button" class="agent-notes-go tw-font-mono tw-truncate" :title="n.path" @click="emit('show', n)">{{ place(n) }}</button>
              <span v-else class="tw-font-mono tw-truncate tw-text-text-light" :title="n.path">{{ place(n) }}</span>
              <span v-if="n.stale" class="agent-notes-old">· {{ texts.line_note_old }}</span>
              <span class="tw-flex-1"/>
              <button type="button" class="btn interact-bg agent-note-ib" :aria-label="texts.line_note_edit" :title="texts.line_note_edit" @click="emit('edit', n.id)"><SvgIcon name="octicon-pencil" :size="13"/></button>
              <button type="button" class="btn interact-bg agent-note-ib" :aria-label="texts.line_note_remove" :title="texts.line_note_remove" @click="emit('remove', n.id)"><SvgIcon name="octicon-x" :size="14"/></button>
            </div>
            <template v-if="n.stale">
              <div class="agent-notes-old">{{ texts.line_note_old_lines }}</div>
              <div class="agent-notes-quote tw-font-mono">{{ quote(n) }}</div>
            </template>
            <div class="agent-notes-text">{{ n.text }}</div>
          </template>
        </li>
      </ul>
      <div v-if="waiting" class="agent-notes-hint">{{ texts.line_notes_hint }}</div>
    </template>
    <div v-if="notes.length" class="agent-notes-bar">
      <SvgIcon name="octicon-note" :size="16" class="agent-notes-icon"/>
      <span class="agent-notes-count">
        <strong>{{ notes.length === 1 ? texts.line_notes_one : format(texts.line_notes, notes.length) }}</strong> {{ texts.line_notes_for }}
        <small v-if="!waiting">{{ texts.line_notes_in_reply }}</small>
        <small v-else-if="inBox.size">{{ format(texts.line_notes_some_in_reply, notes.length - waiting) }}</small>
        <small v-if="old && waiting" class="agent-notes-old">{{ format(texts.line_notes_old, old) }}</small>
      </span>
      <button v-if="waiting" type="button" class="ui small primary button" @click="emit('send')">{{ texts.line_notes_send }}</button>
      <button
        type="button" class="btn interact-bg agent-note-ib" :aria-expanded="open" :aria-label="open ? texts.line_notes_hide : texts.line_notes_show"
        :title="open ? texts.line_notes_hide : texts.line_notes_show" @click="opened = !opened"
      >
        <SvgIcon :name="open ? 'octicon-chevron-down' : 'octicon-chevron-up'" :size="16"/>
      </button>
    </div>
  </section>
</template>

<style scoped>
.agent-notes { /* stays in view while the card is */
  position: sticky;
  bottom: 0;
  z-index: 2;
  flex: none;
  container-type: inline-size;
  margin-top: 8px;
  border-radius: 10px;
  box-shadow: 0 -4px 16px var(--color-shadow);
  font-size: 13px;
}

.agent-notes-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 7px 6px 7px 10px;
}

.agent-notes-bar > .ui.button {
  margin: 0;
}

.agent-notes-count {
  flex: 1;
  min-width: 0;
  line-height: 1.35;
}

.agent-notes-count > small {
  display: block;
  color: var(--color-text-light);
  font-size: 12px;
}

.agent-notes-old,
.agent-notes-count > .agent-notes-old {
  flex: none;
  font-size: 12px;
}

.agent-notes-list {
  max-height: min(320px, 45dvh);
  margin: 0;
  padding: 2px 10px 0;
  overflow-y: auto;
  list-style: none;
}

.agent-notes-list > li {
  padding: 7px 0 8px;
  line-height: 1.45;
}

.agent-notes-list > li + li {
  border-top: 1px solid var(--color-secondary);
}

.agent-notes-where {
  display: flex;
  align-items: center;
  gap: 4px;
  font-size: 12px;
}

.agent-notes-go {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-primary);
  font-size: 12px;
  cursor: pointer;
}

.agent-notes-go:hover {
  text-decoration: underline;
}

.agent-notes-quote {
  max-height: 160px;
  margin: 3px 0 4px;
  padding: 2px 8px;
  overflow-y: auto;
  background: var(--color-secondary-alpha-30);
  color: var(--color-text-light);
  font-size: 12px;
  line-height: 1.55;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.agent-notes-text {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.agent-notes-hint {
  padding: 7px 10px 0;
  color: var(--color-text-light);
  font-size: 12px;
}

.agent-note-ib {
  display: inline-grid;
  flex: none;
  place-items: center;
  width: 22px;
  height: 22px;
  color: var(--color-text-light-2);
}

@media (pointer: coarse) {
  .agent-note-ib {
    width: 32px;
    height: 32px;
  }
}

@container (max-width: 350px) { /* the side panel's narrowest: the button gets its own row */
  .agent-notes-bar {
    flex-wrap: wrap;
    padding-inline-end: 10px;
  }

  .agent-notes-bar > .ui.button {
    order: 1;
    width: 100%;
  }
}
</style>
