<script lang="ts" setup>
import {shallowRef} from 'vue';
import AgentRepoPicker from './AgentRepoPicker.vue';
import AgentRepoNotes from './AgentRepoNotes.vue';
import {addBody, format, pickRepos, type PickedRepo, type RepoPick} from '../features/agents/added-repos.ts';

// ⋯ on the task's Branch or Repos card, for its driver: Add repo, and Remove from task for an added repo without a pull
// request. A pick shows the same lines as the prompt box (more private, the more-open name and its Edit) before it's added.
const props = defineProps<{
  homeId: number, homeName: string, taskIndex: number, texts: Record<string, string>, busy: string,
  removable: Array<{full: string, name: string}>,
}>();
const emit = defineEmits<{'add': [body: {repo: string, name?: string, expect?: string}], 'remove': [repo: string]}>();

const menu = shallowRef(false);
const adding = shallowRef(false);
const pending = shallowRef<PickedRepo[]>([]);
const nameDefault = shallowRef('');
const nameIssue = shallowRef<number>();
const loading = shallowRef(false); // a pick's name is shown as the latest ask answered, so Add waits for it
const failed = shallowRef(false); // and an ask that failed shows a name that may be stale, so Add waits for a retry
let asks = 0;

async function refresh() {
  const n = ++asks;
  loading.value = true;
  failed.value = false;
  try {
    const answer = await pickRepos(window.config.appSubUrl, {home: props.homeId, task: props.taskIndex, picked: pending.value});
    if (n !== asks) return;
    nameDefault.value = answer.name_default;
    nameIssue.value = answer.name_issue;
    pending.value = pending.value.flatMap((p) => {
      const pick = answer.picked.find((a) => a.id === p.pick.id);
      return pick ? [{...p, pick}] : [];
    });
  } catch {
    if (n === asks) failed.value = true;
  } finally {
    if (n === asks) loading.value = false;
  }
}
async function picked(pick: RepoPick) {
  pending.value = [{pick, name: ''}];
  await refresh();
}
async function rename(_id: number, name: string) {
  pending.value = pending.value.map((p) => ({...p, name}));
  await refresh();
}
function close() {
  menu.value = false;
  adding.value = false;
  pending.value = [];
}
function confirm() {
  const p = pending.value[0];
  if (loading.value || failed.value) return;
  if (!p.pick.why_not) emit('add', addBody(p, nameDefault.value));
  close();
}
function remove(full: string) {
  close();
  emit('remove', full);
}
function openAdd() {
  menu.value = false;
  adding.value = true;
}
</script>

<template>
  <span class="agent-repos-menu" @keydown.esc="close">
    <button type="button" :aria-label="texts.repos_menu" :aria-expanded="menu" :disabled="Boolean(busy)" @click="menu = !menu">⋯</button>
    <ul v-if="menu" class="agent-repo-menu-items" role="menu">
      <li role="none"><button type="button" role="menuitem" @click="openAdd">{{ texts.repos_add_title }}</button></li>
      <li v-for="r in removable" :key="r.full" role="none">
        <button type="button" role="menuitem" @click="remove(r.full)">{{ format(texts.repos_remove_from_task, r.name) }}</button>
      </li>
    </ul>
    <span v-if="adding" class="agent-repo-pop">
      <AgentRepoPicker v-if="!pending.length" :home="homeId" :home-name="homeName" :task="taskIndex" :picked="[]" :texts="texts" @pick="picked" @close="close"/>
      <span v-else class="agent-repo-picker agent-repo-add">
        <AgentRepoNotes :picked="pending" :home-name="homeName" :name-default="nameDefault" :issue="nameIssue" :texts="texts" :busy="Boolean(busy)" @remove="close" @rename="rename"/>
        <span v-if="failed" class="agent-repo-picker-note" role="alert">
          {{ texts.repos_preview_failed }}
          <button type="button" class="link" @click="refresh">{{ texts.repos_retry }}</button>
        </span>
        <span class="flex-text-block tw-mt-2 tw-justify-end">
          <button type="button" class="agent-repos-ask" @click="close">{{ texts.repos_cancel }}</button>
          <button type="button" class="agent-repos-mall" :disabled="Boolean(pending[0].pick.why_not) || Boolean(busy) || loading || failed" :aria-busy="loading" @click="confirm">
            {{ format(texts.repos_add_named, pending[0].pick.name) }}
          </button>
        </span>
      </span>
    </span>
  </span>
</template>
