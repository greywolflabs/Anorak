<script lang="ts" setup>
import {computed, shallowRef} from 'vue';
import {GET, POST} from '../modules/fetch.ts';
import {format} from './PipelineNodeEditor.utils.ts';
import {fleetFileTag, needsDialog, promotersText} from './AgentTaskFleetDraftCard.utils.ts';
import type {GitFleetDraft} from '../features/agents/task-git.ts';
import type {FleetDraftItem} from '../features/agents/chat-model.ts';

// the card of a task's fleet draft that propose_runner_change made ready (mockup frame 7); draft is its state from the
// task's git, null for a viewer who can't read the fleet; it acts only while the draft is still what the card shows
const props = defineProps<{item: FleetDraftItem, draft: GitFleetDraft | null, texts: Record<string, string>}>();
const emit = defineEmits<{changed: []}>();
const t = props.texts;

const busy = shallowRef(false);
const error = shallowRef('');
const outcome = shallowRef('');
const current = computed(() => props.item.latest && props.draft?.state === 'draft' && props.draft.head === props.item.head);
const countsLine = computed(() => props.item.counts.join(', '));
const atHead = computed(() => `&head=${encodeURIComponent(props.item.head)}`); // the editor opens nothing for a draft that moved since

const status = computed(() => {
  const d = props.draft;
  if (outcome.value) return outcome.value;
  if (!d) return '';
  if (d.state === 'promoted') return d.version ? format(t.fleet_card_promoted_version, d.version) : t.fleet_card_promoted;
  if (!props.item.latest) return t.fleet_card_older;
  if (d.state === 'waiting') return d.waiting?.length ? format(t.draft_card_waiting_for, d.waiting.join(', ')) : t.draft_card_waiting;
  if (d.state === 'none') return t.draft_card_none;
  if (d.head !== props.item.head) return t.fleet_card_changed;
  if (d.behind) return t.fleet_card_behind;
  if (!d.promote_url) return promotersText(d.promoters, t);
  return '';
});

// promote goes live in one click when there is nothing to confirm, read or ask for; otherwise the Edit tab's Promote dialog opens
async function promote() {
  const d = props.draft!;
  busy.value = true;
  error.value = '';
  try {
    const resp = await GET(`${d.promote_url}?branch=${encodeURIComponent(props.item.branch)}`);
    const check = await resp.json();
    if (!resp.ok) {
      error.value = check.errorMessage ?? t.fleet_card_failed;
      return;
    }
    if (check.head !== props.item.head) {
      error.value = t.fleet_card_changed;
      emit('changed');
      return;
    }
    if (needsDialog(check)) {
      window.location.href = `${d.edit_url}&promote=1${atHead.value}`;
      return;
    }
    const done = await POST(d.promote_url!, {data: {branch: props.item.branch, head: check.head, base: check.base, note: props.item.note || check.note, card: true}});
    const out = await done.json();
    if (!done.ok) error.value = out.errorMessage ?? t.fleet_card_failed;
    else if (out.ok) outcome.value = out.message;
    else error.value = out.message;
    emit('changed');
  } catch {
    error.value = t.fleet_card_failed;
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="agent-draft-card agent-fleet-card" data-testid="fleet-draft-card">
    <div class="agent-draft-h">
      <span class="pb-ftag" :class="draft?.state === 'promoted' ? 'pb-ftag-live' : 'pb-ftag-draft'">{{ draft?.state === 'promoted' ? t.draft_card_tag_live : t.draft_card_tag_draft }}</span>
      <b>{{ t.fleet_card_title }}</b>
      <span class="tw-flex-1"/>
      <span class="agent-draft-faint">{{ format(item.files.length === 1 ? t.fleet_card_change : t.fleet_card_changes, item.files.length) }}</span>
    </div>
    <div class="agent-draft-b">
      <span v-for="f in item.files" :key="f.path" class="tw-min-w-0">
        <span v-if="fleetFileTag(f.op)" class="pb-ftag" :class="fleetFileTag(f.op) === 'new' ? 'pb-ftag-newdraft' : 'pb-ftag-removed'">{{ t[`fleet_card_tag_${fleetFileTag(f.op)}`] }}</span><span v-else class="agent-fleet-mark">●</span> <span class="tw-font-mono tw-break-anywhere">{{ f.path }}</span> <span v-if="f.path === 'runners/fleet.yaml'" class="agent-draft-faint">{{ countsLine }}</span>
      </span>
    </div>
    <div class="agent-draft-ft">
      <span v-if="status" class="agent-draft-dim tw-self-center" data-testid="fleet-draft-status">{{ status }}</span>
      <span class="tw-flex-1"/>
      <a v-if="draft" class="pb-btn" :href="draft.open_url">{{ draft.state === 'promoted' ? t.fleet_card_open_live : t.draft_card_open }}</a>
      <template v-if="current && !outcome">
        <a v-if="draft!.try_url" class="pb-btn" :href="`${draft!.try_url}${atHead}`">▶ {{ t.fleet_card_try }}</a>
        <button v-if="draft!.promote_url" type="button" class="pb-btn go" :disabled="busy" data-testid="fleet-draft-promote" @click="promote">{{ busy ? t.draft_card_promoting : t.draft_card_promote }}</button>
      </template>
      <span v-if="error" class="agent-draft-err">{{ error }}</span>
    </div>
  </div>
</template>
