<script lang="ts" setup>
import type {MemoryCard} from '../features/agents/chat-model.ts';

// repo is the task's owner/name; entries is false where the line above already shows the change
const props = withDefaults(defineProps<{card: MemoryCard, repo: string, texts: Record<string, string>, entries?: boolean}>(), {entries: true});
const reach = (s: string) => s.replace('%[1]s', () => props.repo);
</script>

<template>
  <div class="agent-memory-card">
    <span class="agent-memory-tag" :class="{shared: card.note === 'repo'}">{{ texts[`memory_tag_${card.note}`] }}</span>
    <template v-if="entries">
      <div v-for="(entry, i) in card.added" :key="`a${i}`">{{ texts.memory_added }} <span class="tw-text-text-light">{{ entry }}</span></div>
      <div v-for="(entry, i) in card.removed" :key="`r${i}`">{{ texts.memory_removed }} <span class="tw-text-text-light">{{ entry }}</span></div>
    </template>
    <div class="tw-text-text-light-2">{{ reach(texts[`memory_reach_${card.note}`]) }}</div>
  </div>
</template>

<style scoped>
.agent-memory-card {
  max-width: 520px;
  margin: 2px 0 4px 22px;
  padding: 6px 10px;
  border: 1px solid var(--color-secondary);
  border-radius: 8px;
  font-size: 13px;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.agent-memory-tag { /* which note the save went to, the shared one in the primary colour */
  float: right;
  margin-left: 8px;
  padding: 0 5px;
  border: 1px solid var(--color-secondary);
  border-radius: 4px;
  font-size: 10.5px;
  font-weight: var(--font-weight-medium);
  line-height: 16px;
  white-space: nowrap;
}

.agent-memory-tag.shared {
  border-color: var(--color-primary);
  color: var(--color-primary);
}
</style>
