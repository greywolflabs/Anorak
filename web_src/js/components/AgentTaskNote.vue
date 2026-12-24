<script lang="ts" setup>
import {onBeforeUnmount, onMounted, useTemplateRef} from 'vue';
import SvgIcon from './SvgIcon.vue';

// A note on lines of the task's Changes: as written, or its box while it's being written
//.
export type BoxFocus = 'now' | 'back' | ''; // back: it had the focus when its rows were read again
const props = defineProps<{where: string, text: string, texts: Record<string, string>, writing?: 'new' | 'edit', focus?: BoxFocus}>();
const emit = defineEmits<{'edit': [], 'remove': [], 'save': [], 'cancel': [], 'text': [text: string], 'focus': [focus: BoxFocus]}>();

const root = useTemplateRef<HTMLElement>('root');
const input = useTemplateRef<HTMLTextAreaElement>('input');
onMounted(() => {
  if (props.focus === 'now' || (props.focus === 'back' && document.activeElement === document.body)) {
    input.value!.focus({preventScroll: true});
    root.value!.scrollIntoView({block: 'nearest'});
  }
  if (props.focus) emit('focus', '');
});
onBeforeUnmount(() => {
  if (input.value && input.value === document.activeElement) emit('focus', 'back');
});

function onKey(e: KeyboardEvent) {
  if (e.isComposing) return;
  if (e.key === 'Escape') {
    e.preventDefault(); // full screen stays
    e.stopPropagation();
    emit('cancel');
  } else if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
    e.preventDefault();
    if (props.text.trim()) emit('save');
  }
}
</script>

<template>
  <div ref="root" class="agent-note">
    <div class="agent-note-head">
      <SvgIcon name="octicon-note" :size="14" class="agent-note-icon"/>
      <span class="tw-flex-1 tw-min-w-0"><strong>{{ texts.line_note }}</strong> · {{ where }}</span>
      <template v-if="!writing">
        <button type="button" class="btn interact-bg agent-note-ib" :aria-label="texts.line_note_edit" :title="texts.line_note_edit" @click="emit('edit')"><SvgIcon name="octicon-pencil" :size="13"/></button>
        <button type="button" class="btn interact-bg agent-note-ib" :aria-label="texts.line_note_remove" :title="texts.line_note_remove" @click="emit('remove')"><SvgIcon name="octicon-x" :size="14"/></button>
      </template>
    </div>
    <div v-if="!writing" class="agent-note-text">{{ text }}</div>
    <template v-else>
      <textarea
        ref="input" class="agent-note-input" rows="2" :value="text" :aria-label="`${texts.line_note}, ${where}`" :placeholder="texts.line_note_placeholder"
        @input="emit('text', ($event.target as HTMLTextAreaElement).value)" @keydown="onKey"
      />
      <div class="agent-note-hint">{{ texts.line_note_private }}</div>
      <div class="agent-note-foot">
        <button type="button" class="ui small basic button" @click="emit('cancel')">{{ texts.cancel }}</button>
        <button type="button" class="ui small primary button" :disabled="!text.trim()" @click="emit('save')">{{ writing === 'new' ? texts.line_note_add : texts.save }}</button>
      </div>
    </template>
  </div>
</template>

<style scoped>
.agent-note {
  padding: 6px 6px 8px 10px;
  border-radius: 8px;
}

.agent-note-head {
  display: flex;
  align-items: center;
  gap: 6px;
  min-height: 22px;
  color: var(--color-text-light);
  font-size: 12px;
}

.agent-note-head strong {
  color: var(--color-text);
}

.agent-note-ib {
  display: inline-grid;
  flex: none;
  place-items: center;
  width: 22px;
  height: 22px;
  color: var(--color-text-light-2);
}

.agent-note-text {
  padding-inline-end: 4px;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.agent-note-input {
  display: block;
  width: calc(100% - 4px);
  min-height: 54px;
  margin-top: 4px;
  padding: 6px 8px;
  border-radius: 6px;
  outline: none;
  background: var(--color-input-background);
  color: var(--color-text);
  font: inherit;
  resize: vertical;
}

.agent-note-hint {
  margin-top: 6px;
  color: var(--color-text-light-2);
  font-size: 12px;
}

.agent-note-foot {
  display: flex;
  justify-content: flex-end;
  gap: 6px;
  margin: 6px 4px 0 0;
}

.agent-note-foot > .ui.button {
  margin: 0;
}

@media (pointer: coarse) {
  .agent-note-ib {
    width: 32px;
    height: 32px;
  }
}
</style>
