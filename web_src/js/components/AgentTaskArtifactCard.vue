<script lang="ts" setup>
import {computed, shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {formatBytes} from '../utils.ts';
import {artifactKind, artifactLink, artifactName, artifactPreviewed} from '../features/agents/artifacts.ts';
import type {ArtifactItem} from '../features/agents/chat-model.ts';

// base is the task's artifacts URL; deletedBy names who deleted the artifact, when the task says
const props = defineProps<{item: ArtifactItem, base: string, deletedBy: string, texts: Record<string, string>}>();

const broken = shallowRef(false); // a revision pruned since shows its icon
const rev = computed(() => (props.item.latest ? 0 : props.item.revisionId));
const meta = computed(() => {
  const a = props.item, t = props.texts;
  if (a.gone) return [props.deletedBy ? t.artifact_deleted_by.replace('%[1]s', () => props.deletedBy) : t.artifact_deleted, a.path].join(' · ');
  return [a.path, t[`artifact_type_${artifactKind(a.mediaType).type}`] ?? a.mediaType, formatBytes(a.size), a.number > 1 ? t.artifact_revision.replace('%[1]d', String(a.number)) : ''].filter(Boolean).join(' · ');
});
</script>

<template>
  <div class="agent-artifact" :class="{'agent-artifact-gone': item.gone}">
    <img v-if="!item.gone && artifactPreviewed(item.mediaType) && !broken" class="agent-artifact-icon" :src="artifactLink(base, item.path, 'inline', rev)" alt="" loading="lazy" @error="broken = true">
    <span v-else class="agent-artifact-icon"><SvgIcon :name="artifactKind(item.mediaType).icon"/></span>
    <div class="tw-min-w-0">
      <div class="agent-artifact-title">{{ artifactName(item.path, item.title) }}</div>
      <div class="agent-artifact-meta">{{ meta }}</div>
    </div>
    <span v-if="!item.gone" class="flex-text-inline">
      <a class="ui tiny compact basic button" :href="artifactLink(base, item.path, '', rev)">{{ texts.artifact_open }}</a>
      <a class="ui tiny compact basic icon button" :href="artifactLink(base, item.path, 'raw', rev)" :title="texts.artifact_download" :aria-label="texts.artifact_download"><SvgIcon name="octicon-download"/></a>
    </span>
  </div>
</template>

<style scoped>
.agent-artifact { /* past the avatar, as the work is */
  display: grid;
  grid-template-columns: 40px minmax(0, 1fr) auto;
  gap: 12px;
  align-items: center;
  margin-left: 38px;
  padding: 10px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: 8px;
  background: var(--color-box-body);
  font-size: 13.5px;
}

.agent-artifact-icon {
  display: grid;
  place-items: center;
  width: 40px;
  height: 40px;
  border-radius: 6px;
  background: var(--color-secondary);
  color: var(--color-text-light);
  object-fit: cover;
}

.agent-artifact-title {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-weight: var(--font-weight-semibold);
}

.agent-artifact-meta {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 12.5px;
  color: var(--color-text-light-2);
}

.agent-artifact-gone {
  opacity: 0.7;
}

.agent-artifact-gone .agent-artifact-title {
  text-decoration: line-through;
  font-weight: var(--font-weight-medium);
}
</style>
