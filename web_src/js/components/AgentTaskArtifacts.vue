<script lang="ts" setup>
import {onBeforeUnmount, onMounted, shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {artifactKind, artifactName, type TaskArtifact} from '../features/agents/artifacts.ts';

defineProps<{artifacts: TaskArtifact[], allUrl: string, texts: Record<string, string>}>();

// below 1024 px the column stacks with the chat, so the card folds to its newest artifact as the pipeline runs do
const wideQuery = window.matchMedia('(min-width: 1024px)');
const wide = shallowRef(wideQuery.matches);
const unfolded = shallowRef(false);
const onWide = (e: MediaQueryListEvent) => { wide.value = e.matches };
onMounted(() => wideQuery.addEventListener('change', onWide));
onBeforeUnmount(() => wideQuery.removeEventListener('change', onWide));
const onToggle = (e: Event) => { if (!wide.value) unfolded.value = (e.target as HTMLDetailsElement).open };
const revision = (texts: Record<string, string>, n: number) => texts.artifact_revision.replace('%[1]d', String(n));
</script>

<template>
  <details class="agent-artifacts" :open="wide || unfolded" :aria-label="texts.artifacts" @toggle="onToggle">
    <summary class="agent-artifacts-summary">
      {{ texts.artifacts }} · {{ artifacts.length }} · {{ artifactName(artifacts[0].path, artifacts[0].title) }}
    </summary>
    <section class="agent-artifacts-card">
      <h3 class="agent-artifacts-head"><SvgIcon name="octicon-package" :size="14"/> {{ texts.artifacts }} <span class="agent-artifacts-count">{{ artifacts.length }}</span></h3>
      <ul class="agent-artifacts-list">
        <li v-for="a in artifacts" :key="a.doc_id">
          <SvgIcon :name="artifactKind(a.media_type).icon" class="agent-artifacts-icon"/>
          <div class="tw-min-w-0">
            <a class="agent-artifacts-name" :href="a.url">{{ artifactName(a.path, a.title) }}</a>
            <div class="agent-artifacts-meta">
              <span class="tw-break-anywhere">{{ a.path }}</span><template v-if="a.revisions > 1"> · {{ revision(texts, a.revisions) }}</template> · <relative-time :datetime="a.updated" prefix=""/>
            </div>
          </div>
        </li>
      </ul>
      <div class="agent-artifacts-all"><a :href="allUrl">{{ texts.artifacts_all }}</a></div>
    </section>
  </details>
</template>

<style scoped>
.agent-artifacts {
  margin-bottom: 12px;
}

.agent-artifacts-summary {
  cursor: pointer;
  padding: 8px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  font-size: 13px;
  overflow-wrap: anywhere;
}

.agent-artifacts-card {
  margin-top: 12px;
  padding: 10px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: 6px;
  background: var(--color-box-body);
  font-size: 13px;
}

.agent-artifacts-head {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0 0 8px;
  font-size: 11px;
  font-weight: var(--font-weight-semibold);
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--color-text-light-2);
}

.agent-artifacts-count {
  margin-left: auto;
  font-weight: var(--font-weight-medium);
  letter-spacing: 0;
  text-transform: none;
}

.agent-artifacts-list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.agent-artifacts-list li {
  display: grid;
  grid-template-columns: 16px minmax(0, 1fr);
  gap: 8px;
  align-items: start;
}

.agent-artifacts-list li + li {
  margin-top: 8px;
}

.agent-artifacts-icon {
  margin-top: 2px;
  color: var(--color-text-light-2);
}

.agent-artifacts-name {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--color-text);
}

.agent-artifacts-meta {
  font-size: 12px;
  color: var(--color-text-light-2);
}

.agent-artifacts-all {
  margin-top: 8px;
  font-size: 12px;
}

@media (min-width: 1024px) {
  .agent-artifacts-summary {
    display: none;
  }

  .agent-artifacts-card {
    margin-top: 0;
  }
}
</style>
