<script lang="ts" setup>
import {onBeforeUnmount, onMounted, shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import ActionStatusIcon from './ActionStatusIcon.vue';
import type {PipelineRuns} from '../features/agents/task-feed.ts';

defineProps<{runs: PipelineRuns, texts: Record<string, string>}>();

// below 1024 px the column stacks with the chat, so the card folds to its newest run as the git column does
const wideQuery = window.matchMedia('(min-width: 1024px)');
const wide = shallowRef(wideQuery.matches);
const unfolded = shallowRef(false);
const onWide = (e: MediaQueryListEvent) => { wide.value = e.matches };
onMounted(() => wideQuery.addEventListener('change', onWide));
onBeforeUnmount(() => wideQuery.removeEventListener('change', onWide));
const onToggle = (e: Event) => { if (!wide.value) unfolded.value = (e.target as HTMLDetailsElement).open };
</script>

<template>
  <details class="agent-runs" :open="wide || unfolded" :aria-label="texts.pipeline_runs" @toggle="onToggle">
    <summary class="agent-runs-summary">
      {{ texts.pipeline_runs }} · <span role="img" :aria-label="runs.runs[0].status_label"><ActionStatusIcon :status="runs.runs[0].status" icon-variant="circle-fill" :size="12"/></span> {{ runs.runs[0].pipeline }} #{{ runs.runs[0].id }}
    </summary>
    <section class="agent-runs-card">
      <h3 class="agent-runs-head"><SvgIcon name="octicon-history" :size="14"/> {{ texts.pipeline_runs }}</h3>
      <ul class="agent-runs-list">
        <li v-for="run in runs.runs" :key="run.id" class="flex-text-block">
          <span role="img" :aria-label="run.status_label" :data-tooltip-content="run.status_label"><ActionStatusIcon :status="run.status" icon-variant="circle-fill" :size="14"/></span>
          <div class="tw-min-w-0 tw-flex-1">
            <a class="agent-runs-name" :href="run.url">{{ run.pipeline }} #{{ run.id }}</a>
            <div class="agent-runs-meta">
              <span class="tw-font-mono tw-break-anywhere">{{ run.ref_label }}</span> · <relative-time :datetime="run.created" prefix=""/>
            </div>
          </div>
        </li>
      </ul>
      <div v-if="runs.all_url" class="agent-runs-meta tw-mt-2"><a :href="runs.all_url">{{ texts.pipeline_runs_all }}</a></div>
    </section>
  </details>
</template>

<style scoped>
.agent-runs {
  margin-top: 12px;
}

.agent-runs-summary {
  cursor: pointer;
  padding: 8px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  font-size: 13px;
  overflow-wrap: anywhere;
}

.agent-runs-card {
  margin-top: 12px;
  padding: 10px 12px;
  border: 1px solid var(--color-secondary);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  font-size: 13px;
}

.agent-runs-head {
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

.agent-runs-list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.agent-runs-list li + li {
  margin-top: 6px;
}

.agent-runs-name {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--color-text);
}

.agent-runs-meta {
  font-size: 12px;
  color: var(--color-text-light);
}

@media (min-width: 1024px) {
  .agent-runs-summary {
    display: none;
  }

  .agent-runs-card {
    margin-top: 0;
  }
}
</style>
