<script lang="ts" setup>
import {computed, shallowRef} from 'vue';
import {GET} from '../modules/fetch.ts';
import {format} from '../features/agents/added-repos.ts';
import type {TaskDiff} from '../features/agents/task-git.ts';

// A same-files chat's save, as its x.project.saved line in the chat: it opens to the files the save changed, read once.
const props = defineProps<{
  save: {commit: string, files?: {added?: number, changed?: number, deleted?: number}, skipped?: number},
  taskUrl: string, texts: Record<string, string>,
}>();

const count = computed(() => (props.save.files?.added ?? 0) + (props.save.files?.changed ?? 0) + (props.save.files?.deleted ?? 0));
const summary = computed(() => {
  if (count.value === 0) return props.texts.project_saved_line_none;
  return count.value === 1 ? props.texts.project_saved_line_one : format(props.texts.project_saved_line, count.value);
});
const diff = shallowRef<TaskDiff | null>(null);
const failed = shallowRef(false);
let asked = false;

async function onToggle(e: Event) {
  if (!(e.target as HTMLDetailsElement).open || asked) return;
  asked = true;
  try {
    const resp = await GET(`${props.taskUrl}/git/diff?sha=${encodeURIComponent(props.save.commit)}`);
    if (!resp.ok) throw new Error(String(resp.status));
    diff.value = await resp.json();
  } catch {
    failed.value = true;
    asked = false; // the next opening tries again
  }
}
const statusText = (status: string) => props.texts[`project_saved_${status === 'added' || status === 'deleted' ? status : 'changed'}`];
</script>

<template>
  <details class="agent-note agent-saved" @toggle="onToggle">
    <summary>{{ summary }}</summary>
    <ul v-if="diff" class="agent-saved-files">
      <li v-for="f in diff.files" :key="f.path"><span class="tw-break-anywhere">{{ f.path }}</span> <span class="tw-text-text-light">· {{ statusText(f.status) }}</span></li>
      <li v-if="diff.more" class="tw-text-text-light">{{ format(texts.project_saved_line_more, diff.more) }}</li>
    </ul>
    <div v-else-if="failed" class="tw-text-text-light">{{ texts.project_saved_line_failed }}</div>
    <div v-if="save.skipped" class="tw-text-text-light">{{ save.skipped === 1 ? texts.project_saved_line_skipped_one : format(texts.project_saved_line_skipped, save.skipped) }}</div>
  </details>
</template>

<style scoped>
.agent-saved-files {
  margin: 4px 0 0;
  padding-left: 18px;
}
</style>
