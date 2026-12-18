<script lang="ts" setup>
import {nextTick, shallowRef, useTemplateRef} from 'vue';
import SvgIcon from './SvgIcon.vue';
import {format, type PickedRepo} from '../features/agents/added-repos.ts';

// What adding the picked repos means, under the box that adds them (mockup scenes 2 and 2b): a repo more private than
// home warns what its readers give up, one more open shows the plain name its branch and pull request take, with Edit,
// and one that can't be added any more says why.
const props = defineProps<{picked: PickedRepo[], homeName: string, nameDefault: string, issue?: number, texts: Record<string, string>, busy?: boolean}>();
const emit = defineEmits<{remove: [id: number], rename: [id: number, name: string]}>();

const short = (full: string) => full.slice(full.indexOf('/') + 1);
const home = () => short(props.homeName);
const editing = shallowRef(0);
const draft = shallowRef('');
const nameInput = useTemplateRef<HTMLInputElement[]>('nameInput');

async function edit(p: PickedRepo) {
  editing.value = p.pick.id;
  draft.value = p.name || props.nameDefault;
  await nextTick();
  nameInput.value?.[0]?.select();
}
function keep(p: PickedRepo) {
  if (editing.value !== p.pick.id) return;
  editing.value = 0;
  const name = draft.value.trim();
  emit('rename', p.pick.id, name === props.nameDefault ? '' : name);
}
function onKey(e: KeyboardEvent, p: PickedRepo) {
  if (e.key === 'Enter') {
    e.preventDefault(); // never the form's send
    keep(p);
  } else if (e.key === 'Escape') {
    e.preventDefault();
    editing.value = 0;
  }
}
</script>

<template>
  <template v-for="p in picked" :key="p.pick.id">
    <div v-if="p.pick.why_not" class="agent-repo-note refused" role="status">
      <SvgIcon name="octicon-alert" :size="13"/>
      <span>
        <b>{{ format(texts.repos_refused_head, short(p.pick.full_name)) }}</b>
        {{ format(texts[`repos_why_${p.pick.why_not}`] ?? texts.repos_why_other, home()) }}.
        <button type="button" class="link" :disabled="busy" @click="emit('remove', p.pick.id)">{{ texts.repos_remove_it }}</button>
      </span>
    </div>
    <template v-else>
      <div v-if="p.pick.more_private" class="agent-repo-note" role="status">
        <SvgIcon name="octicon-alert" :size="13"/>
        <span>
          <b>{{ format(texts.repos_warn_private_head, short(p.pick.full_name), home()) }}</b>
          {{ format(texts.repos_warn_private_body, short(p.pick.full_name), home()) }}
          <button type="button" class="link" :disabled="busy" @click="emit('remove', p.pick.id)">{{ texts.repos_remove_it }}</button>
        </span>
      </div>
      <div v-if="p.pick.more_open" class="agent-repo-note open" role="status">
        <SvgIcon name="octicon-lock" :size="13"/>
        <span>
          <b>{{ format(texts.repos_open_head, short(p.pick.full_name), home()) }}</b>
          {{ format(texts.repos_open_body, short(p.pick.full_name), home()) }}
          <template v-if="editing === p.pick.id">
            <input
              ref="nameInput" v-model="draft" type="text" maxlength="100" :aria-label="format(texts.repos_name_label, short(p.pick.full_name))"
              @keydown="onKey($event, p)" @blur="keep(p)"
            >
          </template>
          <template v-else>
            {{ texts.repos_open_branch }} <span class="mono">task/{{ p.pick.public_name }}</span>,
            {{ texts.repos_open_pull }} <span class="mono">{{ p.pick.public_name }}</span>
            ({{ issue ? format(texts.repos_open_from_issue, issue) : texts.repos_open_from_task }}).
            <button type="button" class="link" :disabled="busy" @click="edit(p)">{{ texts.repos_edit }}</button>
          </template>
        </span>
      </div>
    </template>
  </template>
</template>
