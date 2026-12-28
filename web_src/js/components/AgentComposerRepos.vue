<script lang="ts" setup>
import {computed, onBeforeUnmount, onMounted, shallowRef, watch} from 'vue';
import SvgIcon from './SvgIcon.vue';
import AgentRepoPicker from './AgentRepoPicker.vue';
import AgentRepoNotes from './AgentRepoNotes.vue';
import {format, maxAddedRepos, pickRepos, reposFieldValue, type PickedRepo, type RepoPick} from '../features/agents/added-repos.ts';
import {readIssuesField} from '../features/agents/composer-issues.ts';
import type {PromptSurface} from '../features/agents/prompt-surface.ts';

// The composer's added repos (docs/anorak/agents.md, "Adding repos in the pages"): a chip per repo after the home
// repo's, + Add repo and its picker, and the lines under the box. The picks live in the form's repos field, which its
// owner writes on change; the picker is asked again as the title, the first linked issue or a name changes, so the
// names shown are those the create takes.
const emit = defineEmits<{change: [value: string]}>();
const props = defineProps<{
  surface: PromptSurface, issuesField: HTMLInputElement, chipSlot: HTMLElement, notesSlot: HTMLElement,
  texts: Record<string, string>, repoId: number, repoName: string, busy: boolean,
}>();

const picked = shallowRef<PickedRepo[]>([]);
const nameDefault = shallowRef('');
const picking = shallowRef(false);
const full = computed(() => picked.value.length >= maxAddedRepos);
const issues = () => readIssuesField(props.issuesField.value);
const nameIssue = shallowRef<number>();

function save(list: PickedRepo[]) {
  picked.value = list;
  emit('change', reposFieldValue(list, nameDefault.value));
}

let asks = 0;
async function refresh() {
  if (!picked.value.length) return;
  const n = ++asks;
  try {
    const answer = await pickRepos(window.config.appSubUrl, {
      home: props.repoId, picked: picked.value, text: props.surface.value(), issues: issues().map((i) => i.id),
    });
    if (n !== asks) return;
    nameDefault.value = answer.name_default;
    nameIssue.value = answer.name_issue;
    const byId = new Map(answer.picked.map((p) => [p.id, p]));
    save(picked.value.filter((p) => byId.has(p.pick.id)).map((p) => ({...p, pick: byId.get(p.pick.id)!})));
  } catch {} // the next change asks again; the create checks anyway
}
let timer = 0;
const refreshSoon = () => {
  clearTimeout(timer);
  timer = window.setTimeout(refresh, 400);
};

function add(pick: RepoPick) {
  picking.value = false;
  if (props.busy || full.value || picked.value.some((p) => p.pick.id === pick.id)) return;
  save([...picked.value, {pick, name: ''}]);
  refresh(); // its generic name with the others' and the title as they are now
  props.surface.focus();
}
function remove(id: number) {
  if (!props.busy) save(picked.value.filter((p) => p.pick.id !== id));
}
function rename(id: number, name: string) {
  save(picked.value.map((p) => (p.pick.id === id ? {...p, name} : p)));
  refresh();
}
function onRefused(e: Event) { // a name changed since it was shown: show the new one
  if ((e as CustomEvent<string>).detail === 'name_changed') refresh();
}

const form = () => props.surface.field.form!;
watch(() => props.repoId, () => { // another home, other rules
  picking.value = false;
  save([]);
});
onMounted(() => {
  props.surface.field.addEventListener('input', refreshSoon);
  props.issuesField.addEventListener('change', refreshSoon);
  form().addEventListener('agent-task-refused', onRefused);
});
onBeforeUnmount(() => {
  clearTimeout(timer);
  props.surface.field.removeEventListener('input', refreshSoon);
  props.issuesField.removeEventListener('change', refreshSoon);
  form().removeEventListener('agent-task-refused', onRefused);
});

const short = (full: string) => full.slice(full.indexOf('/') + 1);
function onPopKey(e: KeyboardEvent) {
  if (e.key === 'Escape') picking.value = false;
}
</script>

<template>
  <Teleport :to="chipSlot">
    <span class="agent-composer-repos">
      <span v-for="p in picked" :key="p.pick.id" class="agent-repo-chip" :class="{warn: p.pick.more_private || p.pick.why_not}" :title="p.pick.full_name">
        <SvgIcon :name="p.pick.more_private ? 'octicon-lock' : 'octicon-repo'" :size="13"/>
        {{ short(p.pick.full_name) }}
        <button type="button" :disabled="busy" :aria-label="format(texts.repos_remove, p.pick.full_name)" @click="remove(p.pick.id)">
          <SvgIcon name="octicon-x" :size="12"/>
        </button>
      </span>
      <span class="tw-relative" @keydown="onPopKey">
        <button
          v-if="!full" type="button" class="agent-repo-chip add" :disabled="busy || !repoId" :aria-expanded="picking"
          :data-tooltip-content="texts.repos_add_title" @click="picking = !picking"
        >
          <SvgIcon name="octicon-plus" :size="13"/>{{ texts.repos_add }}
        </button>
        <AgentRepoPicker
          v-if="picking" class="agent-repo-pop" :home="repoId" :home-name="repoName" :picked="picked"
          :text="surface.value()" :issues="issues().map((i) => i.id)" :texts="texts" @pick="add" @close="picking = false"
          @focusout="(e: FocusEvent) => !(e.currentTarget as HTMLElement).contains(e.relatedTarget as Node) && (picking = false)"
        />
      </span>
    </span>
  </Teleport>
  <Teleport :to="notesSlot">
    <AgentRepoNotes
      :picked="picked" :home-name="repoName" :name-default="nameDefault" :issue="nameIssue" :texts="texts" :busy="busy"
      @remove="remove" @rename="rename"
    />
  </Teleport>
</template>
