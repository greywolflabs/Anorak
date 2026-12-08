<script lang="ts" setup>
import {defineAsyncComponent, onBeforeUnmount, ref, watch} from 'vue';
import {GET} from '../modules/fetch.ts';
import {followTrace} from '../features/repo-pipelines-trace.ts';
import type {NodeRun, PipelineGraphData} from './PipelineGraph.utils.ts';

type Answer = {
  graph: {graph: PipelineGraphData; startsOn?: {summary: string}; startedByName?: string} | null;
  statuses: Record<string, NodeRun>;
  done: boolean;
  file: string;
  path: string;
  sub: string;
  filesLink: string;
  interval: number;
  texts: Record<string, string>;
};

const PipelineGraph = defineAsyncComponent(() => import('./PipelineGraph.vue')); // its own chunk, as on Files

const props = defineProps<{runLink: string; attempt: number; workflowLink: string}>();
const emit = defineEmits<{fallback: []}>();

const answer = ref<Answer | null>(null);
const statuses = ref<Record<string, NodeRun>>({});
const live = ref(false);
let stop: (() => void) | null = null;
let seq = 0; // an answer for a run or attempt no longer shown is dropped

async function load() {
  stop?.();
  stop = null;
  answer.value = null;
  const mine = ++seq;
  const url = `${props.runLink}/graph?attempt=${props.attempt}`;
  let got: Answer | null = null;
  try {
    const resp = await GET(url);
    if (resp.ok) got = await resp.json();
  } catch { /* a failed request keeps Gitea's graph */ }
  if (mine !== seq) return;
  if (!got?.graph) {
    emit('fallback');
    return;
  }
  answer.value = got;
  statuses.value = got.statuses;
  live.value = !got.done;
  if (live.value) stop = followTrace(got.statuses, `${url}&trace=1`, got.interval, (s) => statuses.value = s, () => live.value = false);
}
watch(() => [props.runLink, props.attempt], load, {immediate: true});
onBeforeUnmount(() => {
  seq++;
  stop?.();
});
</script>

<template>
  <div v-if="answer" class="action-run-pipeline-graph">
    <div class="flex-text-block tw-flex-wrap tw-px-4 tw-py-3 action-run-pipeline-graph-head">
      <div class="tw-flex-1 tw-min-w-0">
        <a v-if="workflowLink" class="action-run-pipeline-graph-file silenced" :href="workflowLink" :title="answer.path">{{ answer.file }}</a>
        <span v-else class="action-run-pipeline-graph-file" :title="answer.path">{{ answer.file }}</span>
        <div class="action-run-pipeline-graph-sub gt-ellipsis">{{ answer.sub }}</div>
      </div>
      <span v-if="live" class="pb-live"><i/>{{ answer.texts.live }}</span>
      <a v-if="answer.filesLink" class="ui small basic button" :href="answer.filesLink">{{ answer.texts.open }}</a>
    </div>
    <PipelineGraph :data="answer.graph!" :texts="answer.texts" node-link="" :statuses="statuses" :job-link="`${runLink}/jobs/`" fitted/>
  </div>
</template>

<style scoped>
.action-run-pipeline-graph-head {
  border-bottom: 1px solid var(--color-secondary);
}

.action-run-pipeline-graph-file {
  font-size: 16px;
  font-weight: var(--font-weight-semibold);
  color: var(--color-text);
}

.action-run-pipeline-graph-sub {
  font-size: 12px;
  color: var(--color-text-light-2);
}
</style>
