<script lang="ts" setup>
import {computed, nextTick, onBeforeUnmount, onMounted, shallowRef, useTemplateRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {pickLabel, pickRepos, type PickedRepo, type RepoPick} from '../features/agents/added-repos.ts';

// The list behind + Add repo (docs/anorak/agents.md, "Adding repos in the pages"): repos the person reads, those they
// can add first, the others greyed with why, and the repos the task changes already on top.
const props = defineProps<{
  home: number, homeName: string, task?: number, picked: PickedRepo[], text?: string, issues?: number[], texts: Record<string, string>,
}>();
const emit = defineEmits<{pick: [RepoPick], close: []}>();

const query = shallowRef('');
const found = shallowRef<RepoPick[]>([]);
const blocked = shallowRef('');
const state = shallowRef<'loading' | 'ready' | 'failed'>('loading');
const active = shallowRef(-1);
const input = useTemplateRef<HTMLInputElement>('input');
const addable = computed(() => found.value.filter((p) => !p.why_not));
let timer = 0;
let asks = 0;

async function search() {
  const n = ++asks;
  try {
    const answer = await pickRepos(window.config.appSubUrl, {home: props.home, task: props.task, q: query.value.trim(), picked: props.picked, text: props.text, issues: props.issues});
    if (n !== asks) return;
    blocked.value = answer.blocked ?? '';
    found.value = answer.found;
    state.value = 'ready';
    active.value = addable.value.length ? 0 : -1;
  } catch {
    if (n === asks) state.value = 'failed';
  }
}
function onInput() {
  clearTimeout(timer);
  asks++;
  state.value = 'loading';
  timer = window.setTimeout(search, 300);
}
function pick(p: RepoPick) {
  if (!p.why_not) emit('pick', p);
}
function onKey(e: KeyboardEvent) {
  const n = addable.value.length;
  if (e.key === 'Escape') emit('close');
  else if (e.key === 'ArrowDown' && n) active.value = (active.value + 1) % n;
  else if (e.key === 'ArrowUp' && n) active.value = (active.value + n - 1) % n;
  else if (e.key === 'Enter') {
    if (active.value >= 0) pick(addable.value[active.value]);
  } else return;
  e.preventDefault();
}
const owner = (p: RepoPick) => `${p.owner}/`;

onMounted(async () => {
  await nextTick();
  input.value!.focus();
  search();
});
onBeforeUnmount(() => clearTimeout(timer));
</script>

<template>
  <div class="agent-repo-picker" role="dialog" :aria-label="texts.repos_add_title">
    <input
      ref="input" v-model="query" type="search" class="agent-repo-picker-search" role="combobox" autocomplete="off" aria-autocomplete="list"
      aria-controls="agent-repo-picker-found" :aria-expanded="addable.length > 0" :placeholder="texts.repos_filter" :aria-label="texts.repos_filter"
      :aria-activedescendant="active >= 0 ? `agent-repo-pick-${addable[active].id}` : undefined" @input="onInput" @keydown="onKey"
    >
    <template v-if="picked.length">
      <div class="agent-repo-picker-head">{{ texts.repos_picked_head }}</div>
      <div v-for="p in picked" :key="p.pick.id" class="agent-repo-picker-row">
        <span class="tw-text-green" aria-hidden="true">✓</span>
        <span class="agent-repo-picker-owner">{{ owner(p.pick) }}</span><b>{{ p.pick.name }}</b>
        <span class="agent-repo-picker-label">
          <span v-if="p.pick.more_private && !p.pick.why_not" class="agent-repo-badge warn">{{ texts.repos_label_more_private }}</span>
          <template v-else>{{ pickLabel(p.pick, texts, homeName) }}</template>
        </span>
      </div>
    </template>
    <div class="agent-repo-picker-head">{{ texts.repos_add_head }}</div>
    <div v-if="blocked" class="agent-repo-picker-note">{{ texts[`repos_blocked_${blocked}`] ?? blocked }}</div>
    <div v-else-if="state === 'failed'" class="agent-repo-picker-note">{{ texts.repos_picker_failed }}</div>
    <div v-else-if="state === 'ready' && !found.length" class="agent-repo-picker-note">{{ texts.repos_picker_empty }}</div>
    <ul v-else id="agent-repo-picker-found" class="agent-repo-picker-list" role="listbox" :aria-label="texts.repos_add_head" :aria-busy="state === 'loading'">
      <li
        v-for="p in found" :id="`agent-repo-pick-${p.id}`" :key="p.id" role="option" class="agent-repo-picker-row"
        :class="{off: p.why_not, hov: !p.why_not && addable[active] === p}" :aria-disabled="Boolean(p.why_not)"
        :aria-selected="!p.why_not && addable[active] === p" @mousedown.prevent="pick(p)" @mousemove="!p.why_not && (active = addable.indexOf(p))"
      >
        <SvgIcon :name="p.visibility === 'private' ? 'octicon-lock' : 'octicon-repo'" :size="13"/>
        <span class="agent-repo-picker-owner">{{ owner(p) }}</span><b>{{ p.name }}</b>
        <span class="agent-repo-picker-label">
          <span v-if="p.more_private && !p.why_not" class="agent-repo-badge warn">{{ texts.repos_label_more_private }}</span>
          <template v-else>{{ pickLabel(p, texts, homeName) }}</template>
        </span>
      </li>
    </ul>
    <p class="agent-repo-picker-help">{{ texts.repos_picker_note }}</p>
  </div>
</template>
