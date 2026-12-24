<script lang="ts" setup>
import SvgIcon from './SvgIcon.vue';
import {copyToClipboardWithFeedback} from '../modules/clipboard.ts';
import type {FileEdit} from '../features/agents/task-files.ts';

// A file's buttons, the same on a row of Changes, a row of Files and an open file
//: a row's are icons (Open file on Changes, Copy path, Ask
// about this file, Edit), the open file's are labelled (Copy path sits beside its path there).
const props = defineProps<{
  path: string, texts: Record<string, string>, ask: boolean, edit: FileEdit | null,
  look: 'row' | 'bar' | 'phone', open?: boolean,
}>();
const emit = defineEmits<{'ask': [], 'open': []}>();

function copyPath(e: MouseEvent) {
  copyToClipboardWithFeedback(e.currentTarget as HTMLElement, props.path);
}
</script>

<template>
  <span class="agent-file-btns" :class="look">
    <template v-if="look === 'row'">
      <button v-if="open" type="button" class="btn interact-bg agent-file-ib lead" :aria-label="texts.git_open_file" :title="texts.git_open_file" @click="emit('open')">
        <SvgIcon name="octicon-file" :size="13" class="agent-file-icon"/>
      </button>
      <button type="button" class="btn interact-bg agent-file-ib" :class="{lead: !open}" :aria-label="texts.git_copy_path" :title="texts.git_copy_path" @click="copyPath">
        <SvgIcon name="octicon-copy" :size="13" class="agent-file-icon"/>
      </button>
      <button v-if="ask" type="button" class="btn interact-bg agent-file-ib ask" :class="{lead: !open}" :aria-label="texts.git_ask_file" :title="texts.git_ask_file" @click="emit('ask')">
        <SvgIcon name="octicon-sparkle-fill" :size="13" class="agent-file-icon"/>
      </button>
      <a v-if="edit && !edit.off" class="btn interact-bg agent-file-ib" :href="edit.url" :aria-label="texts.git_edit_file_label" :title="texts.git_edit_file_label">
        <SvgIcon name="octicon-pencil" :size="13" class="agent-file-icon"/>
      </a>
      <button v-else-if="edit" type="button" class="btn agent-file-ib off" aria-disabled="true" :aria-label="texts.git_edit_file_label" :title="texts.git_edit_off" :aria-description="texts.git_edit_off">
        <SvgIcon name="octicon-pencil" :size="13" class="agent-file-icon"/>
      </button>
    </template>
    <template v-else>
      <button v-if="ask" type="button" class="agent-file-tb ask" @click="emit('ask')">
        <SvgIcon name="octicon-sparkle-fill" :size="13" class="agent-file-icon"/>{{ texts.git_ask_file }}
      </button>
      <a v-if="edit && !edit.off" class="agent-file-tb" :href="edit.url" :title="texts.git_edit_file_label">
        <SvgIcon name="octicon-pencil" :size="13" class="agent-file-icon"/>{{ texts.git_edit_file }}
      </a>
      <button v-else-if="edit" type="button" class="agent-file-tb off" aria-disabled="true" :title="texts.git_edit_off" :aria-description="texts.git_edit_off">
        <SvgIcon name="octicon-pencil" :size="13" class="agent-file-icon"/>{{ texts.git_edit_file }}
      </button>
    </template>
  </span>
</template>

<style scoped>
/* the mockup's .racts .ib (a row's) and .tb (an open file's), docs/anorak/design/agents/task-files.html; Ask's purple is
   in agents.css beside its tokens */
.agent-file-btns {
  display: inline-flex;
  align-items: center;
  flex: none;
}

.agent-file-btns.row {
  gap: 1px;
}

.agent-file-btns.bar {
  gap: 5px;
}

.agent-file-btns.phone {
  gap: 6px;
}

.agent-file-ib {
  display: inline-grid;
  place-items: center;
  width: 22px;
  height: 22px;
  padding: 0;
  border: 1px solid transparent;
  border-radius: 5px;
  color: var(--color-text-light-2);
}

@media (hover: none) { /* a row on a touch screen keeps Open file, or without one Copy path and Ask; the rest are in the open file */
  .agent-file-btns.row > :not(.lead) {
    display: none;
  }
}

.agent-file-ib.off {
  cursor: default;
}

.agent-file-ib.off .agent-file-icon,
.agent-file-tb.off .agent-file-icon {
  opacity: .35;
}

.agent-file-tb {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  flex: none;
  height: 24px;
  padding: 0 8px;
  border: 1px solid var(--color-input-border);
  border-radius: 6px;
  background: var(--color-box-body);
  color: var(--color-text);
  font-size: 12px;
  white-space: nowrap;
  cursor: pointer;
}

.agent-file-tb:hover {
  background: var(--color-hover);
  color: var(--color-text);
}

.agent-file-tb.off,
.agent-file-tb.off:hover {
  background: var(--color-box-body);
  color: var(--color-text-light-2);
  cursor: default;
}

.agent-file-btns.phone .agent-file-tb {
  height: 32px;
  padding: 0 10px;
}
</style>
