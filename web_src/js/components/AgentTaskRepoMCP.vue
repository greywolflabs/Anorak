<script lang="ts" setup>
import {computed} from 'vue';
import SvgIcon from './SvgIcon.vue';
import type {RepoMCP} from '../features/agents/task-feed.ts';

// The repo's own MCP servers, its .mcp.json's, which Claude Code starts in the task's turns only once the driver allowed
// them as they stand.
// unsaved: a same-files chat's work no save took yet, which may change the file once it is saved
const props = defineProps<{mcp: RepoMCP, allowed: string, drives: boolean, busy: boolean, unsaved?: boolean, texts: Record<string, string>}>();
const emit = defineEmits<{allow: [digest: string], revoke: []}>();

const state = computed(() => {
  if (props.mcp.invalid) return 'invalid';
  if (!props.allowed) return 'off';
  return props.allowed === props.mcp.digest ? 'allowed' : 'changed';
});
</script>

<template>
  <section class="agent-mcp" :aria-label="texts.mcp_title">
    <h3 class="agent-mcp-head agent-side-handle"><SvgIcon name="octicon-plug" :size="14"/> {{ texts.mcp_title }}</h3>
    <div v-if="mcp.servers?.length" class="tw-font-mono tw-break-anywhere">{{ mcp.servers.join(', ') }}</div>
    <div class="agent-mcp-meta">{{ texts[`mcp_${state}`] }}</div>
    <div v-if="drives" class="flex-text-block tw-mt-2">
      <button v-if="state === 'off' || state === 'changed'" class="ui mini basic button" type="button" :class="{loading: busy}" :disabled="busy" @click="emit('allow', mcp.digest)">{{ texts.mcp_allow }}</button>
      <button v-if="allowed" class="ui mini basic button" type="button" :class="{loading: busy}" :disabled="busy" @click="emit('revoke')">{{ texts.mcp_revoke }}</button>
    </div>
    <div v-if="drives" class="agent-mcp-meta tw-mt-2">{{ texts.mcp_next_turn }}</div>
    <div v-if="unsaved" class="agent-mcp-meta tw-mt-2">{{ texts.project_mcp_unsaved }}</div>
  </section>
</template>

<style scoped>
.agent-mcp {
  padding: 10px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  font-size: 13px;
}

.agent-mcp-head {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0 0 6px;
  font-size: 11px;
  font-weight: var(--font-weight-semibold);
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--color-text-light);
}

.agent-mcp-meta {
  font-size: 12px;
  color: var(--color-text-light);
}
</style>
