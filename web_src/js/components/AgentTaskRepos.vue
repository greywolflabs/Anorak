<script lang="ts" setup>
import {computed, shallowRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentRepoAddMenu from './AgentRepoAddMenu.vue';
import {format, mergeWait, moved, repoRows, rowMerged, runProgress, type RepoRow} from '../features/agents/added-repos.ts';
import type {TaskGit} from '../features/agents/task-git.ts';

// The Repos card of a task that changes several repos (mockup scene 3), in the Branch card's place: a row per repo in
// merge order, which the driver drags, and Merge all in order; a stopped run says what merged, why it stopped and what
// to do next. A reader sees only the repos whose code they read, and counts and progress only when they see them all.
const props = defineProps<{
  git: TaskGit, homeId: number, homeName: string, taskIndex: number, texts: Record<string, string>, drives: boolean, busy: string,
}>();
const emit = defineEmits<{
  'order': [ids: number[]], 'merge-all': [], 'add': [body: {repo: string, name?: string, expect?: string}], 'remove': [repo: string],
  'restore': [repo: string], 'ask-fix': [text: string],
}>();

const rows = computed(() => repoRows(props.git, props.homeId, props.homeName));
const mergeAll = computed(() => props.git.merge_all);
const state = computed(() => mergeAll.value?.state ?? '');
const mayReorder = computed(() => Boolean(mergeAll.value?.may_reorder) && props.drives && !props.busy);
const stoppedRow = computed(() => (state.value === 'stopped' ? rows.value.find((r) => r.full === mergeAll.value!.stopped_at) : undefined));
const progress = computed(() => (mergeAll.value ? runProgress(rows.value, mergeAll.value) : {done: 0, total: 0}));
const wait = computed(() => mergeWait(rows.value, mergeAll.value, props.texts));
const finished = computed(() => state.value === 'finished' && !mergeAll.value!.next); // a repo added since can open more
const canMerge = computed(() => Boolean(mergeAll.value?.next) && !wait.value && !props.busy && state.value !== 'running');

function checksText(r: RepoRow): {text: string, cls: string} | null {
  switch (r.checks) {
    case 'success': return {text: props.texts.repos_checks_success, cls: 'ok'};
    case 'pending': return {text: props.texts.repos_checks_pending, cls: 'wait'};
    case 'failure': case 'error': return {text: props.texts.repos_checks_failure, cls: 'bad'};
    default: return null;
  }
}
const ordClass = (r: RepoRow) => (rowMerged(r) ? 'done' : stoppedRow.value === r ? 'bad' : '');
const shortTime = (iso?: string) => (iso ? new Date(iso).toLocaleTimeString([], {hour: '2-digit', minute: '2-digit'}) : '');
const reasonText = (r: RepoRow | undefined) => format(props.texts[`repos_reason_${mergeAll.value?.reason}`] ?? props.texts.repos_reason_other, r?.name ?? '', r?.pull?.index ?? '', r?.base ?? '');

// drag ⋮⋮, or ↑/↓ on it, to change the order
const dragging = shallowRef(-1);
const over = shallowRef(-1);
function reorder(from: number, to: number) {
  if (!mayReorder.value || from === to || to < 0 || to >= rows.value.length) return;
  emit('order', moved(rows.value.map((r) => r.id), from, to));
}
function onDrop(i: number) {
  const from = dragging.value;
  dragging.value = over.value = -1;
  reorder(from, i);
}
function onGripKey(e: KeyboardEvent, i: number) {
  if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return;
  e.preventDefault();
  reorder(i, e.key === 'ArrowUp' ? i - 1 : i + 1);
}

const removable = computed(() => rows.value.filter((r) => !r.home && !r.pull));
// the stopped note after its bold head, one string so its sentences keep their spaces
const stopBody = computed(() => {
  const r = stoppedRow.value, merged = (mergeAll.value?.merged ?? []).map((m) => m.slice(m.indexOf('/') + 1));
  const parts = [r ? reasonText(r) : ''];
  if (merged.length) parts.push(format(props.texts[merged.length === 1 ? 'repos_stopped_merged_one' : 'repos_stopped_merged'], new Intl.ListFormat(undefined, {type: 'conjunction'}).format(merged)));
  if (r?.pull) parts.push(format(props.texts.repos_stopped_next, r.pull.index));
  return parts.filter(Boolean).join(' ');
});
const askFix = () => {
  const r = stoppedRow.value!;
  emit('ask-fix', format(props.texts.repos_ask_fix_text, r.full, r.pull?.index ?? '', reasonText(r)));
};
</script>

<template>
  <section class="agent-git-card agent-repos-card">
    <h3 class="agent-git-head agent-side-handle">
      <SvgIcon name="octicon-stack" :size="14"/> {{ texts.repos_card_title }}
      <span class="vs">· <template v-if="mergeAll?.complete !== false">{{ format(texts.repos_card_count, rows.length) }}</template><template v-else>{{ texts.repos_card_order }}</template></span>
      <AgentRepoAddMenu
        v-if="drives" :home-id="homeId" :home-name="homeName" :task-index="taskIndex" :texts="texts" :busy="busy" :removable="removable"
        @add="emit('add', $event)" @remove="emit('remove', $event)"
      />
    </h3>
    <div
      v-for="(r, i) in rows" :key="r.id" class="agent-repos-row" :class="{dragging: dragging === i, over: over === i && dragging !== i}"
      :draggable="mayReorder && !rowMerged(r)" @dragstart="dragging = i" @dragend="dragging = over = -1"
      @dragover.prevent="over = i" @drop.prevent="onDrop(i)"
    >
      <button
        v-if="mayReorder && !rowMerged(r)" type="button" class="agent-repos-grip" :aria-label="format(texts.repos_drag, r.name)"
        :title="format(texts.repos_drag, r.name)" @keydown="onGripKey($event, i)"
      >
        ⋮⋮
      </button>
      <span v-else/>
      <span class="agent-repos-ord" :class="ordClass(r)">{{ rowMerged(r) ? '✓' : i + 1 }}</span>
      <div class="tw-min-w-0">
        <div class="agent-repos-name">
          {{ r.name }}
          <span v-if="r.home" class="agent-repos-home">{{ texts.repos_home_tag }}</span>
          <SvgIcon v-else-if="r.morePrivate" name="octicon-lock" :size="13" :aria-label="texts.repos_label_more_private"/>
        </div>
        <template v-if="rowMerged(r)">
          <div class="agent-repos-meta"><a class="lnk" :href="r.pull!.url">#{{ r.pull!.index }}</a> {{ format(texts.repos_merged_at, shortTime(r.pull!.merged_at)) }}</div>
        </template>
        <template v-else>
          <div v-if="r.branch && stoppedRow !== r" class="agent-repos-branch"><a :href="r.branchUrl">{{ r.branch }}</a> ← {{ r.base }}</div>
          <div v-if="stoppedRow === r" class="agent-repos-meta">
            <a v-if="r.pull" class="lnk" :href="r.pull.url">#{{ r.pull.index }}</a> · {{ format(texts[`repos_reason_short_${mergeAll!.reason}`] ?? texts.repos_stopped_status, r.name, r.pull?.index ?? '', r.base) }}
          </div>
          <div v-else-if="r.blocker === 'missing'" class="agent-repos-meta">
            {{ texts.repos_blocker_missing }}
            <button v-if="drives" type="button" :disabled="Boolean(busy)" @click="emit('restore', r.full)">{{ texts.repos_restore }}</button>
          </div>
          <div v-else-if="r.blocker === 'collision' || r.blocker === 'not_ready'" class="agent-repos-meta">{{ texts[`repos_blocker_${r.blocker}`] }}</div>
          <div v-else-if="r.branch" class="agent-repos-meta">
            {{ format(texts.repos_ahead_behind, r.ahead, r.behind) }}<template v-if="r.pull"> · <a class="lnk" :href="r.pull.url">#{{ r.pull.index }}</a></template>
          </div>
        </template>
      </div>
      <div class="agent-repos-st">
        <span v-if="rowMerged(r)" class="ok">{{ texts.repos_merged }}</span>
        <span v-else-if="stoppedRow === r" class="bad">{{ texts[`repos_stopped_status_${mergeAll!.reason}`] ?? texts.repos_stopped_status }}</span>
        <template v-else>
          <span v-if="checksText(r)" :class="checksText(r)!.cls">{{ checksText(r)!.text }}</span>
          <template v-if="r.pull?.state === 'open' || (!r.pull && r.ahead > 0)">
            <br v-if="checksText(r)">
            <span v-if="r.conflict" class="bad">{{ texts.repos_conflict }}</span>
            <span v-else-if="r.mergeable" class="ok">{{ texts.repos_mergeable }}</span>
          </template>
        </template>
      </div>
    </div>
    <div v-if="state === 'stopped'" class="agent-repos-stopnote" role="status">
      <b>{{ mergeAll!.complete ? format(texts.repos_stopped_after, progress.done, progress.total) : texts.repos_stopped_any }}</b> {{ stopBody }}
    </div>
    <div v-if="mergeAll && !finished" class="agent-repos-foot">
      <template v-if="state === 'running'">
        <span class="agent-repos-why" role="status">{{ mergeAll.complete ? format(texts.repos_running, progress.done + 1, progress.total) : texts.repos_running_any }}</span>
      </template>
      <template v-else-if="state === 'stopped'">
        <button v-if="drives && stoppedRow?.pull" type="button" class="agent-repos-ask" @click="askFix">{{ format(texts.repos_ask_fix, stoppedRow.pull.index) }}</button>
        <span v-else class="agent-repos-why">{{ wait }}</span>
        <button type="button" class="agent-repos-mall" :disabled="!canMerge" :aria-busy="busy === 'merge_all'" @click="emit('merge-all')">
          <SvgIcon name="octicon-git-merge" :size="13"/>{{ texts.repos_merge_rest }}
        </button>
      </template>
      <template v-else>
        <span class="agent-repos-why">{{ wait }}</span>
        <button type="button" class="agent-repos-mall" :disabled="!canMerge" :aria-busy="busy === 'merge_all'" @click="emit('merge-all')">
          <SvgIcon name="octicon-git-merge" :size="13"/>{{ texts.repos_merge_all }}
        </button>
      </template>
    </div>
    <div v-else-if="finished" class="agent-repos-foot"><span class="agent-repos-why">{{ texts.repos_finished }}</span></div>
  </section>
</template>
