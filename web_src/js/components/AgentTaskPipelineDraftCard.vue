<script lang="ts" setup>
import {computed, shallowRef} from 'vue';
import {POST} from '../modules/fetch.ts';
import {format} from './PipelineNodeEditor.utils.ts';
import type {GitCIDraft} from '../features/agents/task-git.ts';
import type {PipelineDraftItem} from '../features/agents/chat-model.ts';

// the card of a task's pipeline draft that propose_pipeline_change made ready (mockup scene 6); draft is its state from the
// task's git, null while unread or for a viewer who can't read the pipeline repository; only the latest card of a
// repository acts
// agent names who wrote it, for its tag
const props = defineProps<{item: PipelineDraftItem, draft: GitCIDraft | null, agent: string, texts: Record<string, string>}>();
const emit = defineEmits<{changed: []}>();
const t = props.texts;


const busy = shallowRef(false);
const error = shallowRef('');
const live = computed(() => props.item.latest && props.draft !== null);
const pipelines = computed(() => (live.value ? props.draft!.pipelines : []));
// without the draft's own pipelines (promoted, or an older card) the card names the event's first pipeline file
const firstFile = computed(() => props.item.files.find((f) => /\.ya?ml$/.test(f) && !f.startsWith('nodes/')) ?? '');
const promoted = computed(() => props.draft?.state === 'promoted');
const openURL = computed(() => {
  const d = props.draft!;
  return promoted.value && firstFile.value ? `${d.open_url}?file=${encodeURIComponent(firstFile.value)}` : d.open_url;
});

function runsAs(names: string[] | undefined): string {
  if (!names?.length) return '';
  const others = names.filter((n) => n !== 'starter');
  if (!names.includes('starter')) return format(t.draft_card_runs_as, others.join(', '));
  if (!others.length) return format(t.draft_card_runs_as, t.draft_card_starter);
  return format(t.draft_card_runs_as, format(t.draft_card_starter_or, t.draft_card_starter, others.join(', ')));
}

const status = computed(() => {
  const d = props.draft;
  if (!props.item.latest) return t.draft_card_older;
  if (!d) return '';
  if (d.state === 'promoted') return d.version ? format(t.draft_card_promoted_version, d.version) : t.draft_card_promoted;
  if (d.state === 'waiting') return d.waiting?.length ? format(t.draft_card_waiting_for, d.waiting.join(', ')) : t.draft_card_waiting;
  if (d.state === 'none') return t.draft_card_none;
  return '';
});

// promote goes live in one click when nothing asks for a review; otherwise the Pipelines tab's Promote dialog picks who to ask
async function promote() {
  const d = props.draft!;
  busy.value = true;
  error.value = '';
  try {
    const resp = await POST(d.promote_url!, {data: {check: true, branch: props.item.branch}});
    const check = await resp.json();
    if (!resp.ok) {
      error.value = check.errorMessage ?? t.draft_card_failed;
      return;
    }
    if (check.ask || check.review) {
      window.location.href = `${d.open_url}&promote=1`;
      return;
    }
    const done = await POST(d.promote_url!, {data: {head: check.head, branch: props.item.branch}});
    const out = await done.json();
    if (!done.ok) error.value = out.errorMessage ?? t.draft_card_failed;
    emit('changed');
  } catch {
    error.value = t.draft_card_failed;
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="agent-draft-card" data-testid="pipeline-draft-card">
    <template v-if="pipelines.length">
      <template v-for="p in pipelines" :key="p.file">
        <div class="agent-draft-h">
          <span class="pb-ftag" :class="`pb-ftag-${p.tag}`">{{ format(t.draft_card_tag_change, agent) }}</span>
          <span class="tw-font-mono tw-truncate">{{ p.name }}</span>
          <span class="tw-flex-1"/>
          <span class="agent-draft-faint">{{ format(p.node_count === 1 ? t.draft_card_node : t.draft_card_nodes, p.node_count) }}</span>
        </div>
        <div class="agent-draft-b">
          <div class="agent-draft-dim">{{ format(t.draft_card_in, item.repo) }} · {{ t.draft_card_starts_on }} <b>{{ p.starts_on }}</b><template v-if="runsAs(p.runs_as)"> · {{ runsAs(p.runs_as) }}</template></div>
          <div class="agent-draft-steps">
            <span class="agent-draft-stp">{{ t.draft_card_starts_on }}</span>
            <template v-for="n in p.nodes" :key="n"><span class="agent-draft-arr">→</span><span class="agent-draft-stp tw-font-mono">{{ n }}</span></template>
            <span v-if="p.node_count > p.nodes.length" class="agent-draft-faint">{{ format(t.draft_card_more, p.node_count - p.nodes.length) }}</span>
          </div>
        </div>
      </template>
    </template>
    <div v-else class="agent-draft-h">
      <span v-if="promoted && item.latest" class="pb-ftag pb-ftag-live">{{ t.draft_card_tag_live }}</span>
      <span class="tw-font-mono tw-truncate">{{ firstFile ? firstFile.split('/').pop()!.replace(/\.ya?ml$/, '') : item.repo }}</span>
      <span class="tw-flex-1"/>
      <span class="agent-draft-faint">{{ format(item.files.length === 1 ? t.draft_card_file : t.draft_card_files, item.files.length) }}</span>
    </div>
    <div class="agent-draft-ft">
      <span v-if="status" class="agent-draft-dim tw-self-center" data-testid="pipeline-draft-status">{{ status }}</span>
      <a v-if="draft" class="pb-btn" :href="openURL">{{ promoted ? t.draft_card_open_live : t.draft_card_open }}</a>
      <template v-if="live && draft!.state === 'draft' && draft!.mine">
        <a v-if="draft!.try_url" class="pb-btn" :href="draft!.try_url">▶ {{ t.draft_card_try }}</a>
        <button v-if="draft!.promote_url" type="button" class="pb-btn go" :disabled="busy" data-testid="pipeline-draft-promote" @click="promote">{{ busy ? t.draft_card_promoting : t.draft_card_promote }}</button>
      </template>
      <span v-if="error" class="agent-draft-err">{{ error }}</span>
    </div>
  </div>
</template>
